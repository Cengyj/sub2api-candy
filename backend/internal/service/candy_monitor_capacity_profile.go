package service

import (
	"context"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"golang.org/x/net/publicsuffix"
)

type candyCapacityProfile struct {
	models              map[string]candyCapacityModel
	compact, embeddings bool
	ws                  string
	origin              string
}

type candyCapacityModel struct {
	upstream string
	efforts  []string
	metadata UpstreamModelMetadata
}

// Enumerate only bounded, exact model sets. An unrestricted account may
// accept arbitrary aliases that are invisible to the candy model catalog.
func candyCapacityModels(a *Account, group *Group) ([]string, bool) {
	mapping := a.GetModelMapping()
	var names []string
	if len(mapping) > 0 {
		for name, upstream := range mapping {
			if name != upstream || name != strings.TrimSpace(name) || name == "" || strings.Contains(name, "*") {
				return nil, false
			}
			if group.ModelAllowlist.Allows(name) {
				names = append(names, name)
			}
		}
	} else if group.ModelAllowlist.Enabled {
		for _, name := range group.ModelAllowlist.Models {
			if name == "" || strings.Contains(name, "*") || name != strings.TrimSpace(name) {
				return nil, false
			}
			names = append(names, name)
		}
	}
	if len(names) == 0 || len(names) > 64 {
		return nil, false
	}
	slices.Sort(names)
	return slices.Compact(names), true
}

// A configured limit with an unknown future per-request cost cannot prove
// capacity for a redistributed workload. Ordinary candy preflight has
// already applied the current quotas, cooldowns and scheduling thresholds.
func candyCapacityQuota(a *Account) bool {
	if a.QuotaDimensionOrDefault() != QuotaDimensionGlobal || ResolveOpenAIAutoResetCreditConfig(a).Enabled {
		return false
	}
	for _, key := range []string{"quota_limit", "quota_daily_limit", "quota_weekly_limit", "window_cost_limit", "base_rpm"} {
		if _, set := a.Extra[key]; set {
			if value, ok := resolveAccountExtraNumber(a.Extra, key); !ok || value != 0 {
				return false
			}
		}
	}
	if a.IsOpenAIApiKey() {
		return a.Extra["openai_responses_supported"] == true
	}
	if !a.IsOpenAIOAuth() || a.GetOpenAITokenExpiresAt() == nil || a.GetOpenAITokenExpiresAt().Before(time.Now().Add(2*time.Minute)) {
		return false
	}
	now := time.Now()
	age := now.Sub(a.getExtraTime("codex_usage_updated_at"))
	if age < 0 || age > 15*time.Minute || !openAICodexSnapshotIdentityTrusted(a) {
		return false
	}
	for _, window := range []string{"5h", "7d"} {
		used, ok := resolveAccountExtraNumber(a.Extra, "codex_"+window+"_used_percent")
		if !ok || math.IsNaN(used) || used < 0 || used >= 100 || !openAIQuotaWindowResetPending(a.Extra, window, now) {
			return false
		}
	}
	return true
}

func candyCapacityCredential(a *Account) string {
	if a.IsOpenAIOAuth() {
		return a.GetOpenAIAccessToken()
	}
	return a.GetOpenAIProtocolAPIKey()
}

// For business traffic a different hostname alone is insufficient. Require
// an explicit quota owner in the account metadata. Conflicting identities
// are unsafe even when the access tokens differ.
func candyCapacityOwner(a *Account) string {
	var owner string
	for _, fields := range []map[string]any{a.Credentials, a.Extra} {
		for _, key := range []string{"organization_id", "org_id", "workspace_id", "chatgpt_workspace_id"} {
			value, ok := fields[key]
			if !ok || value == nil {
				continue
			}
			id, ok := value.(string)
			if !ok {
				return ""
			}
			id = strings.ToLower(strings.TrimSpace(id))
			if id == "" {
				continue
			}
			if owner != "" && owner != id {
				return ""
			}
			owner = id
		}
	}
	if owner == "" && a.IsOpenAIOAuth() {
		return strings.ToLower(strings.TrimSpace(a.GetChatGPTAccountID()))
	}
	return owner
}

// Different account IDs, tokens, paths, subdomains or ports do not prove
// separate quota pools. Collapse all subdomains onto their registrable name.
// OAuth has an upstream-reported workspace instead of a configurable host.
func candyCapacityOrigin(a *Account) string {
	if a.IsOpenAIOAuth() {
		if workspace := strings.ToLower(strings.TrimSpace(a.GetChatGPTAccountID())); workspace != "" {
			return "workspace:" + workspace
		}
		return ""
	}
	if isOfficialOpenAIModelsBaseURL(a.GetOpenAIBaseURL()) {
		if owner := candyCapacityOwner(a); owner != "" {
			return "openai:" + owner
		}
	}
	u, err := url.Parse(a.GetOpenAIBaseURL())
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return ""
	}
	if domain, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		host = domain
	}
	return "host:" + host
}

func (g *CandyMonitorCapacityGuard) candyCapacityProfile(ctx context.Context, a *Account, group *Group, options candy.Options) (candyCapacityProfile, bool) {
	var p candyCapacityProfile
	if options.UnavailableReason != "" || !candyCapacityDirectGroup(group, a) || !a.IsOpenAI() ||
		(a.RateMultiplier != nil && (*a.RateMultiplier < 0 || math.IsNaN(*a.RateMultiplier) || math.IsInf(*a.RateMultiplier, 0))) ||
		a.IsCodexCLIOnlyEnabled() || a.IsPoolMode() || a.IsCustomErrorCodesEnabled() ||
		a.IsShadow() || a.IsSyntheticUITest() || !a.IsSchedulable() || a.IsOpenAIPassthroughEnabled() ||
		a.ProxyID != nil || a.ProxyFallbackOriginID != nil || a.Proxy != nil ||
		(a.ExpiresAt != nil && !a.ExpiresAt.After(time.Now().Add(2*time.Minute))) ||
		len(a.GetHeaderOverrides()) > 0 || len(a.GetCompactModelMapping()) > 0 ||
		a.Extra[UpstreamBillingGroupSyncEnabledExtraKey] == true || a.Extra[UpstreamBillingRateSyncEnabledExtraKey] == true ||
		a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance) ||
		a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead) ||
		!a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions) ||
		!a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityAlphaSearch) ||
		!candyCapacityQuota(a) {
		return p, false
	}
	compact, known := a.OpenAICompactSupportKnown()
	if !known || (compact && a.Extra["openai_compact_supported"] == false) {
		return p, false
	}
	p.compact = compact
	p.embeddings = a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityEmbeddings)
	p.origin = candyCapacityOrigin(a)
	if p.origin == "" {
		return p, false
	}
	ws := g.cfg.Gateway.OpenAIWS
	if ws.ModeRouterV2Enabled {
		p.ws = a.ResolveOpenAIResponsesWebSocketV2Mode(ws.IngressModeDefault)
		if p.ws != OpenAIWSIngressModeOff && p.ws != OpenAIWSIngressModeHTTPBridge &&
			NewOpenAIWSProtocolResolver(g.cfg).Resolve(a).Transport != OpenAIUpstreamTransportResponsesWebsocketV2 {
			return p, false
		}
	} else {
		p.ws = string(NewOpenAIWSProtocolResolver(g.cfg).Resolve(a).Transport)
	}

	models, ok := candyCapacityModels(a, group)
	if !ok {
		return p, false
	}
	p.models = make(map[string]candyCapacityModel, len(models))
	metadata := a.GetUpstreamModelMetadataSnapshot()
	for _, name := range models {
		cap := OpenAIEndpointCapabilityResponses
		var model candyCapacityModel
		switch name {
		case "text-embedding-3-large", "text-embedding-3-small", "text-embedding-ada-002":
			cap = OpenAIEndpointCapabilityEmbeddings
			model.upstream = name
		default:
			for _, option := range options.Models {
				if option.ID == name {
					model.upstream = option.UpstreamModel
					model.efforts = option.Efforts
					break
				}
			}
		}
		if model.upstream != name || !a.IsSchedulableForModelWithContext(ctx, name) ||
			!supportsOpenAIRequestModel(a, name, false) || !a.SupportsOpenAIEndpointCapability(cap) ||
			g.tests.candyModelRuntimeBlocked(a, name) || a.isRateLimitActiveForKey(name) {
			return p, false
		}
		if compact && cap == OpenAIEndpointCapabilityResponses &&
			(!supportsOpenAIRequestModel(a, name, true) ||
				ResolveOpenAIAccountUpstreamModelForRequest(a, name, true) != name) {
			return p, false
		}
		if metadata != nil {
			model.metadata, ok = metadata.Models[name]
			if !ok {
				return p, false
			}
		}
		p.models[name] = model
	}
	return p, true
}

func (p candyCapacityProfile) covers(needed candyCapacityProfile) bool {
	if (needed.compact && !p.compact) || (needed.embeddings && !p.embeddings) || p.ws != needed.ws {
		return false
	}
	for name, need := range needed.models {
		got, ok := p.models[name]
		if !ok || got.upstream != need.upstream || !reflect.DeepEqual(got.metadata, need.metadata) {
			return false
		}
		for _, effort := range need.efforts {
			if !slices.Contains(got.efforts, effort) {
				return false
			}
		}
	}
	return true
}

// Forwarding applies client restrictions and tool transformations after
// selection. Endpoints and model IDs alone cannot prove equivalence.
func candyCapacitySamePolicy(a, target *Account) bool {
	return !a.IsCodexCLIOnlyEnabled() &&
		a.IsPrivacySet() == target.IsPrivacySet() &&
		a.IsChatGPTAccountFedRAMP() == target.IsChatGPTAccountFedRAMP() &&
		(!a.IsOpenAIOAuth() || a.GetCredential("plan_type") == target.GetCredential("plan_type")) &&
		a.IsOpenAIWSForceHTTPEnabled() == target.IsOpenAIWSForceHTTPEnabled() &&
		a.IsOpenAIWSAllowStoreRecoveryEnabled() == target.IsOpenAIWSAllowStoreRecoveryEnabled() &&
		a.IsOpenAIResponsesFlattenNamespacesEnabled() == target.IsOpenAIResponsesFlattenNamespacesEnabled() &&
		a.IsCodexRequestCompressionEnabled() == target.IsCodexRequestCompressionEnabled() &&
		a.GetWebSearchEmulationMode() == target.GetWebSearchEmulationMode() &&
		a.CodexImageGenerationExplicitToolPolicy() == target.CodexImageGenerationExplicitToolPolicy() &&
		reflect.DeepEqual(a.CodexImageGenerationBridgeOverride(), target.CodexImageGenerationBridgeOverride())
}

// Count only full substitutes, making the joint allocation conservative:
// every surviving slot can serve every lost model/capability and is counted
// once, even when the same substitute covers many unrelated endpoints.
func (g *CandyMonitorCapacityGuard) replacements(ctx context.Context, target *Account, group *Group, need candyCapacityProfile, members map[int64]*Account, s CandyMonitorCapacitySnapshot, minimum int, out *CandyMonitorCapacityResult) string {
	out.RequiredSlots = s.PeakSlots + max(1, (s.PeakSlots+3)/4)
	seen := map[string]bool{need.origin: true}
	owner := candyCapacityOwner(target)
	if !s.Dedicated && owner == "" {
		return "shared_upstream"
	}
	owners := map[string]bool{owner: true}
	// Check the loaded credential snapshots too. A concurrent update can
	// otherwise make the repository see different rows than this pass.
	credentials := map[string]bool{candyCapacityCredential(target): true}
	for _, id := range out.AccountIDs {
		a := members[id]
		if id == target.ID {
			continue
		}
		if a.IsShadow() || a.Platform != PlatformOpenAI || a.Type != target.Type || !candyCapacitySamePolicy(a, target) ||
			!candyCapacityRetained(a, out.UpstreamModel) || len(a.GroupIDs) != 1 ||
			a.BillingRateMultiplier() != target.BillingRateMultiplier() ||
			a.IsOpenAILongContextBillingEnabled() != target.IsOpenAILongContextBillingEnabled() ||
			a.IsOpenAIIgnoreDefaultServiceTierDowngradeEnabled() != target.IsOpenAIIgnoreDefaultServiceTierDowngradeEnabled() {
			return "unsupported_dependency"
		}
		if !a.IsSchedulable() || (a.ExpiresAt != nil && !a.ExpiresAt.After(time.Now().Add(2*time.Minute))) {
			if minimum > 1 {
				// A removal locks and revalidates the entire roster.
				return "capacity_unverified"
			}
			continue
		}
		if a.Concurrency <= candyCapacityReserve {
			continue
		}
		opts := g.tests.CandyOptions(ctx, a)
		p, ok := g.candyCapacityProfile(ctx, a, group, opts)
		if !ok || !p.covers(need) {
			continue
		}
		credential := candyCapacityCredential(a)
		pool := candyCapacityOwner(a)
		if (!s.Dedicated && pool == "") || (pool != "" && owners[pool]) ||
			seen[p.origin] || credential == "" || credentials[credential] {
			return "shared_upstream"
		}
		seen[p.origin] = true
		owners[pool] = true
		credentials[credential] = true
		free, ok := g.availableSlots(ctx, id, a.Concurrency)
		if !ok {
			return "capacity_unverified"
		}
		usable := candyCapacityAvailable(a, free)
		if usable <= 0 {
			continue
		}
		out.Alternatives++
		out.FreeSlots += usable
	}
	if out.Alternatives < minimum {
		return "insufficient_alternatives"
	}
	if out.FreeSlots < out.RequiredSlots {
		return "capacity_unverified"
	}
	return ""
}
