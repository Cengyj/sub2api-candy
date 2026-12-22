package admin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/gin-gonic/gin"
)

type candyMonitorExecutor interface {
	Execute(context.Context, int64, candy.MonitorCommand) (any, error)
}

type CandyMonitorHandler struct {
	service candyMonitorExecutor
}

func NewCandyMonitorHandler(s *service.CandyMonitorService) *CandyMonitorHandler {
	if s == nil {
		return &CandyMonitorHandler{}
	}
	return &CandyMonitorHandler{service: s}
}

// RequireCandyMonitorSession runs before step-up. A global key may be mapped
// to the first administrator, and FullAccess keys bypass scope restrictions.
func RequireCandyMonitorSession(c *gin.Context) {
	if _, ok := monitorActor(c); ok {
		c.Next()
	}
}

func monitorActor(c *gin.Context) (int64, bool) {
	c.Header("Cache-Control", "no-store")
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "需要管理员登录")
		c.Abort()
		return 0, false
	}
	role, _ := middleware.GetUserRoleFromContext(c)
	if role != service.RoleAdmin || c.GetString("auth_method") != service.AuditAuthMethodJWT ||
		adminaccess.FromContext(c.Request.Context()) != nil || len(c.Request.Header.Values("X-Api-Key")) != 0 ||
		len(c.Request.Header.Values("Authorization")) > 1 {
		response.ErrorWithDetails(c, http.StatusForbidden, "仅管理员会话可访问糖果巡检", "CANDY_MONITOR_FORBIDDEN", nil)
		c.Abort()
		return 0, false
	}
	return subject.UserID, true
}

// Handle captures a server-defined operation. Its arguments and actor are
// freshly derived per request, including after any authentication refresh.
func (h *CandyMonitorHandler) Handle(op string) gin.HandlerFunc {
	return func(c *gin.Context) {
		middleware.SetAuditAction(c, "admin.candy_monitor."+strings.ReplaceAll(op, "-", "_"))
		actor, ok := monitorActor(c)
		if !ok {
			return
		}
		if c.Request.Context().Err() != nil {
			c.Status(httputil.StatusClientClosedRequest)
			return
		}
		cmd, err := parseMonitorCommand(c, op)
		if err != nil {
			monitorError(c, err)
			return
		}
		ctx := c.Request.Context()
		if op == "cancel" || op == "emergency-stop" {
			// Once fully received and authorized, a stop intent should survive
			// closing the panel. Never detach a dispatch or an authorization.
			var done context.CancelFunc
			ctx, done = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer done()
		}
		if ctx.Err() != nil {
			c.Status(httputil.StatusClientClosedRequest)
			return
		}
		// Operation IDs are persisted alongside changes by the monitor store.
		// The generic idempotency helper can fail open and must not wrap this.
		if h == nil || h.service == nil {
			monitorError(c, candy.ErrUnavailable)
			return
		}
		data, err := h.service.Execute(ctx, actor, cmd)
		if err != nil {
			monitorError(c, err)
			return
		}
		if data == nil {
			monitorError(c, candy.ErrUnavailable)
			return
		}
		// Report.Rounds is optional in history summaries. A run detail,
		// including the result of cancellation before the first round,
		// must expose an array without mutating the stored report.
		if run, ok := data.(*candy.MonitorRun); ok && run != nil && run.Report != nil {
			data = struct {
				*candy.MonitorRun
				Report candyDetailReport `json:"report"`
			}{run, candyReportDetail(c, run.Report)}
		}
		middleware.SetAuditExtra(c, map[string]any{"result": "ok"})
		response.Success(c, data)
	}
}

func monitorError(c *gin.Context, err error) {
	status, reason, message := http.StatusServiceUnavailable, "CANDY_MONITOR_UNAVAILABLE", "巡检操作未能确认，请稍后重新查询"
	var tooLarge *http.MaxBytesError
	var readFailure *httputil.RequestBodyReadError
	switch {
	case errors.Is(err, candy.ErrInvalid):
		status, reason, message = http.StatusBadRequest, "CANDY_MONITOR_INVALID", "巡检参数无效"
	case errors.Is(err, candy.ErrNotFound):
		status, reason, message = http.StatusNotFound, "CANDY_MONITOR_NOT_FOUND", "巡检资源不存在"
	case errors.Is(err, candy.ErrPolicyInUse):
		status, reason, message = http.StatusConflict, "CANDY_MONITOR_POLICY_IN_USE", "请先处理未结处置并确认调度同步，再删除策略"
	case errors.Is(err, candy.ErrConflict):
		status, reason, message = http.StatusConflict, "CANDY_MONITOR_CONFLICT", "巡检状态已变化，请刷新或重新预览"
	case errors.Is(err, httputil.ErrRequestBodyMemoryBudget):
		c.Header("Retry-After", "1")
		status, reason, message = http.StatusServiceUnavailable, "CANDY_MONITOR_BUSY", "请稍后重试"
	case errors.As(err, &tooLarge):
		status, reason, message = http.StatusRequestEntityTooLarge, "CANDY_MONITOR_BODY_TOO_LARGE", "巡检请求过大"
	case errors.As(err, &readFailure):
		status = httputil.DescribeRequestBodyReadFailure(c.Request, readFailure).Status
		reason, message = "CANDY_MONITOR_INVALID", "无法完整读取巡检请求"
	case errors.Is(err, context.Canceled) && c.Request.Context().Err() != nil:
		status, reason, message = httputil.StatusClientClosedRequest, "CANDY_MONITOR_DISCONNECTED", "客户端已断开连接"
	}
	middleware.SetAuditExtra(c, map[string]any{"error_code": reason})
	response.ErrorWithDetails(c, status, message, reason, nil)
}
