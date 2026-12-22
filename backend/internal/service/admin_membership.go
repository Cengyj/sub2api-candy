package service

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/lib/pq"
)

type membershipVersionsKey struct{}
type membershipStore interface{ MembershipClient() *dbent.Client }
type membershipClientKey struct{}

func membershipClient(ctx context.Context) *dbent.Client {
	client, _ := ctx.Value(membershipClientKey{}).(*dbent.Client)
	return client
}

// WithMembershipVersions 仅传递删除请求中客户端实际看到的版本，禁止用新查到的版本代填。
// 批量级联删除时，母账号和影子账号分别查找自己的版本。
func WithMembershipVersions(ctx context.Context, versions map[int64]int64) context.Context {
	if len(versions) == 0 {
		return ctx
	}
	return context.WithValue(ctx, membershipVersionsKey{}, versions)
}

func membershipVersion(versions map[int64]int64, id int64) *int64 {
	if version, ok := versions[id]; ok {
		return &version
	}
	return nil
}

func membershipError(err error) error {
	var state interface{ SQLState() string }
	if !errors.As(err, &state) {
		return err
	}
	switch state.SQLState() {
	case "CM001":
		return infraerrors.Conflict("MEMBERSHIP_MANAGED", "分组关系仍受自动处置保护，请先人工接管")
	case "CM002", "55P03", "40P01", "40001":
		return infraerrors.Conflict("MEMBERSHIP_VERSION_CONFLICT", "分组关系已变化或正在修改，请重新加载后再操作")
	case "CM003":
		return infraerrors.NotFound("MEMBERSHIP_NOT_FOUND", "账号或分组不存在")
	default:
		return err
	}
}

// 仅管理端读取版本。网关、调度与普通仓储查询不额外访问版本表。
// 复用现有外层事务（受限管理员写操作已经持有目标锁），否则读取使用同一只读快照。
func membershipTransaction[T any](ctx context.Context, repo any, readOnly bool, run func(context.Context) (T, error)) (T, error) {
	provider, ok := repo.(membershipStore)
	if !ok {
		// 纯内存等非数据库仓储没有对应的版本表。
		return run(ctx)
	}
	if tx := dbent.TxFromContext(ctx); tx != nil {
		// 只有事务的创建方可以提交或回滚。
		return run(context.WithValue(ctx, membershipClientKey{}, tx.Client()))
	}
	client := provider.MembershipClient()
	var zero T
	var tx *dbent.Tx
	var err error
	if readOnly {
		tx, err = client.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	} else {
		tx, err = client.Tx(ctx)
	}
	if err != nil {
		return zero, membershipError(err)
	}
	defer func() { _ = tx.Rollback() }()
	ctx = context.WithValue(dbent.NewTxContext(ctx, tx), membershipClientKey{}, tx.Client())
	value, err := run(ctx)
	if err != nil {
		return zero, membershipError(err)
	}
	if err := tx.Commit(); err != nil {
		return zero, membershipError(err)
	}
	return value, nil
}

type membershipData interface {
	*Account | []Account | []*Account | *Group | []Group
}

func readMemberships[T membershipData](ctx context.Context, repo any, fetch func(context.Context) (T, error)) (T, error) {
	return membershipTransaction(ctx, repo, true, func(ctx context.Context) (T, error) {
		data, err := fetch(ctx)
		if err != nil {
			return data, err
		}
		return data, loadMembershipVersions(ctx, data)
	})
}

func loadMembershipVersions[T membershipData](ctx context.Context, data T) error {
	client := membershipClient(ctx)
	if client == nil {
		return nil
	}
	kind := "account"
	targets := make(map[int64]*int64)
	addAccount := func(a *Account) {
		if a != nil {
			targets[a.ID] = &a.MembershipVersion
		}
	}
	addGroup := func(g *Group) {
		kind = "group"
		if g != nil {
			targets[g.ID] = &g.MembershipVersion
		}
	}
	switch items := any(data).(type) {
	case *Account:
		addAccount(items)
	case []Account:
		for i := range items {
			addAccount(&items[i])
		}
	case []*Account:
		for _, a := range items {
			addAccount(a)
		}
	case *Group:
		addGroup(items)
	case []Group:
		for i := range items {
			addGroup(&items[i])
		}
	}
	if len(targets) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(targets))
	for id, target := range targets {
		*target = 0 // 旧对象尚无版本行。
		ids = append(ids, id)
	}
	rows, err := client.QueryContext(ctx, `SELECT object_id, generation FROM candy_monitor_membership_versions
		WHERE kind = $1 AND object_id = ANY($2::bigint[])`, kind, pq.Array(ids))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, version int64
		if err := rows.Scan(&id, &version); err != nil {
			return err
		}
		if target := targets[id]; target != nil {
			*target = version
		}
	}
	return rows.Err()
}

// 没有改组意图的普通字段编辑沿用原有事务。改组、清空和删除则在同一事务中
// 校验所有目标、更新其他字段、修改绑定、写调度事件。任何失败都会回滚全部变更。
func writeMemberships[T any](ctx context.Context, repo any, enabled bool, run func(context.Context) (T, error)) (T, error) {
	if !enabled {
		return run(ctx)
	}
	return membershipTransaction(ctx, repo, false, func(ctx context.Context) (T, error) {
		if client := membershipClient(ctx); client != nil {
			if _, err := client.ExecContext(ctx, "SET LOCAL lock_timeout = '1500ms'"); err != nil {
				var zero T
				return zero, membershipError(err)
			}
		}
		value, err := run(ctx)
		return value, membershipError(err)
	})
}

func prepareMembershipEdit(ctx context.Context, kind string, id int64, version *int64) error {
	if version != nil && *version < 0 {
		return infraerrors.BadRequest("INVALID_MEMBERSHIP_VERSION", "分组关系版本无效")
	}
	if client := membershipClient(ctx); client != nil {
		_, err := client.ExecContext(ctx, `SELECT candy_monitor_prepare_membership_edit($1::text,$2::bigint,$3::bigint)`, kind, id, version)
		return membershipError(err)
	}
	return nil
}

func prepareAccountMemberships(ctx context.Context, ids []int64, versions map[int64]int64) error {
	ordered := slices.Clone(ids)
	slices.Sort(ordered)
	for _, id := range slices.Compact(ordered) {
		if err := prepareMembershipEdit(ctx, "account", id, membershipVersion(versions, id)); err != nil {
			return err
		}
	}
	return nil
}

func editMemberships(ctx context.Context, repo any, run func(context.Context) error) error {
	_, err := writeMemberships(ctx, repo, true, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, run(ctx)
	})
	return err
}
