//go:build unit

package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/candyprobe"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type candyProbeCluster struct {
	server *miniredis.Miniredis
	client *redis.Client
	now    time.Time
	a, b   *CandyMonitorProbes
}

func newCandyProbeCluster(t *testing.T) *candyProbeCluster {
	t.Helper()
	srv := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: srv.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	c := &candyProbeCluster{
		server: srv, client: client, now: time.Unix(1900000000, 0),
		a: NewCandyMonitorProbes(candyprobe.New(client)), b: NewCandyMonitorProbes(candyprobe.New(client)),
	}
	c.a.owner, c.b.owner = "a", "b"
	srv.SetTime(c.now)
	return c
}

func (c *candyProbeCluster) heartbeat(t *testing.T, delta time.Duration, owners ...*CandyMonitorProbes) {
	t.Helper()
	c.now = c.now.Add(delta)
	c.server.FastForward(delta)
	c.server.SetTime(c.now)
	for _, p := range owners {
		_, err := c.server.ZAdd(candyprobe.OwnersKey, float64(c.now.Unix()), p.owner)
		require.NoError(t, err)
		p.SetEnabled(true)
	}
}

func TestCandyMonitorProbeDisabledAndActivation(t *testing.T) {
	c := newCandyProbeCluster(t)
	s := &AccountTestService{}
	s.SetCandyMonitorProbes(c.a)
	ctx, finish := s.BeginCandyProbe(t.Context(), 41)
	_, nested := s.BeginCandyProbe(ctx, 41)
	nested()
	c.a.SetEnabled(false)
	require.False(t, c.a.Ready(ctx, 41))
	require.Zero(t, c.server.CommandCount(), "disabled ordinary probes must not access Redis")
	c.heartbeat(t, 0, c.a)
	busy, ready := candyprobe.Keys(41)
	members, err := c.server.ZMembers(busy)
	require.NoError(t, err)
	require.Len(t, members, 1, "a nested service entry must not double-register")
	require.False(t, c.a.Ready(ctx, 41))
	require.True(t, c.a.Ready(ctx, 42))
	_, err = c.server.ZAdd(candyprobe.OwnersKey, float64(c.now.Unix()), c.b.owner)
	require.NoError(t, err)
	require.False(t, c.a.Ready(ctx, 42), "an owner without a probe heartbeat must block monitoring")
	c.b.SetEnabled(true)
	require.False(t, c.b.Ready(ctx, 41))
	require.True(t, c.b.Ready(ctx, 42))
	finish()
	finish()
	require.True(t, c.b.Ready(ctx, 41))
	c.a.SetEnabled(false)
	require.False(t, c.b.Ready(ctx, 41))
	c.a.SetEnabled(true)
	require.True(t, c.b.Ready(ctx, 41))
	c.a.Stop()
	c.a.Stop()
	c.a.SetEnabled(true)
	members, err = c.server.ZMembers(ready)
	require.NoError(t, err)
	require.Equal(t, []string{"b"}, members)
	require.False(t, c.b.Ready(ctx, 41))
}

type candyStartupProbeStore struct{ *candyprobe.Store }

func (s candyStartupProbeStore) Ready(ctx context.Context, owner string, id int64) bool {
	return s.ReadyForFleet(ctx, owner, id, []string{"a", "b"})
}

func (s candyStartupProbeStore) ClaimReadiness(ctx context.Context, owner string, id int64) (bool, bool) {
	return s.ReadinessForFleet(ctx, owner, id, []string{"a", "b"})
}

func TestCandyMonitorProbeStartupWaitsOnlyForAbsentPeer(t *testing.T) {
	c := newCandyProbeCluster(t)
	ctx := t.Context()
	c.a.store = candyStartupProbeStore{candyprobe.New(c.client)}
	c.heartbeat(t, 0, c.a)
	assertState := func(ready, waiting bool) {
		t.Helper()
		got, wait := c.a.claimReadiness(ctx, 41)
		require.Equal(t, ready, got)
		require.Equal(t, waiting, wait)
		require.Equal(t, ready, c.a.Ready(ctx, 41))
	}
	assertState(false, false) // mismatched roster
	_, err := c.server.ZAdd(candyprobe.OwnersKey, float64(c.now.Unix()), c.b.owner)
	require.NoError(t, err)
	assertState(false, true)
	finish := c.a.begin(41)
	assertState(false, false)
	finish()
	require.True(t, c.b.store.Publish(ctx, "", map[string]int64{"busy": 41}))
	assertState(false, false) // a remote ordinary probe wins over the hint
	require.NoError(t, c.b.store.Release(ctx, 41, "busy"))
	_, err = c.server.ZAdd(candyprobe.ReadyKey, float64(c.now.Unix()), c.b.owner)
	require.NoError(t, err)
	assertState(false, false) // expired heartbeat
	c.heartbeat(t, 2*time.Second, c.b)
	assertState(true, false)
	c.b.SetEnabled(false)
	c.a.warmUntil = time.Now().Add(-time.Second)
	c.a.SetEnabled(true)
	assertState(false, false) // refresh does not extend the startup window
	c.a.SetEnabled(false)
	c.a.SetEnabled(true)
	assertState(false, true)
	require.NoError(t, c.client.Set(ctx, candyprobe.UncertainKey, 1, time.Minute).Err())
	assertState(false, false)
}

func TestCandyMonitorProbeStopDuringStalledRedis(t *testing.T) {
	// The ordinary Redis configuration allows multi-second dials. The monitor
	// must not hold up shutdown, even on a first connection with no reply.
	started := make(chan struct{})
	var once sync.Once
	client := redis.NewClient(&redis.Options{
		DialTimeout: 5 * time.Second, DialerRetries: 1, MaxRetries: -1,
		Dialer: func(ctx context.Context, _, _ string) (net.Conn, error) {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	defer client.Close()
	p := NewCandyMonitorProbes(candyprobe.New(client))
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.SetEnabled(true)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("the heartbeat did not attempt activation")
	}
	stop := make(chan struct{})
	go func() {
		defer close(stop)
		p.Stop()
	}()
	select {
	case <-stop:
	case <-time.After(time.Second):
		t.Fatal("shutdown waited for the shared Redis dial timeout")
	}
	<-done
	require.False(t, p.Ready(t.Context(), 1))
	p.SetEnabled(true)
	require.False(t, p.Ready(t.Context(), 1))
}

func TestCandyMonitorProbeBoundedRegistry(t *testing.T) {
	c := newCandyProbeCluster(t)
	var releases []func()
	for i := range candyProbeMaxActive {
		releases = append(releases, c.a.begin(int64(i+1)))
	}
	overflow := c.a.begin(500)
	require.Len(t, c.a.active, candyProbeMaxActive)
	require.Zero(t, c.server.CommandCount())
	c.heartbeat(t, 0, c.a, c.b)
	require.False(t, c.b.Ready(t.Context(), 501))
	for _, release := range releases {
		release()
	}
	c.heartbeat(t, 5*time.Second, c.a, c.b)
	require.False(t, c.b.Ready(t.Context(), 501))
	overflow()
	overflow()
	c.heartbeat(t, 5*time.Second, c.a, c.b)
	require.True(t, c.b.Ready(t.Context(), 501))
}

func TestCandyMonitorProbeOwnerIsolationAndExpiry(t *testing.T) {
	c := newCandyProbeCluster(t)
	c.heartbeat(t, 0, c.a, c.b)
	finishA, finishB := c.a.begin(42), c.b.begin(42)
	finishOther := c.a.begin(42)
	busy, _ := candyprobe.Keys(42)
	require.False(t, c.b.Ready(t.Context(), 42))
	finishB()
	finishOther()
	members, err := c.server.ZMembers(busy)
	require.NoError(t, err)
	require.Len(t, members, 1)
	require.False(t, c.b.Ready(t.Context(), 42))
	// Cross the 180-second marker lifetime while the ordinary request remains active.
	for range 38 {
		c.heartbeat(t, 5*time.Second, c.a, c.b)
	}
	require.False(t, c.b.Ready(t.Context(), 42))
	require.True(t, c.b.Ready(t.Context(), 43))
	// Lost instance, then removal from the owner roster. Its last busy marker
	// must survive both events until its own safe expiry.
	c.heartbeat(t, 13*time.Second, c.b)
	require.False(t, c.b.Ready(t.Context(), 43))
	c.heartbeat(t, 110*time.Second, c.b)
	_, err = c.server.ZRem(candyprobe.OwnersKey, c.a.owner)
	require.NoError(t, err)
	require.False(t, c.b.Ready(t.Context(), 42))
	require.True(t, c.b.Ready(t.Context(), 43))
	c.heartbeat(t, 59*time.Second, c.b)
	require.True(t, c.b.Ready(t.Context(), 42))
	replacement := c.b.begin(42)
	finishA()
	require.False(t, c.b.Ready(t.Context(), 42), "late release must not delete a replacement")
	replacement()
	require.True(t, c.b.Ready(t.Context(), 42))
}

func TestCandyMonitorProbeOrdinaryTestHasPriority(t *testing.T) {
	c := newCandyProbeCluster(t)
	c.heartbeat(t, 0, c.a, c.b)
	keys := candyprobe.AccountKeys(43)
	require.NoError(t, c.server.Set(keys[1], "first-automatic-slot"))
	require.True(t, c.b.Ready(t.Context(), 43))
	release := c.a.begin(43)
	require.False(t, c.b.Ready(t.Context(), 43))
	release()
	require.False(t, c.b.Ready(t.Context(), 43), "even a brief overlap interrupts that automatic slot")
	current, err := c.server.Get(keys[1])
	require.NoError(t, err)
	require.Equal(t, "first-automatic-slot", current)
	require.NoError(t, c.server.Set(keys[1], "next-automatic-slot"))
	require.True(t, c.b.Ready(t.Context(), 43))
}

type candyProbeTimeoutHook struct {
	timedOut, freshWithdrawal bool
}

func (*candyProbeTimeoutHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (*candyProbeTimeoutHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *candyProbeTimeoutHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "eval" {
			switch cmd.Args()[1] {
			case candyprobe.PublishScript:
				select {
				case <-ctx.Done():
					h.timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
					return ctx.Err()
				case <-time.After(time.Second):
					return errors.New("publication missing a short deadline")
				}
			case candyprobe.WithdrawScript:
				deadline, ok := ctx.Deadline()
				h.freshWithdrawal = ok && ctx.Err() == nil && time.Until(deadline) <= candyProbeDeadline
			}
		}
		return next(ctx, cmd)
	}
}

type candyProbeDeadlineConn struct {
	net.Conn
	last *atomic.Int64
}

func (c candyProbeDeadlineConn) SetReadDeadline(deadline time.Time) error {
	if !deadline.IsZero() {
		c.last.Store(int64(time.Until(deadline)))
	}
	return c.Conn.SetReadDeadline(deadline)
}

// go-redis can ignore context deadlines during socket I/O. Check the
// actual connection timeout as well as preservation of preinstalled hooks.
func TestCandyMonitorProbeRedisClientScope(t *testing.T) {
	srv := miniredis.RunT(t)
	var last atomic.Int64
	client := redis.NewClient(&redis.Options{
		Addr: srv.Addr(), PoolSize: 1, MaxRetries: -1, ReadTimeout: 5 * time.Second,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return candyProbeDeadlineConn{conn, &last}, nil
		},
	})
	defer client.Close()
	hook := &candyProbeTimeoutHook{}
	client.AddHook(hook)
	require.NoError(t, client.Ping(t.Context()).Err())
	require.Greater(t, time.Duration(last.Load()), time.Second)
	p := NewCandyMonitorProbes(candyprobe.New(client))
	p.SetEnabled(true)
	require.True(t, hook.timedOut)
	require.True(t, hook.freshWithdrawal)
	require.False(t, p.Ready(t.Context(), 42))
	require.Equal(t, 120*time.Second, srv.TTL(candyprobe.UncertainKey))
	require.LessOrEqual(t, time.Duration(last.Load()), candyProbeDeadline)
	p.Stop()
	require.NoError(t, client.Ping(t.Context()).Err(), "the shared pool must remain open")
	require.Greater(t, time.Duration(last.Load()), time.Second, "ordinary commands keep their original deadlines")
}

func TestCandyMonitorProbePublishTimeoutWithdrawsImmediately(t *testing.T) {
	for _, source := range []string{"ordinary", "heartbeat"} {
		t.Run(source, func(t *testing.T) {
			c := newCandyProbeCluster(t)
			c.heartbeat(t, 0, c.a, c.b)
			require.True(t, c.b.Ready(t.Context(), 42))
			hook := &candyProbeTimeoutHook{}
			c.client.AddHook(hook)
			if source == "ordinary" {
				release := c.a.begin(42)
				defer release()
			} else {
				c.a.SetEnabled(true)
			}
			require.True(t, hook.timedOut)
			require.True(t, hook.freshWithdrawal)
			owners, err := c.server.ZMembers(candyprobe.ReadyKey)
			require.NoError(t, err)
			require.Equal(t, []string{"b"}, owners)
			require.Equal(t, 120*time.Second, c.server.TTL(candyprobe.UncertainKey))
			require.False(t, c.b.Ready(t.Context(), 42), "a peer must fail closed before the next heartbeat")
		})
	}
}

func TestCandyMonitorProbeUnknownStateFailsClosed(t *testing.T) {
	c := newCandyProbeCluster(t)
	c.heartbeat(t, 0, c.a, c.b)
	require.True(t, c.b.Ready(t.Context(), 42))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.False(t, c.b.Ready(ctx, 42))
	c.server.SetError("ERR unavailable")
	release := c.a.begin(42)
	require.False(t, c.b.Ready(t.Context(), 42))
	c.server.SetError("")
	require.False(t, c.a.Ready(t.Context(), 43))
	c.heartbeat(t, 5*time.Second, c.a, c.b)
	require.False(t, c.b.Ready(t.Context(), 42))
	release()
	require.False(t, c.b.Ready(t.Context(), 42), "recovery must publish the missed hold-off")
	c.heartbeat(t, 120*time.Second, c.a, c.b)
	require.True(t, c.b.Ready(t.Context(), 42))
	busy, _ := candyprobe.Keys(42)
	require.NoError(t, c.server.Set(busy, "unexpected type"))
	release = c.a.begin(42)
	require.True(t, c.server.Exists(candyprobe.UncertainKey))
	require.False(t, c.b.Ready(t.Context(), 43))
	release()
	c.server.Del(busy)
	c.heartbeat(t, 5*time.Second, c.a, c.b)
	require.False(t, c.b.Ready(t.Context(), 42), "uncertainty outlives a successful heartbeat")
	c.heartbeat(t, 120*time.Second, c.a, c.b)
	require.True(t, c.b.Ready(t.Context(), 42))
	c.server.FlushAll()
	require.False(t, c.a.Ready(t.Context(), 42), "missing owners are not a healthy empty set")
}

type candyOrdinaryAccountRepo struct {
	AccountRepository
	onLookup func()
	missing  bool
}

func (r *candyOrdinaryAccountRepo) GetByID(context.Context, int64) (*Account, error) {
	r.onLookup()
	if r.missing {
		return nil, errors.New("missing")
	}
	return candyProbeAccount(), nil
}

type candyOrdinaryPlans struct {
	ScheduledTestPlanRepository
	onUpdated func()
}

func (r candyOrdinaryPlans) UpdateAfterRun(context.Context, int64, time.Time, time.Time) error {
	r.onUpdated()
	return nil
}

type candyOrdinaryResults struct {
	ScheduledTestResultRepository
	onSaved func(*ScheduledTestResult)
}

func (r candyOrdinaryResults) Create(_ context.Context, result *ScheduledTestResult) (*ScheduledTestResult, error) {
	r.onSaved(result)
	return result, nil
}

func (r candyOrdinaryResults) PruneOldResults(context.Context, int64, int) error { return nil }

func TestCandyMonitorProbeOrdinaryEntrypoints(t *testing.T) {
	c := newCandyProbeCluster(t)
	c.heartbeat(t, 0, c.a, c.b)
	accountID := candyProbeAccount().ID
	check := func() {
		t.Helper()
		require.False(t, c.b.Ready(t.Context(), accountID))
		busy, _ := candyprobe.Keys(accountID)
		members, err := c.server.ZMembers(busy)
		require.NoError(t, err)
		require.Len(t, members, 1)
	}
	repo := &candyOrdinaryAccountRepo{onLookup: check}
	s := candyProbeService()
	s.SetCandyMonitorProbes(c.a)
	s.accountRepo = repo
	sent := 0
	s.httpUpstream = candyProbe{send: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		check()
		sent++
		require.False(t, IsCandyUpstreamRequest(req.Context()))
		return newJSONResponse(http.StatusOK, "data: {\"type\":\"response.completed\"}\n\n"), nil
	}}
	ginCtx, w := newTestContext()
	require.NoError(t, s.TestAccountConnection(ginCtx, accountID, "gpt-5.4", "", ""))
	require.Contains(t, w.Body.String(), "test_complete")
	require.True(t, c.b.Ready(t.Context(), accountID))
	saved, updated := false, false
	results := candyOrdinaryResults{onSaved: func(result *ScheduledTestResult) {
		check()
		require.Equal(t, "success", result.Status)
		saved = true
	}}
	plans := candyOrdinaryPlans{onUpdated: func() { check(); updated = true }}
	runner := NewScheduledTestRunnerService(plans, NewScheduledTestService(plans, results), s, nil, nil)
	runner.runOnePlan(t.Context(), &ScheduledTestPlan{ID: 7, AccountID: accountID, ModelID: "gpt-5.4", CronExpression: "* * * * *"})
	require.True(t, saved && updated)
	require.Equal(t, 2, sent)
	require.True(t, c.b.Ready(t.Context(), accountID))
	repo.missing = true
	ginCtx, _ = newTestContext()
	require.Error(t, s.TestAccountConnection(ginCtx, accountID, "", "", ""))
	require.True(t, c.b.Ready(t.Context(), accountID))
	require.Equal(t, 2, sent)
}
