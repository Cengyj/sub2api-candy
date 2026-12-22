package repository

import (
	"context"
	dbent "github.com/Wei-Shaw/sub2api/ent"
)

// accountTransactionScope 同时切换 ORM、原生 SQL 和关联查询，禁止在提交前发布缓存。
func (r *accountRepository) accountTransactionScope(ctx context.Context) *accountRepository {
	tx := dbent.TxFromContext(ctx)
	if tx == nil || r.client == tx.Client() {
		return r
	}
	scoped := *r
	scoped.client = tx.Client()
	scoped.sql = tx.Client()
	scoped.schedulerCache = nil
	return &scoped
}

// MembershipClient 让管理端关系版本与账号、分组和 outbox 共享同一个事务。
func (r *accountRepository) MembershipClient() *dbent.Client { return r.client }
func (r *groupRepository) MembershipClient() *dbent.Client   { return r.client }

func (r *groupRepository) groupTransactionScope(ctx context.Context) *groupRepository {
	if tx := dbent.TxFromContext(ctx); tx != nil && r.client != tx.Client() {
		return &groupRepository{client: tx.Client(), sql: tx.Client()}
	}
	return r
}
