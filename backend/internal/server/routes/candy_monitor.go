package routes

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

// The parent group supplies admin authentication, panel limits, audit and
// compliance. Never accept an operation name from a request parameter.
func registerCandyMonitorRoutes(adminGroup *gin.RouterGroup, h *handler.Handlers, stepUp gin.HandlerFunc) {
	monitor := adminGroup.Group("/candy-monitor", admin.RequireCandyMonitorSession)
	handle := h.Admin.CandyMonitor.Handle

	monitor.GET("/capabilities", handle("capabilities"))
	monitor.GET("/settings", handle("settings"))
	monitor.POST("/summaries/query", handle("summaries"))
	monitor.GET("/policies", handle("policies"))
	monitor.GET("/policies/:id", handle("policy"))
	monitor.POST("/policies/options", handle("options"))
	monitor.POST("/policies/preview", handle("preview"))
	monitor.GET("/runs", handle("runs"))
	monitor.GET("/runs/:id", handle("run"))
	monitor.GET("/actions", handle("actions"))
	monitor.GET("/actions/:id", handle("action"))
	monitor.POST("/actions/:id/preview", handle("preview-action"))

	// Stopping an in-flight request or all future work must remain possible
	// even when the second factor service is unavailable.
	monitor.POST("/emergency-stop", handle("emergency-stop"))
	monitor.POST("/runs/:id/cancel", handle("cancel"))

	if stepUp == nil {
		stepUp = func(c *gin.Context) {
			response.ErrorWithDetails(c, http.StatusServiceUnavailable, "二次验证服务不可用", "STEP_UP_UNAVAILABLE", nil)
			c.Abort()
		}
	}
	monitor.PUT("/settings", stepUp, handle("update-settings"))
	monitor.POST("/policies", stepUp, handle("save-policy"))
	monitor.PUT("/policies/:id", stepUp, handle("save-policy"))
	monitor.POST("/policies/:id/delete", stepUp, handle("delete"))
	for _, op := range []string{"enable", "pause", "observe-once", "arm-removal", "disarm-removal"} {
		monitor.POST("/policies/:id/"+op, stepUp, handle(op))
	}
	for _, op := range []string{"authorize-retest", "revoke-retest", "authorize-restore", "revoke-restore", "restore", "take-over", "retry-sync"} {
		monitor.POST("/actions/:id/"+op, stepUp, handle(op))
	}
}
