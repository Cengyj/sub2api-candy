//go:build unit

package admin

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCandyMonitorOptionsContinuousReadOnly(t *testing.T) {
	stub := &monitorHandlerStub{}
	r := monitorHandlerRouter(stub, "options")
	fields := strings.Replace(monitorContinuousFields, `"enabled":true`, `"enabled":false`, 1)
	for _, tc := range []struct {
		suffix      string
		id, version int64
		schema      int
	}{
		{"", 0, 0, 0},
		{`,"policy_id":7,"version":2`, 7, 2, 0},
		{`,"policy_id":7,"version":2,"policy_schema":2`, 7, 2, 2},
	} {
		w := candyHTTP(r, http.MethodPost, "/", `{`+fields+tc.suffix+`}`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.Equal(t, "admin.candy_monitor.options", stub.action)
		require.Equal(t, int64(73), stub.actor)
		cmd := stub.calls[len(stub.calls)-1]
		require.Equal(t, "options", cmd.Op)
		require.True(t, cmd.Config.ValidContinuous())
		require.False(t, cmd.Start)
		require.Equal(t, tc.id, cmd.ID)
		require.Equal(t, tc.version, cmd.Version)
		require.Equal(t, tc.schema, cmd.PolicySchema)
	}
	for _, bad := range []string{
		monitorTestConfig, monitorContinuousFields,
		strings.Replace(fields, `"enabled":false,`, "", 1),
		strings.Replace(fields, `"enabled":false`, `"enabled":null`, 1),
		strings.Replace(fields, `"medium"`, `"ultra"`, 1),
		fields + `,"enabled":false`, fields + `,"admin_id":5`,
		fields + `,` + monitorTestOp, fields + `,` + monitorTestApproval,
		fields + `,"policy_id":7`, fields + `,"version":2`,
		fields + `,"policy_schema":2`, fields + `,"policy_id":7,"version":2,"policy_schema":1`,
		fields + `,"start_site_version":null`, fields + `,"policy_id":7,"version":2,"start_site_version":4`,
	} {
		w := candyHTTP(r, http.MethodPost, "/", `{`+bad+`}`)
		require.Equal(t, http.StatusBadRequest, w.Code, bad)
		require.Contains(t, w.Body.String(), "CANDY_MONITOR_INVALID")
	}
	require.Len(t, stub.calls, 3)
}
