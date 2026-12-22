package admin

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type candyEvaluationService interface {
	Options(context.Context, int64, int64) (candy.Options, error)
	Create(context.Context, candy.Report) (*candy.Report, error)
	RunRound(context.Context, candy.Key, int) (*candy.Report, error)
	Cancel(context.Context, candy.Key) (*candy.Report, error)
	List(context.Context, int64, int64, int, int) ([]candy.Report, int64, error)
	Get(context.Context, candy.Key) (*candy.Report, error)
}

type CandyEvaluationHandler struct {
	service candyEvaluationService
}

func NewCandyEvaluationHandler(s *service.CandyEvaluationService) *CandyEvaluationHandler {
	return &CandyEvaluationHandler{service: s}
}

func (h *CandyEvaluationHandler) Options(c *gin.Context) {
	in := candyRequest(c, "options")
	if in == nil {
		return
	}
	opts, err := h.service.Options(c.Request.Context(), in.AccountID, in.AdminID)
	if err != nil {
		candyError(c, err)
		return
	}
	if opts.Models == nil {
		opts.Models = []candy.Model{}
	}
	response.Success(c, opts)
}

func (h *CandyEvaluationHandler) Create(c *gin.Context) {
	in := candyRequest(c, "create")
	if in == nil {
		return
	}
	plan, ok := candyPlan(c)
	if !ok {
		return
	}
	plan.AccountID, plan.AdminID = in.AccountID, in.AdminID
	middleware.SetAuditExtra(c, map[string]any{"requested_count": plan.Planned})
	report, err := h.service.Create(c.Request.Context(), plan)
	candyDetail(c, plan.Key(), report, err)
}

func (h *CandyEvaluationHandler) RunRound(c *gin.Context) {
	in := candyRequest(c, "run")
	if in == nil {
		return
	}
	number := candyPositiveInt(c.Param("round"))
	if number == 0 || number > candy.MaxRounds {
		candyError(c, candy.ErrInvalid)
		return
	}
	// The store owns dispatch idempotency. Keep the HTTP cancellation signal.
	report, err := h.service.RunRound(c.Request.Context(), in.Key, number)
	candyDetail(c, in.Key, report, err)
}

func (h *CandyEvaluationHandler) Cancel(c *gin.Context) {
	in := candyRequest(c, "cancel")
	if in == nil {
		return
	}
	report, err := h.service.Cancel(c.Request.Context(), in.Key)
	candyDetail(c, in.Key, report, err)
}

func (h *CandyEvaluationHandler) List(c *gin.Context) {
	in := candyRequest(c, "list")
	if in == nil {
		return
	}
	items, total, err := h.service.List(c.Request.Context(), in.AccountID, in.AdminID, in.page, in.pageSize)
	if err != nil {
		candyError(c, err)
		return
	}
	// History lists are summaries, even if a store returns the full records.
	summaries := make([]candy.Report, 0, len(items))
	for _, item := range items {
		if item.AccountID != in.AccountID || item.AdminID != in.AdminID {
			candyError(c, candy.ErrNotFound)
			return
		}
		item.Rounds = nil
		summaries = append(summaries, item)
	}
	response.Paginated(c, summaries, total, in.page, in.pageSize)
}

func (h *CandyEvaluationHandler) Get(c *gin.Context) {
	h.read(c, "read")
}

func (h *CandyEvaluationHandler) Export(c *gin.Context) {
	h.read(c, "export")
}

func (h *CandyEvaluationHandler) read(c *gin.Context, action string) {
	in := candyRequest(c, action)
	if in == nil {
		return
	}
	report, err := h.service.Get(c.Request.Context(), in.Key)
	candyDetail(c, in.Key, report, err)
}

func candyDetail(c *gin.Context, key candy.Key, report *candy.Report, err error) {
	if err != nil {
		candyError(c, err)
		return
	}
	if report == nil || report.Key() != key {
		candyError(c, candy.ErrNotFound)
		return
	}
	middleware.SetAuditExtra(c, map[string]any{"result": report.Status})
	response.Success(c, candyReportDetail(c, report))
}

type candyDetailReport struct {
	*candy.Report
	Rounds          []candy.Round `json:"rounds"`
	RateLimitSchema int           `json:"rate_limit_schema,omitempty"`
}

// Clients already running before the rollout reject any extra round field,
// including on replay, cancellation and export. Opt in via the existing
// safelisted Accept header. Never mutate the store's immutable snapshot.
func candyReportDetail(c *gin.Context, report *candy.Report) candyDetailReport {
	c.Writer.Header().Add("Vary", "Accept")
	rounds := report.Rounds
	if rounds == nil {
		rounds = []candy.Round{}
	}
	media, params, err := mime.ParseMediaType(c.GetHeader("Accept"))
	if err == nil && media == "application/json" && params["candy-rate-limit"] == "1" {
		return candyDetailReport{Report: report, Rounds: rounds, RateLimitSchema: 1}
	}
	if len(rounds) > 0 {
		rounds = append([]candy.Round(nil), rounds...)
		for i := range rounds {
			rounds[i].RateLimit = nil
		}
	}
	return candyDetailReport{Report: report, Rounds: rounds}
}

type candyInput struct {
	candy.Key
	page, pageSize int
}

// Admin API keys can have an admin subject, including the site's first admin.
// Derive ownership from the authenticated JWT only, never from request fields.
func candyRequest(c *gin.Context, action string) *candyInput {
	c.Header("Cache-Control", "no-store")
	middleware.SetAuditAction(c, "admin.accounts.candy_evaluations."+action)
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "需要管理员登录")
		return nil
	}
	role, _ := middleware.GetUserRoleFromContext(c)
	if role != service.RoleAdmin || c.GetString("auth_method") != service.AuditAuthMethodJWT ||
		adminaccess.FromContext(c.Request.Context()) != nil || c.GetHeader("X-API-Key") != "" {
		response.ErrorWithDetails(c, http.StatusForbidden, "仅管理员 JWT 会话可访问评测", "CANDY_FORBIDDEN", nil)
		return nil
	}
	// A validated cancellation may outlive its browser connection. The
	// service persists it with a separate, short write deadline.
	if action != "cancel" && c.Request.Context().Err() != nil {
		c.Status(httputil.StatusClientClosedRequest)
		return nil
	}

	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || accountID <= 0 || strconv.FormatInt(accountID, 10) != c.Param("id") {
		candyError(c, candy.ErrInvalid)
		return nil
	}
	in := &candyInput{Key: candy.Key{AccountID: accountID, AdminID: subject.UserID}}
	if action != "create" && action != "options" && action != "list" {
		in.ID = c.Param("report_id")
		if !validCandyID(in.ID) {
			candyError(c, candy.ErrInvalid)
			return nil
		}
	}
	if !in.parseQuery(c.Request, action == "list") || (action != "create" && !emptyCandyBody(c.Request)) {
		candyError(c, candy.ErrInvalid)
		return nil
	}
	return in
}

func validCandyID(raw string) bool {
	id, err := uuid.Parse(raw)
	return err == nil && id.Version() == 4 && id.Variant() == uuid.RFC4122 && id.String() == raw
}

func candyPositiveInt(raw string) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || strconv.Itoa(n) != raw {
		return 0
	}
	return n
}

func (in *candyInput) parseQuery(req *http.Request, history bool) bool {
	raw := req.URL.RawQuery
	if req.Method != http.MethodGet {
		return raw == ""
	}
	if len(raw) > 512 {
		return false
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	in.page, in.pageSize = 1, 10
	for k, values := range q {
		if len(values) != 1 {
			return false
		}
		switch {
		case k == "timezone":
			continue // The panel client attaches this to every GET.
		case history && k == "page":
			in.page = candyPositiveInt(values[0])
		case history && k == "page_size":
			in.pageSize = candyPositiveInt(values[0])
		default:
			return false
		}
	}
	return in.pageSize > 0 && in.pageSize <= 100 && in.page > 0 && in.page <= math.MaxInt/in.pageSize
}

func emptyCandyBody(req *http.Request) bool {
	if req.ContentLength > 0 {
		return false
	}
	if req.Body == nil || req.Body == http.NoBody {
		return true
	}
	// A chunked request can have a body even without a Content-Length header.
	var probe [1]byte
	n, err := req.Body.Read(probe[:])
	return n == 0 && err == io.EOF
}

const candyPlanLimit = 4 << 10

var (
	candyModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// Panel routes do not normally have a body budget. Share a bounded one
	// across plan uploads, respecting any budget already present in context.
	candyPlanBudget = httputil.NewBodyMemoryBudget(1 << 20)
)

type candyCreateRequest struct {
	ReportID string `json:"report_id"`
	Model    string `json:"model"`
	Effort   string `json:"effort"`
	Mode     string `json:"mode"`
	Rounds   int    `json:"rounds"`
}

func (r candyCreateRequest) valid() bool {
	if !validCandyID(r.ReportID) || !candyModelID.MatchString(r.Model) || r.Rounds < 1 || r.Rounds > candy.MaxRounds {
		return false
	}
	if r.Mode != "fixed" && r.Mode != "random" && r.Mode != "mixed" {
		return false
	}
	// Exact model and effort availability is rechecked by the service.
	return candy.ValidEffort(r.Effort)
}

func candyPlan(c *gin.Context) (candy.Report, bool) {
	req := c.Request
	if req.ContentLength > candyPlanLimit {
		candyError(c, &http.MaxBytesError{Limit: candyPlanLimit})
		return candy.Report{}, false
	}
	encoding := c.GetHeader("Content-Encoding")
	if req.Body == nil || (encoding != "" && !strings.EqualFold(encoding, "identity")) ||
		(c.ContentType() != "" && c.ContentType() != "application/json") {
		candyError(c, candy.ErrInvalid)
		return candy.Report{}, false
	}
	ctx, release := httputil.WithRequestBodyMemoryBudget(req.Context(), candyPlanBudget)
	defer release()
	req = req.WithContext(ctx)
	req.Body = http.MaxBytesReader(c.Writer, req.Body, candyPlanLimit)
	body, err := httputil.ReadRequestBodyWithPrealloc(req)
	if err != nil {
		candyError(c, err)
		return candy.Report{}, false
	}
	// JSON v2 rejects duplicate names, malformed UTF-8 and trailing values.
	var input candyCreateRequest
	if json.Unmarshal(body, &input, json.RejectUnknownMembers(true)) != nil || !input.valid() {
		candyError(c, candy.ErrInvalid)
		return candy.Report{}, false
	}
	return candy.Report{ID: input.ReportID, Model: input.Model, Effort: input.Effort, Mode: input.Mode, Planned: input.Rounds}, true
}

// Only stable, local error classifications leave the handler. An upstream
// failure is a successful read of a failed round and never reaches this path.
func candyError(c *gin.Context, err error) {
	var tooLarge *http.MaxBytesError
	var readFailure *httputil.RequestBodyReadError
	status, reason, message := http.StatusInternalServerError, "CANDY_INTERNAL", "评测操作未能确认，请重新查询报告"
	switch {
	case errors.Is(err, candy.ErrInvalid):
		status, reason, message = http.StatusBadRequest, "CANDY_INVALID_REQUEST", "评测参数无效"
	case errors.Is(err, candy.ErrNotFound):
		status, reason, message = http.StatusNotFound, "CANDY_NOT_FOUND", "账号或评测报告不存在"
	case errors.Is(err, candy.ErrConflict):
		status, reason, message = http.StatusConflict, "CANDY_CONFLICT", "评测状态冲突，请重新查询报告"
	case errors.Is(err, candy.ErrCancelled):
		status, reason, message = http.StatusConflict, "CANDY_CANCELLED", "评测已取消"
	case errors.Is(err, candy.ErrUnavailable):
		status, reason, message = http.StatusConflict, "CANDY_UNAVAILABLE", "账号当前不可评测"
	case errors.Is(err, candy.ErrRandomSource):
		status, reason, message = http.StatusServiceUnavailable, "CANDY_RANDOM_SOURCE", "无法生成随机题"
	case errors.Is(err, httputil.ErrRequestBodyMemoryBudget):
		c.Header("Retry-After", "1")
		status, reason, message = http.StatusServiceUnavailable, "CANDY_BUSY", "请稍后重试"
	case errors.As(err, &tooLarge):
		status, reason, message = http.StatusRequestEntityTooLarge, "CANDY_BODY_TOO_LARGE", "评测请求过大"
	case errors.As(err, &readFailure):
		failure := httputil.DescribeRequestBodyReadFailure(c.Request, readFailure)
		status, reason, message = failure.Status, "CANDY_INVALID_REQUEST", "无法完整读取评测请求"
	}
	middleware.SetAuditExtra(c, map[string]any{"error_code": reason})
	response.ErrorWithDetails(c, status, message, reason, nil)
}
