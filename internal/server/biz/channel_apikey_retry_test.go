// 职责: 验证请求内备用 Key 不污染策略状态、计数和并发请求。
// 关联文件:
//
//	internal/server/biz/channel_apikey_retry.go
//	internal/server/biz/channel_apikey_provider.go
//	internal/server/biz/channel_apikey_selection_state.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package biz

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
)

func TestAPIKeyRetry_PreservesSharedSelection(t *testing.T) {
	for _, strategy := range []string{objects.APIKeyStrategySticky, objects.APIKeyStrategyFixed, objects.APIKeyStrategyRoundRobinSuccess} {
		t.Run(strategy, func(t *testing.T) {
			svc := &ChannelService{}
			ch := withStrategy(newKeyChannel(1, []string{"k1", "k2", "k3"}), strategy, 2)
			ch.apiKeyState = svc.apiKeySelectionStateFor(ch)
			svc.publishAPIKeySelectionSnapshot(ch)
			provider, err := getAPIKeyProvider(ch)
			require.NoError(t, err)
			ctx := contexts.WithTrace(context.Background(), &ent.Trace{TraceID: "stable-trace"})
			first := provider.Get(ctx)
			contexts.ExcludeChannelAPIKey(ctx, first)
			backup := provider.Get(ctx)
			require.NotEqual(t, first, backup)
			svc.onAPIKeySuccess(ch.ID, backup)
			fresh := contexts.WithTrace(context.Background(), &ent.Trace{TraceID: "stable-trace"})
			require.Equal(t, first, provider.Get(fresh))
			if strategy == objects.APIKeyStrategyRoundRobinSuccess {
				require.Zero(t, ch.apiKeyState.rrSuccessCount)
				svc.onAPIKeySuccess(ch.ID, first)
				require.Equal(t, 1, ch.apiKeyState.rrSuccessCount)
				require.Equal(t, first, provider.Get(fresh))
				svc.onAPIKeySuccess(ch.ID, first)
				require.NotEqual(t, first, provider.Get(fresh))
			}
		})
	}
}

func TestAPIKeyRetry_RoundRobinCountsOneSelection(t *testing.T) {
	svc := &ChannelService{}
	ch := withStrategy(newKeyChannel(1, []string{"k1", "k2", "k3"}), objects.APIKeyStrategyRoundRobin, 2)
	ch.apiKeyState = svc.apiKeySelectionStateFor(ch)
	provider, err := getAPIKeyProvider(ch)
	require.NoError(t, err)
	ctx := contexts.EnsureContainer(context.Background())
	require.Equal(t, "k1", provider.Get(ctx))
	contexts.ExcludeChannelAPIKey(ctx, "k1")
	require.Equal(t, "k2", provider.Get(ctx))
	require.EqualValues(t, 2, ch.apiKeyState.rrCounter)
	require.Equal(t, "k2", provider.Get(contexts.EnsureContainer(context.Background())))
}

func TestAPIKeyRetry_AlternativesFollowPolicy(t *testing.T) {
	for _, strategy := range []string{objects.APIKeyStrategyFixed, objects.APIKeyStrategyRoundRobinSuccess, objects.APIKeyStrategyRoundRobin, objects.APIKeyStrategyPriority} {
		t.Run(strategy, func(t *testing.T) {
			ch := withStrategy(newKeyChannel(1, []string{"k1", "k2", "k3", "k4"}, "k3"), strategy)
			ctx := contexts.EnsureContainer(context.Background())
			contexts.ExcludeChannelAPIKey(ctx, "k2")
			want := "k4"
			if strategy == objects.APIKeyStrategyPriority {
				want = "k1"
			}
			require.Equal(t, want, ch.retryAPIKey(ctx, "k2"))
			contexts.ExcludeChannelAPIKey(ctx, "k4")
			require.Equal(t, "k1", ch.retryAPIKey(ctx, "k2"))
		})
	}
	t.Run("sticky selects remaining rendezvous winner", func(t *testing.T) {
		ch := withStrategy(newKeyChannel(1, []string{"k1", "k2", "k3"}), objects.APIKeyStrategySticky)
		ctx := contexts.WithTrace(context.Background(), &ent.Trace{TraceID: "trace"})
		contexts.ExcludeChannelAPIKey(ctx, "k1")
		require.Equal(t, rendezvousSelect([]string{"k2", "k3"}, "trace"), ch.retryAPIKey(ctx, "k1"))
	})
}

func TestAPIKeyRetry_UsesPinnedSnapshot(t *testing.T) {
	svc := &ChannelService{}
	old := withStrategy(newKeyChannel(1, []string{"old-1", "old-2"}), objects.APIKeyStrategyFixed)
	old.apiKeyState = svc.apiKeySelectionStateFor(old)
	svc.publishAPIKeySelectionSnapshot(old)
	provider, err := getAPIKeyProvider(old)
	require.NoError(t, err)
	ctx := contexts.EnsureContainer(context.Background())
	require.Equal(t, "old-1", provider.Get(ctx))
	fresh := withStrategy(newKeyChannel(1, []string{"new-1", "new-2"}), objects.APIKeyStrategyFixed)
	fresh.apiKeyState = svc.apiKeySelectionStateFor(fresh)
	svc.publishAPIKeySelectionSnapshot(fresh)
	contexts.ExcludeChannelAPIKey(ctx, "old-1")
	require.Equal(t, "old-2", provider.Get(ctx))
}

func TestAPIKeyRetry_ExhaustionAndOverride(t *testing.T) {
	ch := withStrategy(newKeyChannel(1, []string{"k1", "k2"}), objects.APIKeyStrategyPriority)
	provider, err := getAPIKeyProvider(ch)
	require.NoError(t, err)
	ctx := contexts.EnsureContainer(context.Background())
	contexts.ExcludeChannelAPIKey(ctx, "k1")
	contexts.ExcludeChannelAPIKey(ctx, "k2")
	require.False(t, ch.HasUntriedAPIKey(ctx))
	require.Empty(t, provider.Get(ctx), "defensive exhaustion must not reuse an attempted key")
	actual, _ := contexts.GetChannelAPIKey(ctx)
	require.Empty(t, actual)
	ch.apiKeyOverride = "k1"
	require.True(t, ch.HasUntriedAPIKey(ctx), "explicit key tests bypass the exhaustion guard")
	provider, err = getAPIKeyProvider(ch)
	require.NoError(t, err)
	require.Equal(t, "k1", provider.Get(ctx), "explicit key tests bypass pool selection")
}

func TestAPIKeyRetry_ConcurrentRequestsAreIsolated(t *testing.T) {
	svc := &ChannelService{}
	ch := withStrategy(newKeyChannel(1, []string{"k1", "k2", "k3"}), objects.APIKeyStrategyFixed)
	ch.apiKeyState = svc.apiKeySelectionStateFor(ch)
	svc.publishAPIKeySelectionSnapshot(ch)
	provider, err := getAPIKeyProvider(ch)
	require.NoError(t, err)
	var wg sync.WaitGroup
	results := make(chan string, 32)
	for range 32 {
		wg.Go(func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					results <- "panic"
				}
			}()
			ctx := contexts.EnsureContainer(context.Background())
			first := provider.Get(ctx)
			contexts.ExcludeChannelAPIKey(ctx, first)
			backup := provider.Get(ctx)
			if first != "k1" || backup != "k2" {
				results <- first + "/" + backup
			}
		})
	}
	wg.Wait()
	close(results)
	for result := range results {
		t.Errorf("unexpected selection: %s", result)
	}
}
