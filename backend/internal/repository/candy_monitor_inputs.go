package repository

import (
	"context"

	"github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/ent/accountgroup"
	"github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// IsCandyMonitorAdmin checks the live owner without materializing a user
// profile or its allowed groups. The dispatch transaction separately locks
// the owner and verifies the exact grant and compliance acknowledgement.
func (r *userRepository) IsCandyMonitorAdmin(ctx context.Context, id int64) (bool, error) {
	return clientFromContext(ctx, r.client).User.Query().Where(
		user.IDEQ(id), user.DeletedAtIsNil(),
		user.RoleEQ(service.RoleAdmin), user.StatusEQ(service.StatusActive),
	).Exist(ctx)
}

// GetCandyMonitorAccount reads all routing and credential inputs afresh.
// Continuous policies read their source and destination rules separately.
// Only binding IDs are needed here, never a full group or scheduler snapshot.
func (r *accountRepository) GetCandyMonitorAccount(ctx context.Context, id int64) (*service.Account, error) {
	r = r.accountTransactionScope(ctx)
	row, err := r.client.Account.Query().Where(account.IDEQ(id), account.DeletedAtIsNil()).Only(ctx)
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	out := accountEntityToService(row)
	if out.ProxyID != nil || out.ProxyFallbackOriginID != nil {
		ids := make([]int64, 0, 2)
		for _, proxyID := range []*int64{out.ProxyID, out.ProxyFallbackOriginID} {
			if proxyID != nil {
				ids = append(ids, *proxyID)
			}
		}
		proxies, err := r.loadProxies(ctx, ids)
		if err != nil {
			return nil, err
		}
		// Keep the configured ID if the proxy disappeared. A missing proxy
		// must fail preflight instead of silently switching to a direct call.
		if out.ProxyID != nil {
			out.Proxy = proxies[*out.ProxyID]
		}
		if out.ProxyFallbackOriginID != nil {
			if origin := proxies[*out.ProxyFallbackOriginID]; origin != nil {
				out.ProxyFallbackOriginName = &origin.Name
			}
		}
	}
	// An ordinary last-used write prompts a full equality check before
	// dispatch. Equal priorities must compare identically across query plans.
	err = r.client.AccountGroup.Query().Where(accountgroup.AccountIDEQ(id)).
		Order(accountgroup.ByPriority(), accountgroup.ByGroupID()).Select(accountgroup.FieldGroupID).Scan(ctx, &out.GroupIDs)
	if err != nil {
		return nil, err
	}
	return out, nil
}
