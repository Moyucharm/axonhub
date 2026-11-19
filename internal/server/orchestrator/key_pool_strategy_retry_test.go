// 职责: 验证真实渠道策略在重试、禁用刷新和渠道切换时使用未尝试的鉴权 Key。
// 关联文件:
//
//	internal/server/orchestrator/outbound.go
//	internal/server/orchestrator/retry_channel_refresh.go
//	internal/server/biz/channel_apikey_retry.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package orchestrator

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func strategyRetryTransformer(t *testing.T, ctx context.Context, client *ent.Client, svc *biz.ChannelService, strategy string, keys []string, total int) *PersistentOutboundTransformer {
	t.Helper()
	entity := createRetryGuardChannel(t, ctx, client, "pool-"+strategy, objects.ChannelCredentials{Mode: objects.APIKeyModePool, APIKeys: keys})
	client.Channel.UpdateOneID(entity.ID).SetSettings(&objects.ChannelSettings{
		APIKeyStrategy:              &strategy,
		APIKeyRoundRobinSwitchAfter: lo.ToPtr(2),
		APIKeyPool:                  &objects.APIKeyPoolSettings{RetryCount: &total},
		RetryableStatusCodes:        []int{http.StatusServiceUnavailable},
	}).SaveX(ctx)
	p := newRetryGuardTransformer(svc, retryGuardSnapshot(t, ctx, svc, entity.ID), "")
	p.state.ChannelModelsCandidates = []*ChannelModelsCandidate{p.state.CurrentCandidate}
	p.state.Settings = &RequestSettings{RetryPolicy: biz.RetryPolicy{MaxSingleChannelRetries: 4}}
	return p
}

func TestKeyPoolStrategyRetry_RealAuthorization(t *testing.T) {
	for _, strategy := range []string{"", objects.APIKeyStrategySticky, objects.APIKeyStrategyRandom, objects.APIKeyStrategyRoundRobin,
		objects.APIKeyStrategyRoundRobinSuccess, objects.APIKeyStrategyPriority, objects.APIKeyStrategyFixed} {
		for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("%s/%d", strategy, status), func(t *testing.T) {
				ctx, client := setupTest(t)
				ctx = contexts.WithTrace(ctx, &ent.Trace{TraceID: "retry-trace"})
				svc := newTestChannelServiceForChannels(client)
				p := strategyRetryTransformer(t, ctx, client, svc, strategy, []string{"k1", "k2", "k3"}, 3)
				seen := map[string]bool{}
				for attempt := range 3 {
					key := authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel)
					require.False(t, seen[key], "real outbound authentication must change")
					require.NotEmpty(t, key)
					seen[key] = true
					actual, ok := contexts.GetChannelAPIKey(ctx)
					require.True(t, ok)
					require.Equal(t, key, actual)
					if attempt < 2 {
						require.True(t, p.CanRetry(&httpclient.Error{StatusCode: status}))
						require.NoError(t, p.PrepareForRetry(ctx))
					}
				}
				require.ErrorIs(t, p.PrepareForRetry(ctx), errKeyPoolExhausted)
				require.Equal(t, 2, p.keyPoolRetries)
			})
		}
	}
}

func TestKeyPoolStrategyRetry_RefreshKeepsRemainingBudget(t *testing.T) {
	for _, keyCount := range []int{2, 3} {
		t.Run(fmt.Sprint(keyCount), func(t *testing.T) {
			ctx, client := setupTest(t)
			ctx = contexts.EnsureContainer(ctx)
			svc := newTestChannelServiceForChannels(client)
			keys := []string{"k1", "k2", "k3"}[:keyCount]
			p := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyFixed, keys, keyCount)
			require.Equal(t, "k1", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
			client.Channel.UpdateOneID(p.state.CurrentCandidate.Channel.ID).
				SetDisabledAPIKeys([]objects.DisabledAPIKey{{Key: "k1"}}).SaveX(ctx)
			require.NoError(t, p.PrepareForRetry(ctx))
			require.True(t, contexts.IsChannelAPIKeyExcluded(ctx, "k1"))
			require.Equal(t, keyCount-1, p.SameChannelRetryLimit(4), "refresh must not reduce the pinned budget")
			require.Equal(t, "k2", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
			if keyCount == 3 {
				require.NoError(t, p.PrepareForRetry(ctx))
				require.Equal(t, "k3", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
			}
			require.ErrorIs(t, p.PrepareForRetry(ctx), errKeyPoolExhausted)
		})
	}
}

func TestKeyPoolStrategyRetry_ExhaustionStopsBeforeTransformation(t *testing.T) {
	ctx, client := setupTest(t)
	ctx = contexts.EnsureContainer(ctx)
	svc := newTestChannelServiceForChannels(client)
	p := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyPriority, []string{"k1", "k2"}, 5)
	require.Equal(t, "k1", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
	contexts.ExcludeChannelAPIKey(ctx, "k2")
	require.ErrorIs(t, p.PrepareForRetry(ctx), errKeyPoolExhausted)
	req, err := p.TransformRequest(ctx, &llm.Request{Model: "test-model"})
	require.ErrorIs(t, err, errKeyPoolExhausted)
	require.Nil(t, req, "never produce a request with an empty or already attempted credential")
	require.False(t, p.CanRetry(err))
	require.Zero(t, p.keyPoolRetries)
}

func TestKeyPoolStrategyRetry_NextChannelResetsExclusions(t *testing.T) {
	ctx, client := setupTest(t)
	ctx = contexts.EnsureContainer(ctx)
	svc := newTestChannelServiceForChannels(client)
	p := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyFixed, []string{"k1", "k2"}, 2)
	other := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyPriority, []string{"k1", "k2"}, 2)
	p.state.ChannelModelsCandidates = append(p.state.ChannelModelsCandidates, other.state.CurrentCandidate)
	require.Equal(t, "k1", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
	require.NoError(t, p.PrepareForRetry(ctx))
	require.Equal(t, "k2", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
	require.NoError(t, p.NextChannel(ctx))
	require.Nil(t, p.keyPoolRetryLimit)
	require.Zero(t, p.keyPoolRetries)
	require.False(t, contexts.IsChannelAPIKeyExcluded(ctx, "k1"))
	require.Equal(t, "k1", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
}

func TestKeyPoolStrategyRetry_PipelineFailover(t *testing.T) {
	for _, withBackup := range []bool{false, true} {
		t.Run(fmt.Sprint(withBackup), func(t *testing.T) {
			var mu sync.Mutex
			var attempts []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				backup := strings.HasPrefix(r.URL.Path, "/backup/")
				mu.Lock()
				attempts = append(attempts, fmt.Sprint(backup)+":"+r.Header.Get("Authorization"))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if !backup {
					w.WriteHeader(http.StatusTooManyRequests)
					fmt.Fprint(w, `{"error":{"message":"limited","type":"rate_limit_error"}}`)
					return
				}
				fmt.Fprint(w, `{"id":"ok","object":"chat.completion","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
			}))
			t.Cleanup(server.Close)
			ctx, client := setupTest(t)
			ctx = contexts.EnsureContainer(ctx)
			svc := newTestChannelServiceForChannels(client)
			p := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyFixed, []string{"k1", "k2"}, 5)
			client.Channel.UpdateOneID(p.state.CurrentCandidate.Channel.ID).SetBaseURL(server.URL).SaveX(ctx)
			p.state.CurrentCandidate.Channel = retryGuardSnapshot(t, ctx, svc, p.state.CurrentCandidate.Channel.ID)
			if withBackup {
				other := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyPriority, []string{"k1", "k2"}, 2)
				client.Channel.UpdateOneID(other.state.CurrentCandidate.Channel.ID).SetBaseURL(server.URL + "/backup").SaveX(ctx)
				other.state.CurrentCandidate.Channel = retryGuardSnapshot(t, ctx, svc, other.state.CurrentCandidate.Channel.ID)
				p.state.ChannelModelsCandidates = append(p.state.ChannelModelsCandidates, other.state.CurrentCandidate)
			}
			pipe := pipeline.NewFactory(httpclient.NewHttpClient()).Pipeline(openai.NewInboundTransformer(), p, pipeline.WithRetry(1, 5, 0))
			_, err := pipe.Process(ctx, &httpclient.Request{
				Method:  http.MethodPost,
				Headers: http.Header{"Content-Type": []string{"application/json"}},
				Body:    []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`),
			})
			mu.Lock()
			got := append([]string(nil), attempts...)
			mu.Unlock()
			want := []string{"false:Bearer k1", "false:Bearer k2"}
			if withBackup {
				require.NoError(t, err)
				want = append(want, "true:Bearer k1")
			} else {
				require.Error(t, err)
			}
			require.Equal(t, want, got)
		})
	}
}

func TestKeyPoolStrategyRetry_DuplicateCredentialsAreExhausted(t *testing.T) {
	ctx, client := setupTest(t)
	ctx = contexts.EnsureContainer(ctx)
	svc := newTestChannelServiceForChannels(client)
	p := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyPriority, []string{"k1", "k1"}, 5)
	require.Equal(t, "k1", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
	require.ErrorIs(t, p.PrepareForRetry(ctx), errKeyPoolExhausted)
	require.Zero(t, p.keyPoolRetries)
}

func TestKeyPoolStrategyRetry_KeyTestOverrideRemainsExplicit(t *testing.T) {
	ctx, client := setupTest(t)
	ctx = contexts.EnsureContainer(ctx)
	svc := newTestChannelServiceForChannels(client)
	p := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyPriority, []string{"k1", "k2"}, 2)
	override, err := svc.GetChannelWithKey(ctx, p.state.CurrentCandidate.Channel.ID, "k1")
	require.NoError(t, err)
	p.state.CurrentCandidate.Channel = override
	contexts.ExcludeChannelAPIKey(ctx, "k1")
	contexts.ExcludeChannelAPIKey(ctx, "k2")
	req, err := p.TransformRequest(ctx, &llm.Request{Model: "test-model", Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}}})
	require.NoError(t, err)
	require.Equal(t, "k1", req.Auth.APIKey)
}

func TestKeyPoolStrategyRetry_RespectsConfiguredTotal(t *testing.T) {
	ctx, client := setupTest(t)
	ctx = contexts.EnsureContainer(ctx)
	svc := newTestChannelServiceForChannels(client)
	p := strategyRetryTransformer(t, ctx, client, svc, objects.APIKeyStrategyFixed, []string{"k1", "k2", "k3"}, 2)
	require.False(t, p.CanRetry(&httpclient.Error{StatusCode: http.StatusBadRequest}), "do not broaden retryable errors")
	require.Equal(t, "k1", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
	require.NoError(t, p.PrepareForRetry(ctx))
	require.Equal(t, "k2", authorizationCredential(t, ctx, p.state.CurrentCandidate.Channel))
	require.ErrorIs(t, p.PrepareForRetry(ctx), errKeyPoolExhausted)
	require.False(t, p.CanRetry(&httpclient.Error{StatusCode: http.StatusTooManyRequests}))
}
