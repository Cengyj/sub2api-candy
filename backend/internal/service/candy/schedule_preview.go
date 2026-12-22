package candy

import (
	"container/heap"
	"slices"
	"time"
)

// One already held, dispatched, or uncertain call. ReleaseAt is sourced from
// the ledger, including for calls from another policy or a previous revision.
type ScheduleReservation struct {
	AccountID  int64
	SamePolicy bool
	ReleaseAt  time.Time
}

type ScheduleLimits struct {
	SiteBudget, AccountBudget, Concurrency int
	Reservations                           []ScheduleReservation
	BusyUntil                              []time.Time // one entry per occupied cluster slot
}

// Counts are calls, not cycles. NextDue includes nominal skip markers;
// FirstStart and Starts only include cycles that fit in full. DecisionAt is
// timing feasibility for an otherwise eligible pair of random questions,
// never an authorization or a prediction of a particular score.
type SchedulePreview struct {
	Planned24h, Available24h, Estimated7d int
	EarliestDecision, EarliestRelease     time.Time
	NextDue, FirstStart, DecisionAt       map[int64]time.Time
	Starts                                map[int64][]time.Time
	Skips                                 map[string]int
}

// Preview simulates up to seven days from a database-clock snapshot. It
// assumes no new competing policies, manual traffic or upstream failures.
// Admission must still recheck the live ledger and capacity atomically.
func (s *Schedule) Preview(now time.Time, ids []int64, limits ScheduleLimits) (SchedulePreview, error) {
	if now.IsZero() || len(ids) > 100 || limits.SiteBudget < 1 || limits.SiteBudget > 10000 ||
		limits.AccountBudget < 1 || limits.AccountBudget > 100 ||
		limits.Concurrency < 1 || limits.Concurrency > 8 || len(limits.BusyUntil) > 8 ||
		len(limits.Reservations) > 10000 {
		return SchedulePreview{}, ErrInvalid
	}
	p := SchedulePreview{
		NextDue: make(map[int64]time.Time), FirstStart: make(map[int64]time.Time),
		DecisionAt: make(map[int64]time.Time), Starts: make(map[int64][]time.Time), Skips: make(map[string]int),
	}
	now = now.UTC()
	day := now.Add(24 * time.Hour)
	until := now.Add(time.Duration(min(s.cfg.DurationDays, 7)) * 24 * time.Hour)
	var queue scheduleQueue
	for _, id := range ids {
		if id <= 0 {
			return SchedulePreview{}, ErrInvalid
		}
		if _, found := p.NextDue[id]; found {
			continue
		}
		due := s.First(now, id)
		p.NextDue[id] = due
		if due.Before(until) {
			queue = append(queue, &scheduleCandidate{id: id, due: due, tryAt: due, window: s.Window(due, until, id)})
		}
	}
	heap.Init(&queue)
	ledger, err := newPreviewLedger(now, limits, p.NextDue)
	if err != nil {
		return SchedulePreview{}, err
	}
	if len(ledger.site) > 0 {
		p.EarliestRelease = ledger.site[0]
	}
	for len(queue) > 0 {
		c := queue[0]
		reason := c.window.Reason
		if reason == "" {
			next, blocked := ledger.ready(c.tryAt, c.window.LatestStart, c.id, s.cfg, limits)
			if next.After(c.tryAt) {
				// A blocked target owns neither quota nor a slot while it
				// waits. Earlier arrivals can still be admitted.
				c.tryAt = next
				heap.Fix(&queue, 0)
				continue
			}
			reason = blocked
			if c.due.Before(day) {
				p.Planned24h += s.cfg.Rounds
			}
		}
		if reason != "" {
			p.Skips[reason]++
			c.streak = 0
		} else {
			s.recordStart(&p, ledger, c, day)
		}
		c.due = s.Next(c.due, c.id)
		c.tryAt = c.due
		if c.due.Before(until) {
			c.window = s.Window(c.due, until, c.id)
			heap.Fix(&queue, 0)
		} else {
			heap.Pop(&queue)
		}
	}
	return p, nil
}

func (s *Schedule) recordStart(p *SchedulePreview, ledger *previewLedger, c *scheduleCandidate, day time.Time) {
	finish := c.tryAt.Add(s.duration())
	ledger.reserve(c.id, c.tryAt, finish, s.cfg.Rounds)
	if p.EarliestRelease.IsZero() || ledger.site[0].Before(p.EarliestRelease) {
		p.EarliestRelease = ledger.site[0]
	}
	if c.tryAt.Before(day) {
		p.Available24h += s.cfg.Rounds
	}
	p.Estimated7d += s.cfg.Rounds
	if c.last.IsZero() {
		p.FirstStart[c.id] = c.tryAt
	}
	p.Starts[c.id] = append(p.Starts[c.id], c.tryAt)
	c.last = c.tryAt
	if time.Duration(s.cfg.IntervalMinutes)*time.Minute == evidenceInterval && s.cfg.Mode == "random" && s.cfg.Rounds == 2 && finish.Before(c.window.End) {
		// Follow the evidence requirement for identical windows.
		width := c.window.End.Sub(c.due)
		if c.width != width {
			c.streak = 0
		}
		c.width = width
		c.streak++
		if c.streak == evidenceCycles && p.DecisionAt[c.id].IsZero() {
			p.DecisionAt[c.id] = finish
			if p.EarliestDecision.IsZero() || finish.Before(p.EarliestDecision) {
				p.EarliestDecision = finish
			}
		}
	} else {
		c.streak = 0
	}
}

type scheduleCandidate struct {
	window           ScheduleWindow
	id               int64
	due, tryAt, last time.Time
	streak           int
	width            time.Duration
}

// One event per target. When multiple targets wake on the same release,
// prioritize the longest unserved and then break ties deterministically.
type scheduleQueue []*scheduleCandidate

func (q scheduleQueue) Len() int      { return len(q) }
func (q scheduleQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q scheduleQueue) Less(i, j int) bool {
	a, b := q[i], q[j]
	if !a.tryAt.Equal(b.tryAt) {
		return a.tryAt.Before(b.tryAt)
	}
	if !a.last.Equal(b.last) {
		return a.last.Before(b.last)
	}
	if !a.due.Equal(b.due) {
		return a.due.Before(b.due)
	}
	return a.id < b.id
}
func (q *scheduleQueue) Push(x any) {
	candidate, ok := x.(*scheduleCandidate)
	if !ok || candidate == nil {
		panic("invalid candy schedule candidate")
	}
	*q = append(*q, candidate)
}
func (q *scheduleQueue) Pop() any {
	n := len(*q) - 1
	x := (*q)[n]
	*q = (*q)[:n]
	return x
}

// A sorted release queue lets us find the exact kth release required by a
// whole cycle, including immediately after an administrator lowers a limit.
type releaseQueue []time.Time

func (q *releaseQueue) ready(now time.Time, count, limit int) time.Time {
	for len(*q) > 0 && !(*q)[0].After(now) {
		*q = (*q)[1:]
	}
	if n := len(*q) + count - limit; n > 0 {
		return (*q)[n-1]
	}
	return now
}

func (q *releaseQueue) add(at time.Time) {
	i, _ := slices.BinarySearchFunc(*q, at, time.Time.Compare)
	*q = slices.Insert(*q, i, at)
}

type previewLedger struct {
	site, policy releaseQueue
	accounts     map[int64]*releaseQueue
	slots        []time.Time
}

func newPreviewLedger(now time.Time, limits ScheduleLimits, targets map[int64]time.Time) (*previewLedger, error) {
	l := &previewLedger{accounts: make(map[int64]*releaseQueue)}
	for id := range targets {
		l.accounts[id] = new(releaseQueue)
	}
	for _, r := range limits.Reservations {
		if r.AccountID <= 0 || r.ReleaseAt.IsZero() {
			return nil, ErrInvalid
		}
		if r.ReleaseAt.After(now) {
			t := r.ReleaseAt.UTC()
			l.site = append(l.site, t)
			if r.SamePolicy {
				l.policy = append(l.policy, t)
			}
			if account := l.accounts[r.AccountID]; account != nil {
				*account = append(*account, t)
			}
		}
	}
	slices.SortFunc(l.site, time.Time.Compare)
	slices.SortFunc(l.policy, time.Time.Compare)
	for _, q := range l.accounts {
		slices.SortFunc(*q, time.Time.Compare)
	}
	// A reduced limit can temporarily leave more live workers than slots.
	// Retain the longest leases until enough workers have actually left.
	l.slots = make([]time.Time, max(limits.Concurrency, len(limits.BusyUntil)))
	for i, t := range limits.BusyUntil {
		if t.IsZero() {
			return nil, ErrInvalid
		}
		l.slots[i] = t.UTC()
	}
	slices.SortFunc(l.slots, time.Time.Compare)
	l.slots = l.slots[len(l.slots)-limits.Concurrency:]
	return l, nil
}

func (l *previewLedger) ready(now, latest time.Time, id int64, cfg MonitorConfig, limits ScheduleLimits) (time.Time, string) {
	n := cfg.Rounds
	if n > min(limits.SiteBudget, cfg.DailyBudget, limits.AccountBudget) {
		return time.Time{}, "budget_exhausted"
	}
	next := l.site.ready(now, n, limits.SiteBudget)
	if t := l.policy.ready(now, n, cfg.DailyBudget); t.After(next) {
		next = t
	}
	if t := l.accounts[id].ready(now, n, limits.AccountBudget); t.After(next) {
		next = t
	}
	if next.After(latest) {
		return time.Time{}, "budget_exhausted"
	}
	if t := l.slots[0]; t.After(next) {
		if t.After(latest) {
			return time.Time{}, "cluster_busy"
		}
		next = t.UTC()
	}
	return next, ""
}

func (l *previewLedger) reserve(id int64, start, finish time.Time, rounds int) {
	l.slots[0] = finish
	slices.SortFunc(l.slots, time.Time.Compare)
	// Hold all calls from the start, but release each from its own modeled
	// dispatch time. Neither midnight nor a new revision resets the ledger.
	for i := 0; i < rounds; i++ {
		release := start.Add(24*time.Hour + time.Duration(i)*ScheduleRoundDuration)
		l.site.add(release)
		l.policy.add(release)
		l.accounts[id].add(release)
	}
}
