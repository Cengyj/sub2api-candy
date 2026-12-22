//go:build unit

package candy

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func scheduleCapacity() ScheduleLimits {
	return ScheduleLimits{SiteBudget: 10000, AccountBudget: 100, Concurrency: 2}
}

func TestSchedulePreviewHorizonAndDecision(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cfg := scheduleConfig()
	cfg.DurationDays = 30
	s := scheduleFor(t, cfg)
	p, err := s.Preview(now, []int64{1, 1}, scheduleCapacity())
	require.NoError(t, err)
	due := s.First(now, 1)
	require.Equal(t, 8, p.Planned24h)
	require.Equal(t, 8, p.Available24h)
	require.Equal(t, 56, p.Estimated7d)
	require.Equal(t, due, p.NextDue[1])
	require.Equal(t, due, p.FirstStart[1])
	require.Equal(t, due.Add(24*time.Hour), p.EarliestRelease)
	require.Equal(t, due.Add(12*time.Hour+4*time.Minute), p.EarliestDecision)
	require.Equal(t, p.EarliestDecision, p.DecisionAt[1])
	require.Len(t, p.Starts[1], 28)
	require.Empty(t, p.Skips)

	cfg.DurationDays, cfg.EndHour = 1, 6
	p, err = scheduleFor(t, cfg).Preview(now, []int64{1}, scheduleCapacity())
	require.NoError(t, err)
	require.Equal(t, 2, p.Estimated7d)
	require.Equal(t, 3, p.Skips["window_closed"])
	require.True(t, p.EarliestDecision.IsZero())
	cfg.DurationDays = 7
	p, err = scheduleFor(t, cfg).Preview(now, []int64{1}, scheduleCapacity())
	require.NoError(t, err)
	require.Equal(t, 14, p.Estimated7d)
	require.Empty(t, p.DecisionAt, "seven nonadjacent samples must not yield a decision")

	for _, change := range []func(*MonitorConfig){
		func(c *MonitorConfig) { c.Mode = "mixed" },
		func(c *MonitorConfig) { c.Rounds = 1 },
		func(c *MonitorConfig) { c.IntervalMinutes = 180 },
		func(c *MonitorConfig) { c.IntervalMinutes = 1440 },
	} {
		cfg = scheduleConfig()
		change(&cfg)
		p, err = scheduleFor(t, cfg).Preview(now, []int64{1}, scheduleCapacity())
		require.NoError(t, err)
		require.Positive(t, p.Estimated7d)
		require.Empty(t, p.DecisionAt)
	}
}

func TestSchedulePreviewBudgetDimensionsAndWindowDeadline(t *testing.T) {
	now := time.Date(2026, 12, 1, 23, 59, 45, 0, time.UTC)
	const id = 181
	cfg := scheduleConfig()
	cfg.DurationDays = 1
	due := scheduleFor(t, cfg).First(now, id)
	held := []ScheduleReservation{
		{AccountID: id, SamePolicy: false, ReleaseAt: due.Add(5 * time.Minute)},
		{AccountID: 2, SamePolicy: true, ReleaseAt: due.Add(time.Minute)},
		{AccountID: 3, SamePolicy: true, ReleaseAt: due.Add(3 * time.Minute)},
		{AccountID: 4, SamePolicy: false, ReleaseAt: due.Add(4 * time.Minute)},
		{AccountID: id, SamePolicy: true, ReleaseAt: now}, // released exactly now
	}
	for _, test := range []struct {
		name                        string
		site, policy, account, wait int
	}{
		{"site", 4, 80, 100, 3},
		{"policy", 10000, 3, 100, 1},
		{"policy after reduction", 10000, 2, 100, 3},
		{"account across revisions", 10000, 80, 2, 5},
		{"all dimensions", 4, 2, 2, 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg.DailyBudget = test.policy
			l := scheduleCapacity()
			l.SiteBudget, l.AccountBudget, l.Reservations = test.site, test.account, held
			p, err := scheduleFor(t, cfg).Preview(now, []int64{id}, l)
			require.NoError(t, err)
			require.Equal(t, due.Add(time.Minute), p.EarliestRelease)
			require.Equal(t, due.Add(time.Duration(test.wait)*time.Minute), p.FirstStart[id])
			require.Equal(t, 8, p.Planned24h)
		})
	}
	cfg.DailyBudget = 80
	s := scheduleFor(t, cfg)
	l := scheduleCapacity()
	l.AccountBudget = 2
	l.Reservations = []ScheduleReservation{{AccountID: id, ReleaseAt: due.Add(6 * time.Minute)}}
	p, err := s.Preview(now, []int64{id}, l)
	require.NoError(t, err)
	require.Equal(t, due.Add(6*time.Minute), p.FirstStart[id])
	l.Reservations[0].ReleaseAt = l.Reservations[0].ReleaseAt.Add(time.Microsecond)
	p, err = s.Preview(now, []int64{id}, l)
	require.NoError(t, err)
	require.Equal(t, due.Add(6*time.Hour), p.FirstStart[id], "late release never moves the next anchor")
	require.Equal(t, 3, p.Skips["budget_exhausted"])
	l.AccountBudget = 1
	p, err = s.Preview(now, []int64{id}, l)
	require.NoError(t, err)
	require.Empty(t, p.Starts, "a single available call cannot start a pair")
	require.Equal(t, 4, p.Skips["budget_exhausted"])
}

func TestSchedulePreviewReleasesEachRoundAtItsDispatch(t *testing.T) {
	cfg := scheduleConfig()
	cfg.DurationDays = 2
	l := scheduleCapacity()
	l.AccountBudget = 8
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	p, err := scheduleFor(t, cfg).Preview(now, []int64{1}, l)
	require.NoError(t, err)
	require.Len(t, p.Starts[1], 8)
	require.Equal(t, p.FirstStart[1].Add(24*time.Hour+ScheduleRoundDuration), p.Starts[1][4])
}

func TestSchedulePreviewSlotWaitDoesNotReserveAhead(t *testing.T) {
	cfg := scheduleConfig()
	cfg.DurationDays = 1
	s := scheduleFor(t, cfg)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	due := s.First(now, 181)
	l := scheduleCapacity()
	l.AccountBudget, l.Concurrency = 2, 1
	l.Reservations = []ScheduleReservation{{AccountID: 181, ReleaseAt: due.Add(5 * time.Minute)}}
	p, err := s.Preview(now, []int64{181, 362}, l)
	require.NoError(t, err)
	require.Equal(t, due, p.FirstStart[362])
	require.Equal(t, due.Add(5*time.Minute), p.FirstStart[181])

	l = scheduleCapacity()
	l.BusyUntil = []time.Time{due.Add(4 * time.Minute), due.Add(time.Minute), due.Add(3 * time.Minute)}
	snapshot := slices.Clone(l.BusyUntil)
	p, err = s.Preview(now, []int64{181}, l)
	require.NoError(t, err)
	require.Equal(t, due.Add(3*time.Minute), p.FirstStart[181], "two workers must leave before a third fits under the new limit")
	require.Equal(t, snapshot, l.BusyUntil)
}

func TestSchedulePreviewSlotsAndRotationAreDeterministic(t *testing.T) {
	cfg := scheduleConfig()
	cfg.DurationDays = 1
	s := scheduleFor(t, cfg)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// Equal offsets make all ten candidates compete for the very same window.
	ids := []int64{181, 362, 543, 724, 905, 1086, 1267, 1448, 1629, 1810}
	p, err := s.Preview(now, ids, scheduleCapacity())
	require.NoError(t, err)
	require.Equal(t, 80, p.Planned24h)
	require.Equal(t, 32, p.Available24h, "two workers can complete four pairs in ten minutes")
	require.Equal(t, 24, p.Skips["cluster_busy"])
	require.Len(t, p.FirstStart, len(ids), "all ten targets rotate through the available slots")
	require.Empty(t, p.DecisionAt)
	slices.Reverse(ids)
	reversed, err := s.Preview(now, ids, scheduleCapacity())
	require.NoError(t, err)
	require.Equal(t, p, reversed)
}

func TestSchedulePreviewInputBounds(t *testing.T) {
	s := scheduleFor(t, scheduleConfig())
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, change := range []func(*ScheduleLimits){
		func(l *ScheduleLimits) { l.SiteBudget = 0 },
		func(l *ScheduleLimits) { l.SiteBudget = 10001 },
		func(l *ScheduleLimits) { l.AccountBudget = 0 },
		func(l *ScheduleLimits) { l.AccountBudget = 101 },
		func(l *ScheduleLimits) { l.Concurrency = 0 },
		func(l *ScheduleLimits) { l.Concurrency = 9 },
		func(l *ScheduleLimits) { l.BusyUntil = make([]time.Time, 9) },
		func(l *ScheduleLimits) { l.BusyUntil = []time.Time{{}} },
		func(l *ScheduleLimits) { l.Reservations = make([]ScheduleReservation, 10001) },
		func(l *ScheduleLimits) { l.Reservations = []ScheduleReservation{{AccountID: 1}} },
	} {
		l := scheduleCapacity()
		change(&l)
		_, err := s.Preview(now, []int64{1}, l)
		require.ErrorIs(t, err, ErrInvalid)
	}
	for _, ids := range [][]int64{{0}, {-1}, make([]int64, 101)} {
		_, err := s.Preview(now, ids, scheduleCapacity())
		require.ErrorIs(t, err, ErrInvalid)
	}
}

func TestSchedulePreviewMaxPopulationAndHorizon(t *testing.T) {
	cfg := scheduleConfig()
	cfg.DailyBudget, cfg.IntervalMinutes, cfg.WindowMinutes, cfg.Rounds = 10000, 60, 60, 1
	cfg.DurationDays = 30
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ids := make([]int64, 100)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	l := scheduleCapacity()
	l.Concurrency = 8
	// Saturate the historical ledger, then make all reservations expire
	// within the first minute. No target may be planned before a release.
	for i := 0; i < 10000; i++ {
		l.Reservations = append(l.Reservations, ScheduleReservation{
			AccountID: ids[i%len(ids)], SamePolicy: i%2 == 0,
			ReleaseAt: now.Add(time.Duration(60-i%30) * time.Second),
		})
	}
	p, err := scheduleFor(t, cfg).Preview(now, ids, l)
	require.NoError(t, err)
	require.Equal(t, 2400, p.Planned24h)
	require.Equal(t, 2400, p.Available24h)
	require.Equal(t, 16800, p.Estimated7d)
	require.Empty(t, p.Skips)
	require.Len(t, p.FirstStart, len(ids))
	for _, first := range p.FirstStart {
		require.False(t, first.Before(now.Add(31*time.Second)))
	}
}
