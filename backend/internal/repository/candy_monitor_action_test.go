//go:build unit

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorActionPreflightBounds(t *testing.T) {
	check := func(n int) service.CandyMonitorCheck {
		c := service.CandyMonitorCapacityResult{
			Allowed: true, CheckedAt: time.Unix(1, 0), AccountIDs: []int64{1, 2, 3},
			AccountGenerations: map[int64]int64{1: 5, 2: 0, 3: 1}, GroupGenerations: map[int64]int64{},
			UpstreamModel: "gpt-5.4", ModelCount: 1, Alternatives: 2, RequiredSlots: 3, FreeSlots: 3,
		}
		for id := int64(10); id < int64(10+n); id++ {
			c.GroupIDs = append(c.GroupIDs, id)
			c.GroupGenerations[id] = 2
		}
		c.RemainingGroupIDs = c.GroupIDs[1:]
		return service.CandyMonitorCheck{RunMode: "standard", GuardReady: true, AccountID: 1,
			AccountGeneration: 5, GroupGeneration: 2, Capacity: c}
	}
	eligible := func(c service.CandyMonitorCheck) bool { return candyActionPreflight(c, 1, 10, "gpt-5.4", true) }
	require.True(t, eligible(check(2)))
	require.True(t, eligible(check(256)))
	require.False(t, eligible(check(257)))
	require.False(t, eligible(check(1)))
	for name, mutate := range map[string]func(*service.CandyMonitorCheck){
		"simple":               func(c *service.CandyMonitorCheck) { c.RunMode = "shared" },
		"unconfirmed":          func(c *service.CandyMonitorCheck) { c.GuardReady = false },
		"missing peer version": func(c *service.CandyMonitorCheck) { delete(c.Capacity.AccountGenerations, 2) },
		"repeated account":     func(c *service.CandyMonitorCheck) { c.Capacity.AccountIDs[2] = 2 },
		"stale account":        func(c *service.CandyMonitorCheck) { c.AccountGeneration++ },
		"stale group":          func(c *service.CandyMonitorCheck) { c.GroupGeneration++ },
		"source retained":      func(c *service.CandyMonitorCheck) { c.Capacity.RemainingGroupIDs = []int64{10} },
		"unknown group":        func(c *service.CandyMonitorCheck) { c.Capacity.RemainingGroupIDs = []int64{42} },
		"changed upstream":     func(c *service.CandyMonitorCheck) { c.Capacity.UpstreamModel = "other" },
		"one replacement":      func(c *service.CandyMonitorCheck) { c.Capacity.Alternatives = 1 },
		"too few slots":        func(c *service.CandyMonitorCheck) { c.Capacity.FreeSlots = 2 },
	} {
		t.Run(name, func(t *testing.T) { c := check(2); mutate(&c); require.False(t, eligible(c)) })
	}
}

func TestCandyMonitorActionCadence(t *testing.T) {
	due := time.Date(2026, 12, 20, 14, 23, 0, 0, time.UTC)
	s := candyActionScope{nextDue: &due}
	require.Equal(t, due, *s.nextPeriod(due.Add(-time.Second)))
	require.Equal(t, due.Add(6*time.Hour), *s.nextPeriod(due))
	require.Equal(t, due.Add(30*time.Hour), *s.nextPeriod(due.Add(25 * time.Hour)))
	s.nextDue = nil
	require.Nil(t, s.nextPeriod(due))
}
