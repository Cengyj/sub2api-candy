package service

import (
	"context"
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// Counts describe the current sample only. They never grant dispatch rights.
type candyContinuousOptions struct {
	Model     string         `json:"model"`
	Members   int            `json:"members"`
	Sampled   int            `json:"sampled"`
	Available int            `json:"available"`
	Efforts   map[string]int `json:"efforts"`
}

func (s *CandyMonitorService) continuousOptions(ctx context.Context, admin int64, cmd candy.MonitorCommand) (*candyContinuousOptions, error) {
	if cmd.Start || cmd.OperationID != "" || cmd.PreviewID != "" ||
		(cmd.PolicySchema != 0 && (cmd.ID == 0 || cmd.PolicySchema != 2)) {
		return nil, candy.ErrInvalid
	}
	snap, err := s.continuousScope(ctx, admin, cmd)
	if err != nil {
		return nil, err
	}
	out := &candyContinuousOptions{
		Model: cmd.Config.Model, Members: snap.Members, Sampled: len(snap.Checks),
		Efforts: make(map[string]int),
	}
	err = s.inspectContinuousSample(ctx, cmd, snap, func(t candy.MonitorTarget, efforts []string) {
		if t.Reason != "" {
			return
		}
		out.Available++
		for i, effort := range efforts {
			if candy.ValidEffort(effort) && !slices.Contains(efforts[:i], effort) {
				out.Efforts[effort]++
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
