//go:build unit

package candy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func scheduleConfig() MonitorConfig {
	return MonitorConfig{
		Mode: "random", Rounds: 2, IntervalMinutes: 360, WindowMinutes: 10,
		Timezone: "UTC", StartHour: 0, EndHour: 24, DailyBudget: 80, DurationDays: 7,
	}
}

func scheduleFor(t *testing.T, cfg MonitorConfig) *Schedule {
	t.Helper()
	s, err := NewSchedule(cfg)
	require.NoError(t, err)
	return s
}

func TestScheduleRejectsUnboundedOrHostSpecificInput(t *testing.T) {
	for _, change := range []func(*MonitorConfig){
		func(c *MonitorConfig) { c.Rounds = 0 },
		func(c *MonitorConfig) { c.Rounds = MaxRounds + 1 },
		func(c *MonitorConfig) { c.IntervalMinutes = 59 },
		func(c *MonitorConfig) { c.IntervalMinutes = 1441 },
		func(c *MonitorConfig) { c.StartHour = 24 },
		func(c *MonitorConfig) { c.StartHour = -1 },
		func(c *MonitorConfig) { c.EndHour = 0 },
		func(c *MonitorConfig) { c.EndHour = 25 },
		func(c *MonitorConfig) { c.StartHour, c.EndHour = 13, 13 },
		func(c *MonitorConfig) { c.WindowMinutes = 4 },
		func(c *MonitorConfig) { c.WindowMinutes = 61 },
		func(c *MonitorConfig) { c.DailyBudget = 0 },
		func(c *MonitorConfig) { c.DailyBudget = 10001 },
		func(c *MonitorConfig) { c.DurationDays = 0 },
		func(c *MonitorConfig) { c.DurationDays = 31 },
		func(c *MonitorConfig) { c.Timezone = "" },
		func(c *MonitorConfig) { c.Timezone = "Local" },
		func(c *MonitorConfig) { c.Timezone = "../etc/localtime" },
		func(c *MonitorConfig) { c.Timezone = "America/Nonexistent" },
	} {
		cfg := scheduleConfig()
		change(&cfg)
		_, err := NewSchedule(cfg)
		require.ErrorIs(t, err, ErrInvalid, "%+v", cfg)
	}
}

func TestScheduleAnchorsAndClipsOvernightWindow(t *testing.T) {
	cfg := scheduleConfig()
	cfg.Timezone, cfg.StartHour, cfg.EndHour = "Asia/Shanghai", 22, 6
	s := scheduleFor(t, cfg)
	// 21:59:00 local. First day anchors at the upcoming 22:00 opening.
	now := time.Date(2026, 11, 1, 13, 59, 0, 0, time.UTC)
	due := s.First(now, 7)
	open := now.Add(time.Minute)
	require.Equal(t, due, s.First(now.In(s.loc), 7))
	require.NotEqual(t, due, s.First(now, 8))
	require.False(t, due.Before(open))
	require.False(t, due.After(open.Add(3*time.Minute)))
	expires := now.Add(24 * time.Hour)
	for i, allowed := range []bool{true, true, false, false} {
		w := s.Window(due, expires, 7)
		require.Equal(t, allowed, w.Reason == "", "slot %d", i)
		require.Equal(t, open.Add(scheduleOffset(7)+time.Duration(i)*6*time.Hour), due)
		due = s.Next(due, 7)
	}
	// 05:55 local, five minutes to closing. Leave 2 x 120s per cycle.
	closeTime := time.Date(2026, 11, 1, 22, 0, 0, 0, time.UTC)
	w := s.Window(closeTime.Add(-5*time.Minute), expires, 7)
	require.Empty(t, w.Reason)
	require.Equal(t, closeTime, w.End)
	require.Equal(t, closeTime.Add(-4*time.Minute), w.LatestStart)
	require.Equal(t, "window_closed", s.Window(w.LatestStart.Add(time.Second), expires, 7).Reason)
	require.Equal(t, "window_closed", s.Window(closeTime, expires, 7).Reason)
	w = s.Window(open, open.Add(5*time.Minute), 7)
	require.Equal(t, open.Add(5*time.Minute), w.End)
	require.Equal(t, open.Add(time.Minute), w.LatestStart)
	require.Equal(t, "window_closed", s.Window(open, open.Add(3*time.Minute), 7).Reason)
}

func TestScheduleDSTMissingAndRepeatedDailyAnchors(t *testing.T) {
	cfg := scheduleConfig()
	cfg.IntervalMinutes, cfg.Timezone, cfg.StartHour = 1440, "America/New_York", 2
	s := scheduleFor(t, cfg)
	now := time.Date(2026, 3, 7, 0, 0, 0, 0, time.UTC)
	first := s.First(now, 7)
	require.Equal(t, time.Date(2026, 3, 7, 7, 0, 0, 0, time.UTC).Add(scheduleOffset(7)), first)
	missing := s.Next(first, 7)
	require.Equal(t, time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC), missing)
	require.Equal(t, "window_closed", s.Window(missing, now.Add(7*24*time.Hour), 7).Reason)
	require.Equal(t, first.Add(47*time.Hour), s.Next(missing, 7))

	for _, test := range []struct {
		zone      string
		startHour int
		first     time.Time
	}{
		{"America/New_York", 1, time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)},
		// Go normalizes Berlin's repeated hour to the later occurrence.
		{"Europe/Berlin", 2, time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)},
	} {
		cfg.Timezone, cfg.StartHour = test.zone, test.startHour
		s = scheduleFor(t, cfg)
		first = s.First(test.first.Add(-4*time.Hour), 7)
		require.Equal(t, test.first.Add(scheduleOffset(7)), first)
		require.Equal(t, first.Add(25*time.Hour), s.Next(first, 7))
		require.Empty(t, s.Window(first, first.Add(48*time.Hour), 7).Reason)
		require.Equal(t, "window_closed", s.Window(first.Add(time.Hour), first.Add(48*time.Hour), 7).Reason)
	}

	// The missing daily time on Lord Howe is 02:00–02:29, not an hour.
	cfg.Timezone, cfg.StartHour = "Australia/Lord_Howe", 2
	s = scheduleFor(t, cfg)
	now = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	first = s.First(now, 7)
	missing = s.Next(first, 7)
	require.Equal(t, "window_closed", s.Window(missing, now.Add(7*24*time.Hour), 7).Reason)
	require.Equal(t, first.Add(47*time.Hour+30*time.Minute), s.Next(missing, 7))
}

func TestScheduleDSTKeepsFixedUTCCadenceAndRespectsClosing(t *testing.T) {
	cfg := scheduleConfig()
	cfg.Timezone, cfg.EndHour = "America/New_York", 3
	s := scheduleFor(t, cfg)
	// At 01:58 in spring the clock jumps straight to the forbidden 03:00.
	due := time.Date(2026, 3, 8, 6, 58, 0, 0, time.UTC)
	w := s.Window(due, due.Add(time.Hour), 7)
	require.Equal(t, due.Add(2*time.Minute), w.End)
	require.Equal(t, "window_closed", w.Reason)
	require.Equal(t, due.Add(6*time.Hour), s.Next(due, 7))
	cfg.EndHour = 4
	s = scheduleFor(t, cfg)
	require.Empty(t, s.Window(due, due.Add(time.Hour), 7).Reason)
	require.Equal(t, due.Add(6*time.Hour), s.Next(due, 7))
}

func TestScheduleActivationAtMidnightDoesNotLoseOpening(t *testing.T) {
	cfg := scheduleConfig()
	cfg.IntervalMinutes = 1440
	s := scheduleFor(t, cfg)
	midnight := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// A zero-offset account would otherwise miss an entire day by five seconds.
	due := s.First(midnight.Add(-5*time.Second), 181)
	require.Equal(t, midnight.Add(5*time.Second), due)
	require.Equal(t, midnight.Add(24*time.Hour), s.Next(due, 181))
}

func TestScheduleKeepsInfeasibleWindowAsExplicitSkip(t *testing.T) {
	cfg := scheduleConfig()
	cfg.Rounds = MaxRounds
	cfg.DurationDays = 1
	s := scheduleFor(t, cfg)
	now := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	p, err := s.Preview(now, []int64{1}, scheduleCapacity())
	require.NoError(t, err)
	require.Equal(t, 4, p.Skips["window_closed"])
	require.Empty(t, p.Starts)
	require.Zero(t, p.Estimated7d)
}
