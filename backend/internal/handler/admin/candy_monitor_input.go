package admin

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/gin-gonic/gin"
)

const (
	monitorBodyLimit = 8 << 10
	monitorMaxIDs    = 100
	monitorMaxID     = 1<<53 - 1 // IDs must round-trip exactly through JavaScript.
)

func parseMonitorCommand(c *gin.Context, op string) (candy.MonitorCommand, error) {
	cmd := candy.MonitorCommand{Op: op}
	if raw, present := c.Params.Get("id"); present {
		cmd.ID = monitorID(raw)
		if cmd.ID == 0 {
			return cmd, candy.ErrInvalid
		}
	}
	if c.Request.Method == http.MethodGet {
		if !emptyCandyBody(c.Request) || !monitorFilters(c.Request.URL.RawQuery, &cmd) {
			return cmd, candy.ErrInvalid
		}
		return cmd, nil
	}
	req := c.Request
	mediaType, params, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if req.URL.RawQuery != "" || req.Body == nil || err != nil || mediaType != "application/json" ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) ||
		len(req.Header.Values("Content-Type")) != 1 || len(req.Header.Values("Content-Encoding")) > 1 {
		return cmd, candy.ErrInvalid
	}
	if enc := c.GetHeader("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return cmd, candy.ErrInvalid
	}
	if req.ContentLength > monitorBodyLimit {
		return cmd, &http.MaxBytesError{Limit: monitorBodyLimit}
	}
	// Share ingress capacity with manual evaluations, including chunked
	// requests. A byte over the hard limit invalidates the entire operation.
	ctx, release := httputil.WithRequestBodyMemoryBudget(req.Context(), candyPlanBudget)
	defer release()
	req = req.WithContext(ctx)
	req.Body = http.MaxBytesReader(c.Writer, req.Body, monitorBodyLimit)
	body, err := httputil.ReadRequestBodyWithPrealloc(req)
	if err != nil {
		return cmd, err
	}
	if !parseMonitorBody(body, &cmd) {
		return cmd, candy.ErrInvalid
	}
	return cmd, nil
}

func monitorID(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || n > monitorMaxID || strconv.FormatInt(n, 10) != s {
		return 0
	}
	return n
}

func monitorFilters(raw string, cmd *candy.MonitorCommand) bool {
	// Three percent-encoded UTF-8 names can occupy up to 3,168 bytes.
	if len(raw) > 4096 {
		return false
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	if len(q["timezone"]) > 1 || len(q.Get("timezone")) > 512 ||
		(len(raw) > 512 && !q.Has("account_name") && !q.Has("group_name") && !q.Has("policy_name")) {
		return false
	}
	q.Del("timezone") // Added by the panel client. Policies have their own timezone.
	var statuses []string
	switch cmd.Op {
	case "policies":
		statuses = []string{"draft", "enabled", "paused", "expired", "inactive"}
	case "actions":
		statuses = []string{"removed", "restored", "taken_over", "conflict", "unresolved", "sync_pending"}
	case "runs":
		statuses = []string{"pending", "running", "cancelling", "cancelled", "completed", "failed", "expired", "skipped", "abnormal"}
	case "settings", "capabilities", "run", "action", "policy":
		return len(q) == 0
	default:
		return false
	}
	cmd.Page, cmd.PageSize = 1, 20
	for key, values := range q {
		if len(values) != 1 {
			return false
		}
		value := values[0]
		switch key {
		case "page":
			cmd.Page = candyPositiveInt(value)
		case "page_size":
			cmd.PageSize = candyPositiveInt(value)
		case "account_id", "group_id", "policy_id":
			id := monitorID(value)
			if id == 0 {
				return false
			}
			switch key {
			case "account_id":
				cmd.AccountID = id
			case "group_id":
				cmd.GroupID = id
			case "policy_id":
				cmd.PolicyID = id
			}
		case "account_name", "group_name", "policy_name":
			if value == "" {
				return false
			}
			switch key {
			case "account_name":
				cmd.AccountName = value
			case "group_name":
				cmd.GroupName = value
			case "policy_name":
				cmd.PolicyName = value
			}
		case "status":
			if !slices.Contains(statuses, value) {
				return false
			}
			cmd.Status = value
		default:
			return false
		}
	}
	return cmd.ValidNameFilters() && cmd.PageSize > 0 && cmd.PageSize <= 100 && cmd.Page > 0 && cmd.Page <= math.MaxInt/cmd.PageSize
}

// Every write has its own DTO. In particular, a preview of an existing strategy
// binds its version. No client can select an owner or control run origin.
func parseMonitorBody(body []byte, cmd *candy.MonitorCommand) bool {
	body = bytes.TrimLeft(body, " \r\n\t")
	if len(body) == 0 || body[0] != '{' {
		return false
	}
	decode := func(v any) bool {
		return json.Unmarshal(body, v, json.RejectUnknownMembers(true)) == nil
	}
	switch cmd.Op {
	case "summaries":
		var in struct {
			View       jsontext.Value `json:"view"`
			AccountIDs []int64        `json:"account_ids"`
		}
		if !decode(&in) || len(in.AccountIDs) == 0 || !monitorIDsValid(in.AccountIDs) {
			return false
		}
		if in.View != nil && (json.Unmarshal(in.View, &cmd.SummaryView) != nil || cmd.SummaryView != "trend") {
			return false
		}
		cmd.AccountIDs = in.AccountIDs
		return true
	case "preview-action":
		return decode(&struct{}{})
	case "preview", "options":
		var in struct {
			StartSiteVersion jsontext.Value     `json:"start_site_version"`
			PolicySchema     jsontext.Value     `json:"policy_schema"`
			Config           monitorConfigInput `json:"config"`
			Enabled          jsontext.Value     `json:"enabled"`
			PolicyID         jsontext.Value     `json:"policy_id"`
			Version          jsontext.Value     `json:"version"`
		}
		if !decode(&in) || !in.Config.apply(cmd, in.Enabled) {
			return false
		}
		if cmd.Op == "options" && (!cmd.Config.Continuous() || cmd.Start || len(in.StartSiteVersion) != 0) {
			return false
		}
		if len(in.PolicyID) == 0 && len(in.Version) == 0 {
			return len(in.PolicySchema) == 0 && len(in.StartSiteVersion) == 0
		}
		cmd.ID, cmd.Version = monitorID(string(in.PolicyID)), monitorID(string(in.Version))
		if cmd.ID == 0 || cmd.Version == 0 || !monitorPolicySchema(cmd, in.PolicySchema) {
			return false
		}
		return monitorStartSiteVersion(cmd, in.StartSiteVersion)
	case "update-settings":
		var in monitorSettingsInput
		return decode(&in) && in.apply(cmd)
	case "save-policy":
		var in struct {
			PolicySchema jsontext.Value     `json:"policy_schema"`
			OperationID  string             `json:"operation_id"`
			Version      *int64             `json:"version"`
			PreviewID    string             `json:"preview_id"`
			Config       monitorConfigInput `json:"config"`
			Enabled      jsontext.Value     `json:"enabled"`
		}
		if !decode(&in) || !validCandyID(in.PreviewID) || in.Version == nil ||
			*in.Version < 0 || *in.Version > monitorMaxID || (*in.Version == 0) != (cmd.ID == 0) ||
			!in.Config.apply(cmd, in.Enabled) || !monitorPolicySchema(cmd, in.PolicySchema) {
			return false
		}
		cmd.OperationID, cmd.PreviewID, cmd.Version = in.OperationID, in.PreviewID, *in.Version
	case "emergency-stop", "cancel":
		var in struct {
			OperationID string `json:"operation_id"`
		}
		if !decode(&in) {
			return false
		}
		cmd.OperationID = in.OperationID
	case "delete":
		var in struct {
			OperationID string `json:"operation_id"`
			Version     int64  `json:"version"`
		}
		if !decode(&in) || cmd.ID <= 0 || in.Version <= 0 || in.Version >= monitorMaxID {
			return false
		}
		cmd.OperationID, cmd.Version = in.OperationID, in.Version
	case "enable", "pause", "observe-once", "arm-removal", "disarm-removal",
		"authorize-retest", "revoke-retest", "authorize-restore", "revoke-restore", "restore", "take-over", "retry-sync":
		var in struct {
			StartSiteVersion jsontext.Value `json:"start_site_version"`
			OperationID      string         `json:"operation_id"`
			Version          int64          `json:"version"`
			PreviewID        *string        `json:"preview_id"`
		}
		// Omission or "" is permitted for revocation. An explicit null is not.
		in.PreviewID = new(string)
		if !decode(&in) || in.Version <= 0 || in.Version > monitorMaxID || in.PreviewID == nil ||
			(*in.PreviewID != "" && !validCandyID(*in.PreviewID)) {
			return false
		}
		switch cmd.Op {
		case "enable", "arm-removal", "authorize-retest", "authorize-restore", "restore", "take-over":
			if *in.PreviewID == "" {
				return false
			}
		}
		cmd.OperationID, cmd.PreviewID, cmd.Version = in.OperationID, *in.PreviewID, in.Version
		if !monitorStartSiteVersion(cmd, in.StartSiteVersion) {
			return false
		}
	default:
		return false
	}
	return validCandyID(cmd.OperationID)
}

func monitorStartSiteVersion(cmd *candy.MonitorCommand, raw jsontext.Value) bool {
	if len(raw) == 0 {
		return true
	}
	cmd.StartSiteVersion = monitorID(string(raw))
	return cmd.StartSiteVersion != 0 && cmd.ValidStartSiteVersion()
}

func monitorPolicySchema(cmd *candy.MonitorCommand, schema jsontext.Value) bool {
	if len(schema) == 0 {
		return true
	}
	if cmd.ID == 0 || !cmd.Config.Continuous() || string(schema) != "2" {
		return false
	}
	cmd.PolicySchema = 2
	return true
}

func monitorIDsValid(ids []int64) bool {
	if ids == nil || len(ids) > monitorMaxIDs {
		return false
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || id > monitorMaxID || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

type monitorSettingsInput struct {
	OperationID      string `json:"operation_id"`
	Version          int64  `json:"version"`
	Enabled          *bool  `json:"enabled"`
	AllowRemoval     *bool  `json:"allow_removal"`
	AllowAutoRestore *bool  `json:"allow_auto_restore"`
	DailyBudget      int    `json:"daily_budget"`
	AccountBudget    int    `json:"account_budget"`
	Concurrency      int    `json:"concurrency"`
}

func (in monitorSettingsInput) apply(cmd *candy.MonitorCommand) bool {
	if !validCandyID(in.OperationID) || in.Version < 1 || in.Version > monitorMaxID ||
		in.Enabled == nil || in.AllowRemoval == nil || in.AllowAutoRestore == nil ||
		(*in.AllowRemoval && !*in.Enabled) || (*in.AllowAutoRestore && !*in.AllowRemoval) ||
		in.DailyBudget < 1 || in.DailyBudget > 10000 || in.AccountBudget < 1 || in.AccountBudget > 100 ||
		in.Concurrency < 1 || in.Concurrency > 8 {
		return false
	}
	cmd.OperationID, cmd.Version = in.OperationID, in.Version
	cmd.Settings = candy.MonitorSettings{
		Version: in.Version, Enabled: *in.Enabled, AllowRemoval: *in.AllowRemoval, AllowAutoRestore: *in.AllowAutoRestore,
		DailyBudget: in.DailyBudget, AccountBudget: in.AccountBudget, Concurrency: in.Concurrency,
	}
	return true
}

// Missing and null values must not silently broaden the account scope,
// shift the schedule to midnight or grant a different cost authorization.
type monitorConfigInput struct {
	Name              string  `json:"name"`
	AccountIDs        []int64 `json:"account_ids"`
	GroupID           *int64  `json:"group_id"`
	Model             string  `json:"model"`
	Effort            string  `json:"effort"`
	Mode              string  `json:"mode"`
	Rounds            int     `json:"rounds"`
	IntervalMinutes   *int    `json:"interval_minutes"`
	WindowMinutes     *int    `json:"window_minutes"`
	Timezone          string  `json:"timezone"`
	StartHour         *int    `json:"start_hour"`
	EndHour           *int    `json:"end_hour"`
	DailyBudget       *int    `json:"daily_budget"`
	DurationDays      *int    `json:"duration_days"`
	AcceptUnknownCost *bool   `json:"accept_unknown_cost"`
	// Presence matters: even explicit null must not be silently accepted
	// as the absence of an authorization field on a legacy policy.
	IntervalSeconds  jsontext.Value `json:"interval_seconds"`
	FailureAction    jsontext.Value `json:"failure_action"`
	FailureThreshold jsontext.Value `json:"failure_threshold"`
	TargetGroupID    jsontext.Value `json:"target_group_id"`
	AccountType      jsontext.Value `json:"account_type"`
	RecoveryMode     jsontext.Value `json:"recovery_mode"`
}

func (in monitorConfigInput) apply(cmd *candy.MonitorCommand, enabled jsontext.Value) bool {
	if in.GroupID == nil || *in.GroupID < 0 || *in.GroupID > monitorMaxID || !monitorIDsValid(in.AccountIDs) ||
		(*in.GroupID == 0 && len(in.AccountIDs) == 0) || in.StartHour == nil || in.AcceptUnknownCost == nil ||
		in.IntervalMinutes == nil || in.WindowMinutes == nil || in.EndHour == nil || in.DailyBudget == nil || in.DurationDays == nil ||
		strings.TrimSpace(in.Name) == "" || utf8.RuneCountInString(in.Name) > 64 || strings.IndexFunc(in.Name, unicode.IsControl) >= 0 ||
		!candyModelID.MatchString(in.Model) || (in.Mode != "random" && in.Mode != "fixed" && in.Mode != "mixed") {
		return false
	}
	if !candy.ValidEffort(in.Effort) {
		return false
	}
	cmd.Config = candy.MonitorConfig{
		Name: in.Name, AccountIDs: in.AccountIDs, GroupID: *in.GroupID,
		Model: in.Model, Effort: in.Effort, Mode: in.Mode, Rounds: in.Rounds,
		IntervalMinutes: *in.IntervalMinutes, WindowMinutes: *in.WindowMinutes, Timezone: in.Timezone,
		StartHour: *in.StartHour, EndHour: *in.EndHour, DailyBudget: *in.DailyBudget,
		DurationDays: *in.DurationDays, AcceptUnknownCost: *in.AcceptUnknownCost,
	}
	if len(enabled) > 0 {
		return in.applyContinuous(cmd, enabled)
	}
	// Legacy saves always bind a frozen, non-empty set of accounts.
	if (cmd.Op == "save-policy" && len(in.AccountIDs) == 0) || len(in.IntervalSeconds) != 0 ||
		len(in.FailureAction) != 0 || len(in.FailureThreshold) != 0 || len(in.TargetGroupID) != 0 ||
		len(in.AccountType) != 0 || len(in.RecoveryMode) != 0 {
		return false
	}
	_, err := candy.NewSchedule(cmd.Config)
	return err == nil
}

func (in monitorConfigInput) applyContinuous(cmd *candy.MonitorCommand, enabled jsontext.Value) bool {
	if enabled.Kind() != jsontext.KindTrue && enabled.Kind() != jsontext.KindFalse {
		return false
	}
	if json.Unmarshal(in.IntervalSeconds, &cmd.Config.IntervalSeconds) != nil ||
		json.Unmarshal(in.FailureAction, &cmd.Config.FailureAction) != nil ||
		json.Unmarshal(in.FailureThreshold, &cmd.Config.FailureThreshold) != nil {
		return false
	}
	// A zero destination may be omitted on round-trip. Explicit null is
	// ambiguous even when the current action does not move accounts.
	if len(in.TargetGroupID) != 0 && (in.TargetGroupID.Kind() != jsontext.KindNumber ||
		json.Unmarshal(in.TargetGroupID, &cmd.Config.TargetGroupID) != nil) {
		return false
	}
	if len(in.AccountType) > 0 && (json.Unmarshal(in.AccountType, &cmd.Config.AccountType) != nil || cmd.Config.AccountType == "") {
		return false
	}
	if len(in.RecoveryMode) > 0 && (json.Unmarshal(in.RecoveryMode, &cmd.Config.RecoveryMode) != nil || cmd.Config.RecoveryMode == "") {
		return false
	}
	if !cmd.Config.ValidContinuous() {
		return false
	}
	cmd.Start = enabled.Kind() == jsontext.KindTrue
	return true
}
