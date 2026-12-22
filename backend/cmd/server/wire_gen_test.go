package main

import (
	"bytes"
	"context"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestProvideServiceBuildInfo(t *testing.T) {
	in := handler.BuildInfo{
		Version:   "v-test",
		BuildType: "release",
	}
	out := provideServiceBuildInfo(in)
	require.Equal(t, in.Version, out.Version)
	require.Equal(t, in.BuildType, out.BuildType)
}

type cleanupGuardStore struct {
	service.CandyMonitorGuardStore
	removed atomic.Bool
}

func (*cleanupGuardStore) RegisterGuard(context.Context, service.CandyGuardInstance) error {
	return nil
}

func (s *cleanupGuardStore) RemoveGuard(context.Context, string) error {
	s.removed.Store(true)
	return nil
}

type cleanupSlotCache struct {
	service.ConcurrencyCache
	stopped atomic.Bool
}

func (s *cleanupSlotCache) MaintainSlotLeases(ctx context.Context, started chan<- struct{}) {
	close(started)
	<-ctx.Done()
	s.stopped.Store(true)
}

func TestProvideCleanup_WithMinimalDependencies_NoPanic(t *testing.T) {
	cfg := &config.Config{}

	oauthSvc := service.NewOAuthService(nil, nil)
	openAIOAuthSvc := service.NewOpenAIOAuthService(nil, nil)
	geminiOAuthSvc := service.NewGeminiOAuthService(nil, nil, nil, nil, cfg)
	antigravityOAuthSvc := service.NewAntigravityOAuthService(nil)

	tokenRefreshSvc := service.NewTokenRefreshService(
		nil,
		oauthSvc,
		openAIOAuthSvc,
		geminiOAuthSvc,
		antigravityOAuthSvc,
		nil,
		nil,
		cfg,
		nil,
	)
	accountExpirySvc := service.NewAccountExpiryService(nil, time.Second)
	codexVersionSyncSvc := service.NewOpenAICodexVersionSyncService(nil, nil, nil, time.Second)
	claudeCodeVersionSyncSvc := service.NewClaudeCodeVersionSyncService(nil, nil, nil, time.Second)
	proxyExpirySvc := service.NewProxyExpiryService(nil, time.Second)
	subscriptionExpirySvc := service.NewSubscriptionExpiryService(nil, time.Second)
	pricingSvc := service.NewPricingService(cfg, nil)
	emailQueueSvc := service.NewEmailQueueService(nil, 1)
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	idempotencyCleanupSvc := service.NewIdempotencyCleanupService(nil, cfg)
	schedulerSnapshotSvc := service.NewSchedulerSnapshotService(nil, nil, nil, nil, cfg)
	opsSystemLogSinkSvc := service.NewOpsSystemLogSink(nil)

	// Keep this fixture isolated from deployment settings and all external
	// stores, while exercising the real heartbeat and lease keeper lifecycle.
	for _, key := range []string{"CANDY_MONITOR_GUARDED_GROUP_IDS", "CANDY_MONITOR_FLEET_ATTESTED", "CANDY_MONITOR_EXPECTED_REPLICAS"} {
		t.Setenv(key, "")
	}
	guardStore := &cleanupGuardStore{}
	guard, err := service.NewCandyMonitorGuard(guardStore, schedulerSnapshotSvc, &service.GatewayService{}, &service.OpenAIGatewayService{}, cfg)
	require.NoError(t, err)
	t.Cleanup(guard.Stop)
	cache := &cleanupSlotCache{}
	slots := service.NewConcurrencyService(cache)
	slots.StartSlotCleanupWorker(nil, 0)
	t.Cleanup(slots.Stop)
	cleanup := provideCleanup(
		nil, // entClient
		nil, // redis
		&service.OpsMetricsCollector{},
		&service.OpsAggregationService{},
		&service.OpsAlertEvaluatorService{},
		&service.OpsCleanupService{},
		&service.OpsScheduledReportService{},
		opsSystemLogSinkSvc,
		nil, // opsService
		nil, // opsIngressRejectAggregator
		nil, // apiKeyService
		nil, // authCacheInvalidationWorker
		schedulerSnapshotSvc,
		tokenRefreshSvc,
		accountExpirySvc,
		nil, // cnProviderBalanceCheck
		codexVersionSyncSvc,
		claudeCodeVersionSyncSvc,
		proxyExpirySvc,
		subscriptionExpirySvc,
		&service.UsageCleanupService{},
		nil, // candyMonitor
		guard,
		service.NewCandyMonitorProbes(nil),
		service.NewCandyEvaluationService(nil, nil, nil, nil, nil),
		slots,
		idempotencyCleanupSvc,
		service.NewGeminiCachedContentService(nil, nil, cfg),
		&service.BatchImageCleanupService{},
		nil, // batchImageWorker
		pricingSvc,
		emailQueueSvc,
		billingCacheSvc,
		&service.UsageRecordWorkerPool{},
		nil, // usageBillingLanes
		service.ProvideBalanceNotifyService(nil, nil, nil, nil),
		service.NewDigestSessionStore(),
		&service.SubscriptionService{},
		oauthSvc,
		openAIOAuthSvc,
		geminiOAuthSvc,
		antigravityOAuthSvc,
		nil, // grokOAuth
		nil, // openAIGateway
		nil, // scheduledTestRunner
		nil, // backupSvc
		nil, // paymentOrderExpiry
		nil, // channelMonitorRunner
		nil, // channelMonitorV2Aggregator
		nil, // quotaFlusher
		nil, // upstreamBillingProbe
		nil, // ollamaCloudUsage
		nil, // opencodeGoUsage
		nil, // auditLog
		nil, // openAIAutoReset
		nil, // promptAudit
		nil, // pluginManager
	)

	// Use the generated cleanup function so this assertion also catches
	// stale Wire output. Parallel work is unordered within its phase.
	var recorded bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&recorded)
	require.NotPanics(t, func() {
		defer log.SetOutput(previous)
		cleanup()
	})
	require.True(t, guardStore.removed.Load(), "guard registration still active")
	require.True(t, cache.stopped.Load(), "slot leases still renewing")
	events := recorded.String()
	order := func(name string) int {
		index := strings.Index(events, "[Cleanup] "+name+" succeeded")
		require.NotEqual(t, -1, index, "missing cleanup step %s", name)
		return index
	}
	require.Less(t, order("CandyMonitorService"), order("CandyMonitorGuard"))
	require.Less(t, order("CandyMonitorGuard"), order("CandyMonitorProbes"))
	require.Less(t, order("CandyMonitorProbes"), order("CandyEvaluationService"))
	for _, name := range []string{"SchedulerSnapshotService", "ScheduledTestRunnerService", "OpenAIWSPool"} {
		require.Less(t, order("CandyEvaluationService"), order(name))
		require.Less(t, order(name), order("ConcurrencyService"))
	}
	require.Less(t, order("ConcurrencyService"), order("Redis"))
	require.Less(t, order("Redis"), order("Ent"))
}
