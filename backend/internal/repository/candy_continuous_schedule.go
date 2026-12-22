package repository

import (
	"database/sql"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// Due is the oldest outstanding tick. Record at most one skipped tick after
// downtime, then keep the original phase. Do not replace the old tick with a
// fresh dispatch or advance from the scheduler's (possibly late) wall time.
func (p *candyDuePlan) prepareContinuous(seconds int, now, expires time.Time, retest bool, until sql.NullTime, busy bool) {
	p.Due = p.Due.UTC()
	if retest {
		if !until.Valid || !until.Time.After(now) {
			p.End, p.Latest, p.Reason = p.Due, now.Add(-time.Microsecond), "authorization_expired"
			return
		}
		expires = minTime(expires, until.Time)
	}

	// PostgreSQL timestamps use microsecond precision. A job may start only
	// before the next tick, but still has time to finish a full model call.
	bound := p.Due.Add(time.Duration(seconds) * time.Second)
	p.Latest = minTime(bound.Add(-time.Microsecond), expires.UTC().Add(-candy.ScheduleRoundDuration))
	p.End = p.Latest.Add(candy.ScheduleRoundDuration)
	if busy {
		// The previous check kept its sequence until it finished, so record
		// the overlap now, without competing against an eligible group.
		p.Reason = "overlap_skipped"
		p.Latest = minTime(p.Latest, now.Add(-time.Microsecond))
	} else if now.After(p.Latest) {
		p.Reason = "window_closed"
	}

	next := bound
	if !next.After(now) {
		// Whole-second arithmetic preserves subsecond anchors even across
		// gaps longer than a time.Duration can represent.
		elapsed := now.Unix() - p.Due.Unix()
		if now.Nanosecond() < p.Due.Nanosecond() {
			elapsed--
		}
		step := int64(seconds)
		next = time.Unix(p.Due.Unix()+(elapsed/step+1)*step, int64(p.Due.Nanosecond())).UTC()
	}
	if next.Before(expires) {
		p.Next = &next
	}
}
