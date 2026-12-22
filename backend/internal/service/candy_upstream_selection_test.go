//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandySelectedModelMatchesDiscovery(t *testing.T) {
	const key = candy.ContinuousDefaultModel
	const alias = "gpt-5.4"
	for _, mode := range []string{"builtin", "oauth", "single", "canonical", "aliases", "wildcard", "passthrough", "filter", "invalid", "metadata", "cooldown"} {
		t.Run(mode, func(t *testing.T) {
			s, a := candyProbeService(), candyProbeAccount()
			switch mode {
			case "oauth":
				a.Type = AccountTypeOAuth
				a.Credentials = map[string]any{"access_token": "unit-oauth", "chatgpt_account_id": "test-tenant"}
			case "single":
				a.Credentials["model_mapping"] = map[string]any{key: key}
			case "canonical":
				a.Credentials["model_mapping"] = map[string]any{key: key, alias: key}
			case "aliases":
				a.Credentials["model_mapping"] = map[string]any{"gpt-5.5": key, alias: key}
			case "wildcard":
				a.Credentials["model_mapping"] = map[string]any{"gpt-*": alias, "gpt-6*": key, key: key}
			case "passthrough", "filter":
				a.Credentials["model_mapping"] = map[string]any{alias: key}
				a.Extra["openai_passthrough"] = true
				a.Extra["openai_passthrough_model_filter"] = mode == "filter"
			case "invalid":
				a.Credentials["model_mapping"] = map[string]any{key: 31}
			case "metadata":
				a.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{
					Models: map[string]UpstreamModelMetadata{key: {SupportedReasoningLevels: []string{"high"}}},
				})
			case "cooldown":
				a.Extra[modelRateLimitsKey] = map[string]any{key: map[string]any{
					"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339),
				}}
			}
			ctx := t.Context()
			full := s.CandyOptions(ctx, a)
			for _, id := range append(openai.DefaultModelIDs(), "unknown", key+" ", "") {
				got := candyOptionsForModel(ctx, s, a, id)
				for _, effort := range []string{"low", "medium", "high", "xhigh", "max", "ultra", ""} {
					require.Equal(t, full.Check(id, effort), got.Check(id, effort), "%s/%s", id, effort)
				}
				for _, model := range full.Models {
					if model.ID == id {
						require.Contains(t, got.Models, model)
					}
				}
			}
			if mode == "builtin" {
				require.Greater(t, len(full.Models), 1)
				require.Len(t, candyOptionsForModel(ctx, s, a, key).Models, 1)
			}
			require.Equal(t, full, s.CandyOptions(ctx, a))
			require.False(t, a.modelMappingCacheReady)
		})
	}
}

func BenchmarkCandyModelSelection(b *testing.B) {
	for _, mapping := range []string{"builtin", "single", "alias"} {
		a, s := candyProbeAccount(), candyProbeService()
		const model = candy.ContinuousDefaultModel
		switch mapping {
		case "single":
			a.Credentials["model_mapping"] = map[string]any{model: model}
		case "alias":
			a.Credentials["model_mapping"] = map[string]any{model: "gpt-6.2-sol"}
		}
		for _, path := range []string{"full", "selected"} {
			b.Run(mapping+"/"+path, func(b *testing.B) {
				ctx := b.Context()
				b.ReportAllocs()
				for b.Loop() {
					var options candy.Options
					if path == "full" {
						options = s.CandyOptions(ctx, a)
					} else {
						options = candyOptionsForModel(ctx, s, a, model)
					}
					if reason := options.Check(model, "medium"); reason != "" {
						b.Fatal(reason)
					}
				}
			})
		}
	}
}
