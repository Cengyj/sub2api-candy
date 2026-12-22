//go:build unit

package repository

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousScheduleAnchorsAndAdmission(t *testing.T) {
	due := time.Date(2026, 12, 20, 8, 12, 30, 765432000, time.FixedZone("UTC+8", 8*3600))
	expires := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		seconds   int
		age, next time.Duration
		closed    bool
	}{
		{"immediate", 1, 0, time.Second, false},
		{"last microsecond", 120, 2*time.Minute - time.Microsecond, 2 * time.Minute, false},
		{"exact next tick", 120, 2 * time.Minute, 4 * time.Minute, true},
		{"past many ticks", 120, 24*time.Hour + time.Microsecond, 24*time.Hour + 2*time.Minute, true},
		{"subsecond phase", 1, 25*time.Hour - time.Microsecond, 25 * time.Hour, true},
		{"weekly", candy.ContinuousMaxInterval, 6 * 24 * time.Hour, 7 * 24 * time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := candyDuePlan{Due: due}
			p.prepareContinuous(tc.seconds, due.Add(tc.age), expires, false, sql.NullTime{}, false)
			require.Equal(t, due.UTC(), p.Due)
			require.NotNil(t, p.Next)
			require.Equal(t, due.UTC().Add(tc.next), *p.Next)
			require.Equal(t, due.UTC().Add(time.Duration(tc.seconds)*time.Second-time.Microsecond), p.Latest)
			require.Equal(t, p.Latest.Add(candy.ScheduleRoundDuration), p.End)
			if tc.closed {
				require.Equal(t, "window_closed", p.Reason)
			} else {
				require.Empty(t, p.Reason)
			}
		})
	}
	// Anchor recovery must remain bounded even for an imported old target.
	late := due.UTC().AddDate(400, 0, 0)
	p := candyDuePlan{Due: due}
	p.prepareContinuous(120, late, expires, false, sql.NullTime{}, false)
	require.Equal(t, "window_closed", p.Reason)
	require.NotNil(t, p.Next)
	require.Equal(t, late.Add(120*time.Second), *p.Next)
}

func TestCandyContinuousScheduleBusyAndRetestDeadline(t *testing.T) {
	due := time.Date(2026, 12, 20, 8, 12, 30, 123456000, time.UTC)
	expires := due.Add(24 * time.Hour)
	p := candyDuePlan{Due: due}
	p.prepareContinuous(120, due, expires, false, sql.NullTime{}, true)
	require.Equal(t, "overlap_skipped", p.Reason)
	require.True(t, p.Latest.Before(due))
	require.NotNil(t, p.Next)
	require.Equal(t, due.Add(2*time.Minute), *p.Next)

	for _, until := range []sql.NullTime{{}, {Valid: true, Time: due}, {Valid: true, Time: due.Add(-time.Second)}} {
		p := candyDuePlan{Due: due}
		p.prepareContinuous(120, due, expires, true, until, false)
		require.Equal(t, "authorization_expired", p.Reason)
		require.True(t, p.Latest.Before(due))
		require.Nil(t, p.Next)
	}
	until := sql.NullTime{Valid: true, Time: due.Add(candy.ScheduleRoundDuration)}
	p = candyDuePlan{Due: due}
	p.prepareContinuous(120, due, expires, true, until, false)
	require.Empty(t, p.Reason)
	require.Equal(t, due, p.Latest)
	require.Equal(t, until.Time, p.End)
	require.Nil(t, p.Next)

	p = candyDuePlan{Due: due}
	p.prepareContinuous(120, due.Add(time.Microsecond), until.Time, false, sql.NullTime{}, false)
	require.Equal(t, "window_closed", p.Reason)
	require.Equal(t, until.Time, p.End)
	require.Nil(t, p.Next)
}
