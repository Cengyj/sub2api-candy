package service

import (
	"context"
	"errors"
)

// CandyMonitorStepUpEnabled preserves the default for sites that have never
// configured step-up, but cannot mistake a failed read for a disabled gate.
func (s *SettingService) CandyMonitorStepUpEnabled(ctx context.Context) (bool, error) {
	if s == nil || s.settingRepo == nil {
		return false, errors.New("step-up settings unavailable")
	}
	value, err := s.settingRepo.GetValue(ctx, SettingKeyStepUpEnabled)
	switch {
	case errors.Is(err, ErrSettingNotFound):
		return false, nil
	case err != nil:
		return false, err
	case value == "true":
		return true, nil
	case value == "false":
		return false, nil
	default:
		return false, errors.New("invalid step-up setting")
	}
}
