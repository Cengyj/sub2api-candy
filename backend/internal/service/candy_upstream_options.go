package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// CandyOptions uses only local capabilities. The connectivity test's model
// discovery would contact the upstream before the administrator presses Start.
func (s *AccountTestService) CandyOptions(ctx context.Context, account *Account) candy.Options {
	options, _ := s.candyPreflight(ctx, account, "")
	return options
}

// A policy already names the model to check. Keep the full catalog for
// discovery and callers which provide their own selection semantics.
func candyOptionsForModel(ctx context.Context, caller candyCaller, a *Account, model string) candy.Options {
	if s, ok := caller.(*AccountTestService); ok {
		options, _ := s.candyPreflight(ctx, a, model)
		return options
	}
	return caller.CandyOptions(ctx, a)
}

type candyTarget struct {
	account                *Account
	endpoint, token, proxy string
}

func (s *AccountTestService) candyPreflight(ctx context.Context, source *Account, model string) (candy.Options, candyTarget) {
	// Manual checks and dispatch gates always read a fresh quota policy.
	return s.candyPreflightWithQuota(ctx, source, model, func() *candyQuotaSettings { return s.readCandyQuotaSettings(ctx) })
}

func (s *AccountTestService) candyPreflightWithQuota(ctx context.Context, source *Account, model string, quota func() *candyQuotaSettings) (candy.Options, candyTarget) {
	reject := func(reason string) (candy.Options, candyTarget) {
		return candy.Options{Models: []candy.Model{}, UnavailableReason: reason}, candyTarget{}
	}
	if source == nil || source.ID <= 0 || (!source.IsOpenAIApiKey() && !source.IsOpenAIOAuth()) ||
		source.IsCredentialShadow() || source.IsSyntheticUITest() || !candyDirectAuth(source) ||
		!source.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses) {
		return reject("unsupported_account")
	}
	// Do not rely on the gateway's backwards-compatible "unknown means yes".
	// A manual force-responses mode is explicit, but a contradictory probe is
	// insufficient to justify a potentially paid call.
	if source.IsOpenAIApiKey() {
		confirmed := openai_compat.ResolveResponsesSupport(source.Extra) == openai_compat.ResponsesSupportYes
		if probed, set := source.Extra[openai_compat.ExtraKeyResponsesSupported]; !confirmed || (set && probed != true) {
			return reject("responses_unconfirmed")
		}
	}
	if s == nil || s.openaiGatewayService == nil || s.settingService == nil || s.settingService.settingRepo == nil || ctx.Err() != nil {
		return reject("account_unavailable")
	}
	// Plugin transports can own routing and retries. Never bypass an active
	// binding or assume it implements the single-dispatch guarantee.
	if s.pluginManager.ShouldRouteOpenAIOAuth(source) {
		return reject("plugin_unsupported")
	}

	// Model/header lookups populate per-account caches. Keep them local to
	// this request, leaving the source snapshot and its nested maps untouched.
	account := *source
	if !account.IsSchedulable() || account.IsOpenAITokenExpired() ||
		!openAICodexSnapshotIdentityTrusted(&account) ||
		s.candyRuntimeBlocked(&account) ||
		quota().reached(ctx, &account) {
		return reject("account_unavailable")
	}
	target, ok := s.candyTarget(&account)
	if !ok {
		return reject("account_unavailable")
	}
	models := s.candyModels(ctx, &account, model)
	if len(models) == 0 {
		return reject("unsupported_model")
	}
	return candy.Options{Models: models}, target
}

// The ordinary scheduler's checks may evict cooldowns, update LRU order or
// clear a local block after a stale DB read. Evaluations only observe them.
func (s *AccountTestService) candyRuntimeBlocked(account *Account) bool {
	gateway := s.openaiGatewayService
	now := time.Now()
	if value, ok := gateway.openaiAccountRuntimeBlockUntil.Load(account.ID); ok {
		if until, valid := value.(time.Time); !valid || now.Before(until) {
			return true
		}
	}
	key, ok := openAIProxyStreamCircuitKeyForAccount(account)
	if !ok {
		return false
	}
	circuit := gateway.getOpenAIProxyStreamCircuit()
	circuit.mu.Lock()
	defer circuit.mu.Unlock()
	return !circuit.settings.disabled && now.Before(circuit.entries[key].blockedUntil)
}

func (s *AccountTestService) candyModelRuntimeBlocked(account *Account, id string) bool {
	key, ok := openAIAccountModelTransientKey(account.ID, canonicalOpenAIAccountSchedulingModel(account, id))
	if !ok {
		return true
	}
	state := s.openaiGatewayService.getOpenAIAccountModelTransientState()
	state.mu.Lock()
	defer state.mu.Unlock()
	return time.Now().Before(state.entries[key].blockUntil)
}

func candyDirectAuth(a *Account) bool {
	if a.IsOpenAIPersonalAccessToken() || a.IsOpenAIAgentIdentity() ||
		strings.HasPrefix(strings.TrimSpace(a.GetOpenAIAccessToken()), "at-") ||
		strings.HasPrefix(strings.TrimSpace(a.GetOpenAIProtocolAPIKey()), "at-") ||
		a.GetCredential("agent_runtime_id") != "" || a.GetCredential("agent_private_key") != "" {
		return false
	}
	for _, key := range []string{openAIAuthModeCredentialKey, openAIAuthModeLegacyCredentialKey} {
		if a.Credentials[key] == nil {
			continue
		}
		raw, ok := a.Credentials[key].(string)
		if !ok {
			return false
		}
		mode := strings.ToLower(strings.TrimSpace(raw))
		if mode == "" || (a.IsOpenAIOAuth() && mode == "oauth") ||
			(a.IsOpenAIApiKey() && (mode == "apikey" || mode == "api_key")) {
			continue
		}
		return false
	}
	return true
}

// Only the built-in identifiers are static. Mappings, account metadata,
// quota and model cooldowns are checked on each invocation.
var candyBuiltinCatalog = func() map[string]bool {
	ids := make(map[string]bool, len(openai.DefaultModels))
	for _, candidate := range openai.DefaultModels {
		id := candidate.ID
		ids[id] = isOpenAICodexReasoningGPTModel(id) && isOfficialOpenAICodexCatalogModel(id)
	}
	return ids
}()

func (s *AccountTestService) candyModels(ctx context.Context, account *Account, requested string) []candy.Model {
	account.PrepareSharedSnapshot()
	snapshot := account.GetUpstreamModelMetadataSnapshot()
	if account.Extra[UpstreamModelMetadataExtraKey] != nil && snapshot == nil {
		return nil // an unreadable catalog must not expand the selection
	}
	// Invalid legacy mappings would otherwise be treated as an empty allowlist.
	if raw := account.Credentials["model_mapping"]; raw != nil {
		mapping, ok := raw.(map[string]any)
		if !ok || len(mapping) != len(account.GetModelMapping()) {
			return nil
		}
	}
	// IsModelSupported below enforces any active account allowlist. A
	// passthrough account can retain an old mapping that no longer applies.
	source := "builtin"
	if len(account.GetModelMapping()) > 0 && (!account.IsOpenAIPassthroughEnabled() || account.IsOpenAIPassthroughModelFilterEnabled()) {
		source = "account"
	} else if snapshot != nil {
		source = "catalog"
	}
	catalog := candyBuiltinCatalog
	candidates := openai.DefaultModels
	// A direct name always wins over aliases for the same destination.
	// For a mapping keep the normal enumeration and its tie-breaking order.
	if catalog[requested] && ResolveOpenAIAccountUpstreamModelForRequest(account, requested, false) == requested {
		candidates = []openai.Model{{ID: requested}}
	}

	var direct, mapped []candy.Model
	seen := make(map[string]bool)
	for _, candidate := range candidates {
		id := candidate.ID
		if !catalog[id] || !account.IsModelSupported(id) || !account.IsSchedulableForModelWithContext(ctx, id) ||
			s.candyModelRuntimeBlocked(account, id) {
			continue
		}
		// Keep the scheduler's exact passthrough and normalization semantics.
		// Reject arbitrary aliases before a permissive normalizer could turn an
		// unknown mapping target into a familiar model name.
		upstream := ResolveOpenAIAccountUpstreamModelForRequest(account, id, false)
		if !catalog[upstream] || account.isRateLimitActiveForKey(upstream) ||
			(!account.IsOpenAIPassthroughEnabled() && !catalog[account.GetMappedModel(id)]) {
			continue
		}
		var metadata UpstreamModelMetadata
		if snapshot != nil {
			var ok bool
			metadata, ok = snapshot.Models[upstream]
			if !ok || (metadata.ID != "" && metadata.ID != upstream) {
				continue
			}
		}
		efforts := candyEfforts(upstream, metadata)
		if len(efforts) == 0 {
			continue
		}
		// Never advertise a default that was filtered out for this target.
		preferred := metadata.DefaultReasoningLevel
		if !slices.Contains(efforts, preferred) {
			preferred = "medium"
			if !slices.Contains(efforts, preferred) {
				preferred = efforts[0]
			}
		}
		model := candy.Model{
			ID: id, UpstreamModel: upstream, Efforts: efforts,
			Source: source, DefaultEffort: preferred,
		}
		if id == upstream {
			direct = append(direct, model)
			seen[upstream] = true
		} else {
			mapped = append(mapped, model)
		}
	}
	// Prefer the canonical name. A mapping-only allowlist still works, with
	// the request name and actual outbound target both visible to the admin.
	for _, model := range mapped {
		if !seen[model.UpstreamModel] {
			direct = append(direct, model)
			seen[model.UpstreamModel] = true
		}
	}
	return direct
}

func candyEfforts(model string, metadata UpstreamModelMetadata) []string {
	if (metadata.Reasoning != nil && !*metadata.Reasoning) ||
		(len(metadata.InputModalities) != 0 && !slices.Contains(metadata.InputModalities, "text")) {
		return nil
	}
	var efforts []string
	for _, level := range configuredCodexGPTReasoningLevels(model) {
		// "ultra" is a Codex delegation workflow, not an effort to send on the wire.
		if level.Effort != "ultra" && (len(metadata.SupportedReasoningLevels) == 0 ||
			slices.Contains(metadata.SupportedReasoningLevels, level.Effort)) {
			efforts = append(efforts, level.Effort)
		}
	}
	return efforts
}

type candyQuotaSettings struct {
	thresholds map[string]int
	pause      OpsOpenAIAccountQuotaAutoPauseSettings
}

func (s *AccountTestService) readCandyQuotaSettings(ctx context.Context) *candyQuotaSettings {
	readCtx, cancel := context.WithTimeout(ctx, accountSchedulingThresholdsDBTimeout)
	defer cancel()
	values, err := s.settingService.settingRepo.GetMultiple(readCtx, []string{SettingKeyOpsAdvancedSettings, SettingKeyAccountSchedulingThresholds})
	if err != nil {
		return nil
	}
	thresholds, err := parseAccountSchedulingThresholdsSetting(values[SettingKeyAccountSchedulingThresholds])
	if err != nil {
		return nil
	}
	cfg := defaultOpsAdvancedSettings()
	if raw := strings.TrimSpace(values[SettingKeyOpsAdvancedSettings]); raw != "" {
		if json.Unmarshal([]byte(raw), cfg) != nil {
			return nil
		}
		normalizeOpsAdvancedSettings(cfg)
	}
	return &candyQuotaSettings{thresholds: thresholds, pause: cfg.OpenAIAccountQuotaAutoPause}
}

// Use pure evaluators. The scheduler's quota gate can enqueue a reset or write
// a temporary pause. An unreadable quota policy blocks every affected account.
func (q *candyQuotaSettings) reached(ctx context.Context, account *Account) bool {
	if q == nil {
		return true
	}
	now := time.Now()
	if EvaluateAccountSchedulingThreshold(account, q.thresholds, now).ShouldPause {
		return true
	}
	pause5h, pause7d := resolveOpenAIQuotaAutoPauseThresholds(withOpenAIQuotaAutoPauseSettings(ctx, q.pause), account)
	reset := ResolveOpenAIAutoResetCreditConfig(account)
	reached := func(window string, pause, resetAt float64, resetDisabled bool) bool {
		used, ok := resolveOpenAIQuotaUtilization(account.Extra, window, now)
		if !ok {
			return false
		}
		pauseDisabled := resolveAccountExtraBool(account.Extra, "auto_pause_"+window+"_disabled")
		return used >= 1 || (!pauseDisabled && pause > 0 && used >= pause) ||
			(reset.Enabled && !resetDisabled && used >= resetAt)
	}
	return reached("5h", pause5h, reset.Threshold5h, reset.Disabled5h) ||
		reached("7d", pause7d, reset.Threshold7d, reset.Disabled7d)
}
