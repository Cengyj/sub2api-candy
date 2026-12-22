//go:build unit

package candy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCandyMonitorRunScope(t *testing.T) {
	manual := t.Context()
	automatic := WithMonitorRun(manual, 42)
	require.Zero(t, MonitorRunID(manual))
	require.EqualValues(t, 42, MonitorRunID(automatic))
	require.EqualValues(t, 42, MonitorRunID(context.WithoutCancel(automatic)))
	require.EqualValues(t, 43, MonitorRunID(WithMonitorRun(automatic, 43)))
	for _, id := range []int64{0, -1, -2} {
		require.Negative(t, MonitorRunID(WithMonitorRun(automatic, id)))
	}
}
