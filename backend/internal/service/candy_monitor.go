package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// CandyMonitorJob never crosses the HTTP boundary. The lease token is a
// dispatch capability tied to a single run, not to the administrator's JWT.
type CandyMonitorJob struct {
	ID, AdminID, PolicyID, Version, AccountID, GroupID, ActionID, Sequence int64
	Origin, UpstreamModel, Token, ReportID, RunMode, Reason                string
	ScheduledFor, WindowEnd, LatestStart                                   time.Time
	Config                                                                 candy.MonitorConfig
}

// CandyMonitorBatch is a bounded scheduling hint. Nothing in a batch grants
// permission to run, and no capacity or dispatch check is carried across jobs.
type CandyMonitorBatch struct {
	Jobs        []CandyMonitorJob
	AsOf        time.Time
	NextDue     time.Time // Earliest future target within one scan, on the same DB clock.
	Concurrency int
	Leased      []int64
}

type CandyMonitorCheck struct {
	AccountID, AccountGeneration, GroupGeneration int64
	Capacity                                      CandyMonitorCapacityResult
	Bound, GuardReady                             bool
	waitForPeers                                  bool // local scheduling hint, never admission
	RunMode                                       string
}

type CandyMonitorSnapshot struct {
	Members             int
	Site                candy.MonitorSettings
	Checks              []CandyMonitorCheck
	Limits              candy.ScheduleLimits
	ManualOverrideIDs   []int64 `json:"-"` // Preview sample only, outside the saved plan.
	PausedRetestIDs     []int64 `json:"-"`
	RetestTargets       int     `json:"-"`
	RetestsOutsideScope int     `json:"-"`
}

type CandyMonitorPlan struct {
	Start             bool
	PolicyID, Version int64
	Config            candy.MonitorConfig
	Checks            []CandyMonitorCheck
	SiteVersion       int64
	Mode              string
	Preview           *candy.MonitorPreview
	Action            *candy.MonitorAction
}

type CandyMonitorStore interface {
	CandyMonitorCapacitySource
	Settings(context.Context, bool) (candy.MonitorSettings, error)
	AdminSettings(context.Context, int64) (candy.MonitorSettings, error)
	Snapshot(context.Context, int64, []int64, int64) (CandyMonitorSnapshot, error)
	Read(context.Context, int64, candy.MonitorCommand) (any, error)
	Preview(context.Context, int64, CandyMonitorPlan) (string, time.Time, error)
	Replay(context.Context, int64, candy.MonitorCommand) (int64, bool, error)
	Apply(context.Context, int64, candy.MonitorCommand, CandyMonitorPlan) (int64, error)
	Due(context.Context, int) ([]CandyMonitorJob, error)
	ScanDue(context.Context, int) (CandyMonitorBatch, error)
	LeasedRuns(context.Context) ([]int64, error)
	Claim(context.Context, CandyMonitorJob, CandyMonitorCheck, string) (*CandyMonitorJob, error)
	Heartbeat(context.Context, CandyMonitorJob, bool) error
	Complete(context.Context, CandyMonitorJob, string) (bool, error)
	Decide(context.Context, CandyMonitorJob, CandyMonitorCheck) error
	Recover(context.Context) error
	Maintain(context.Context) error
}

type monitorPermitKey struct{}
type monitorPermit struct {
	// A continuous policy binds both fields, including on retests.
	continuousMode, continuousEffort string
	token                            string
	held                             func(context.Context) CandyMonitorCapacityResult
	ready                            func(context.Context) bool
}

// A supported effort can still differ from the one this policy authorized.
// Manual reports and legacy jobs have neither field bound.
func (p monitorPermit) matchesReport(report *candy.Report) bool {
	if p.continuousMode == "" && p.continuousEffort == "" {
		return true
	}
	return (p.continuousMode == "fixed" || p.continuousMode == "random") &&
		candy.ValidEffort(p.continuousEffort) && report.Planned == 1 &&
		report.Mode == p.continuousMode && report.Effort == p.continuousEffort
}

// CandyMonitorToken is read only by the repository as part of ArmDispatch.
func CandyMonitorToken(ctx context.Context) string {
	permit, _ := ctx.Value(monitorPermitKey{}).(monitorPermit)
	return permit.token
}
func monitorReady(ctx context.Context) bool {
	switch id := candy.MonitorRunID(ctx); {
	case id < 0:
		return false
	case id == 0:
		return true
	}
	p, ok := ctx.Value(monitorPermitKey{}).(monitorPermit)
	return ok && p.token != "" && p.ready != nil && p.ready(ctx)
}

type monitorCapacityKey struct{}

func CandyMonitorDispatchCapacity(ctx context.Context) CandyMonitorCapacityResult {
	c, _ := ctx.Value(monitorCapacityKey{}).(CandyMonitorCapacityResult)
	return c
}

func withMonitorCapacity(ctx context.Context) (context.Context, error) {
	if candy.MonitorRunID(ctx) == 0 {
		return ctx, nil
	}
	permit, ok := ctx.Value(monitorPermitKey{}).(monitorPermit)
	if !ok || permit.held == nil {
		return ctx, candy.ErrCancelled
	}
	c := permit.held(ctx)
	if !c.Allowed {
		return ctx, candy.ErrCancelled
	}
	return context.WithValue(ctx, monitorCapacityKey{}, c), nil
}
