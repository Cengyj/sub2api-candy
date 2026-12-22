//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCandyMonitorHandlerStartSiteVersion(t *testing.T) {
	stub := &monitorHandlerStub{}
	preview := monitorHandlerRouter(stub, "preview")
	enable := monitorHandlerRouter(stub, "enable")
	cfg := strings.Replace(monitorTestConfig, `"accept_unknown_cost":false`, `"accept_unknown_cost":true`, 1)
	for _, version := range []int64{0, 1, monitorMaxID} {
		extra := ""
		if version != 0 {
			extra = `,"start_site_version":` + strconv.FormatInt(version, 10)
		}
		stub.calls = nil
		body := `{` + cfg + `,"policy_id":35,"version":2` + extra + `}`
		require.Equal(t, http.StatusOK, candyHTTP(preview, http.MethodPost, "/", body).Code)
		body = strings.TrimSuffix(monitorTestConfirmed, "}") + extra + "}"
		require.Equal(t, http.StatusOK, candyHTTP(enable, http.MethodPost, "/35", body).Code)
		require.Len(t, stub.calls, 2)
		for _, cmd := range stub.calls {
			require.Equal(t, int64(35), cmd.ID)
			require.Equal(t, int64(2), cmd.Version)
			require.Equal(t, version, cmd.StartSiteVersion)
			require.False(t, cmd.Start)
			require.False(t, cmd.Config.Continuous())
			wire, err := json.Marshal(cmd)
			require.NoError(t, err)
			require.Equal(t, version != 0, strings.Contains(string(wire), `"StartSiteVersion"`))
		}
		require.True(t, stub.calls[0].Config.AcceptUnknownCost)
		require.Equal(t, monitorTestPreview, stub.calls[1].PreviewID)
		require.Equal(t, candyTestID, stub.calls[1].OperationID)
	}
}

func TestCandyMonitorHandlerRejectsInvalidSiteStart(t *testing.T) {
	stub := &monitorHandlerStub{}
	preview := monitorHandlerRouter(stub, "preview")
	enable := monitorHandlerRouter(stub, "enable")
	for _, value := range []string{`""`, `"7"`, "null", "false", "true", "0", "-1", "1.0", "1e1", "9007199254740992", `1,"start_site_version":1`} {
		tail := `,"start_site_version":` + value + "}"
		body := `{` + monitorTestConfig + `,"policy_id":35,"version":2` + tail
		require.Equal(t, http.StatusBadRequest, candyHTTP(preview, http.MethodPost, "/", body).Code, value)
		body = strings.TrimSuffix(monitorTestConfirmed, "}") + tail
		require.Equal(t, http.StatusBadRequest, candyHTTP(enable, http.MethodPost, "/35", body).Code, value)
	}
	const start = `,"start_site_version":7}`
	for _, fields := range []string{
		monitorTestConfig, monitorTestConfig + `,"policy_id":35`, monitorTestConfig + `,"version":2`,
		monitorContinuousFields + `,"policy_id":35,"version":2,"policy_schema":2`,
	} {
		require.Equal(t, http.StatusBadRequest, candyHTTP(preview, http.MethodPost, "/", "{"+fields+start).Code)
	}
	confirmed := strings.TrimSuffix(monitorTestConfirmed, "}") + start
	require.Equal(t, http.StatusBadRequest, candyHTTP(enable, http.MethodPost, "/", confirmed).Code)
	require.Equal(t, http.StatusBadRequest, candyHTTP(enable, http.MethodPost, "/35", strings.TrimSuffix(monitorTestWrite, "}")+start).Code)
	for _, op := range []string{"pause", "observe-once", "arm-removal", "disarm-removal", "authorize-retest",
		"revoke-retest", "authorize-restore", "revoke-restore", "restore", "take-over", "retry-sync"} {
		require.Equal(t, http.StatusBadRequest, candyHTTP(monitorHandlerRouter(stub, op), http.MethodPost, "/35", confirmed).Code, op)
	}
	save := strings.TrimSuffix(monitorTestSave, "}") + start
	require.Equal(t, http.StatusBadRequest, candyHTTP(monitorHandlerRouter(stub, "save-policy"), http.MethodPost, "/", save).Code)
	require.Empty(t, stub.calls)
}
