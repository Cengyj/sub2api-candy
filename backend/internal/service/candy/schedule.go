package candy

import (
	"strings"
	"time"
)

// One upstream attempt (90s) plus preflight and independent finalization (30s).
// The same allowance applies in the preview and at admission.
const ScheduleRoundDuration = 2 * time.Minute

// Schedule holds the immutable timing and budget inputs of a policy revision.
// All persisted instants are UTC. Only the daily anchor and allowed hours use
// the policy's location, never the server's local clock.
type Schedule struct {
	cfg MonitorConfig
	loc *time.Location
}

func NewSchedule(cfg MonitorConfig) (*Schedule, error) {
	if cfg.AccountType != "" || cfg.RecoveryMode != "" || cfg.IntervalMinutes < 60 || cfg.IntervalMinutes > 1440 ||
		cfg.WindowMinutes < 5 || cfg.WindowMinutes > 60 || cfg.WindowMinutes > cfg.IntervalMinutes ||
		cfg.StartHour < 0 || cfg.StartHour > 23 || cfg.EndHour < 1 || cfg.EndHour > 24 ||
		cfg.StartHour == cfg.EndHour || cfg.Rounds < 1 || cfg.Rounds > MaxRounds ||
		cfg.DurationDays < 1 || cfg.DurationDays > 30 || cfg.DailyBudget < 1 || cfg.DailyBudget > 10000 ||
		cfg.Timezone == "" || cfg.Timezone == "Local" || cfg.Timezone == "localtime" || len(cfg.Timezone) > 128 ||
		strings.ContainsAny(cfg.Timezone, ".\\\x00") {
		return nil, ErrInvalid
	}
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return nil, ErrInvalid
	}
	return &Schedule{cfg: cfg, loc: loc}, nil
}

// The offset depends only on the account, including when a group is reordered
// or a member leaves. Spread consecutive IDs over the first three minutes.
func scheduleOffset(id int64) time.Duration {
	return time.Duration(id%181*37%181) * time.Second
}

// First anchors the series at enablement. Outside the allowed hours, anchor
// at the next opening, so even a short allowed interval can receive a sample.
// Once anchored, Next must advance the original due time, including on skips.
func (s *Schedule) First(now time.Time, accountID int64) time.Time {
	ready := now.UTC().Add(10 * time.Second)
	if s.cfg.IntervalMinutes != 1440 && s.allowed(ready) {
		due := ready.Add(scheduleOffset(accountID))
		// Preserve nominal skips for an undersized execution window. Only
		// defer the first anchor if the allowed hours themselves are ending.
		need := min(s.duration(), time.Duration(s.cfg.WindowMinutes)*time.Minute)
		if s.allowed(due) && !s.closeAt(due).Before(due.Add(need)) {
			return due
		}
	}
	day := localDate(ready.In(s.loc))
	due, exists := s.anchor(day, accountID)
	if due.Before(ready) {
		// If enablement straddles the opening, the lead time alone must
		// not push a daily policy into tomorrow. Future days retain the
		// original wall-clock anchor, without inheriting these seconds.
		if exists && !due.Before(now) {
			return ready
		}
		due, _ = s.anchor(day.AddDate(0, 0, 1), accountID)
	}
	return due
}

func (s *Schedule) Next(due time.Time, accountID int64) time.Time {
	if s.cfg.IntervalMinutes != 1440 {
		return due.UTC().Add(time.Duration(s.cfg.IntervalMinutes) * time.Minute)
	}
	next, _ := s.anchor(localDate(due.In(s.loc)).AddDate(0, 0, 1), accountID)
	return next
}

// localDate uses UTC as a calendar, so even a timezone whose midnight is
// skipped cannot normalize the date to the previous evening.
func localDate(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// firstOccurrence maps an instant in a repeated local hour back to its first
// occurrence. A fall-back need not be a whole hour (e.g. Australia/Lord_Howe).
func firstOccurrence(t time.Time) time.Time {
	start, _ := t.ZoneBounds()
	if !start.IsZero() {
		_, before := start.Add(-time.Second).In(t.Location()).Zone()
		_, after := t.Zone()
		earlier := t.Add(time.Duration(after-before) * time.Second)
		if before > after && earlier.Before(start) {
			return earlier
		}
	}
	return t
}

// anchor returns a real UTC instant even for a nonexistent local time. In that
// case the transition serves as a durable skip marker, never a delayed attempt.
// Recompute each day from the original local clock to avoid drifting after DST.
func (s *Schedule) anchor(day time.Time, id int64) (time.Time, bool) {
	wall := day.Add(time.Duration(s.cfg.StartHour)*time.Hour + scheduleOffset(id))
	y, m, d := wall.Date()
	hh, mm, ss := wall.Clock()
	t := time.Date(y, m, d, hh, mm, ss, 0, s.loc)
	_, offset := t.Zone()
	actual := t.UTC().Add(time.Duration(offset) * time.Second)
	if !actual.Equal(wall) {
		start, end := t.ZoneBounds()
		if actual.Before(wall) {
			return end.UTC(), false
		}
		return start.UTC(), false
	}
	return firstOccurrence(t).UTC(), true
}

func (s *Schedule) allowed(t time.Time) bool {
	h := t.In(s.loc).Hour()
	if s.cfg.StartHour < s.cfg.EndHour {
		return h >= s.cfg.StartHour && h < s.cfg.EndHour
	}
	return h >= s.cfg.StartHour || h < s.cfg.EndHour
}

func (s *Schedule) duration() time.Duration {
	return time.Duration(s.cfg.Rounds) * ScheduleRoundDuration
}

// closeAt clips the execution window at the first forbidden local instant.
// Zone transitions can jump past a closing hour or move it closer in UTC.
func (s *Schedule) closeAt(due time.Time) time.Time {
	end := due.Add(time.Duration(s.cfg.WindowMinutes) * time.Minute)
	if s.cfg.StartHour == 0 && s.cfg.EndHour == 24 {
		return end
	}
	for t := due.In(s.loc); t.Before(end); {
		if !s.allowed(t) {
			return t.UTC()
		}
		_, offset := t.Zone()
		closeTime := localDate(t).Add(time.Duration(s.cfg.EndHour)*time.Hour - time.Duration(offset)*time.Second)
		if t.Hour() >= s.cfg.EndHour {
			closeTime = closeTime.AddDate(0, 0, 1)
		}
		_, change := t.ZoneBounds()
		if !change.IsZero() && change.After(t) && change.Before(end) && change.Before(closeTime) {
			t = change.In(s.loc)
			continue
		}
		if closeTime.Before(end) {
			return closeTime
		}
		break
	}
	return end
}

// ScheduleWindow.End is exclusive. LatestStart is inclusive and already
// accounts for all rounds. A nonempty Reason means persist a skipped cycle.
type ScheduleWindow struct {
	End, LatestStart time.Time
	Reason           string
}

func (s *Schedule) Window(due, expires time.Time, accountID int64) ScheduleWindow {
	due = due.UTC()
	end := s.closeAt(due)
	if expires.Before(end) {
		end = expires.UTC()
	}
	w := ScheduleWindow{End: end, LatestStart: end.Add(-s.duration())}
	local := due.In(s.loc)
	if accountID <= 0 || due.IsZero() || !s.allowed(due) || due.After(w.LatestStart) ||
		!firstOccurrence(local).Equal(due) {
		w.Reason = "window_closed"
	} else if s.cfg.IntervalMinutes == 1440 {
		if anchor, exists := s.anchor(localDate(local), accountID); !exists && anchor.Equal(due) {
			w.Reason = "window_closed"
		}
	}
	return w
}
