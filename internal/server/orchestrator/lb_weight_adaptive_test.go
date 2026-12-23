// 职责: 验证权重优先自适应模式的排序、渠道-模型粒度退避冷却、单飞试探、流式预读、空响应与 Realtime 行为。
// 关联文件:
//   internal/server/orchestrator/weight_adaptive_cooldown.go
//   internal/server/orchestrator/lb_strategy_weight_adaptive.go
//   internal/server/orchestrator/orchestrator.go
//   internal/server/orchestrator/realtime.go
//   internal/server/orchestrator/responses_health.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

type stubErrResponseStream struct {
	events []*llm.Response
	index  int
	err    error
}

func (s *stubErrResponseStream) Next() bool {
	if s.index >= len(s.events) {
		return false
	}
	s.index++
	return true
}

func (s *stubErrResponseStream) Current() *llm.Response {
	if s.index == 0 || s.index > len(s.events) {
		return nil
	}
	return s.events[s.index-1]
}

func (s *stubErrResponseStream) Err() error { return s.err }

func (s *stubErrResponseStream) Close() error { return nil }

func newWeightAdaptiveTestTracker(now *time.Time) *WeightAdaptiveCooldownTracker {
	tracker := NewWeightAdaptiveCooldownTracker()
	tracker.now = func() time.Time { return *now }
	return tracker
}

func buildWeightAdaptiveTestLB(tracker *WeightAdaptiveCooldownTracker, rlTracker *ChannelRequestTracker) *LoadBalancer {
	if rlTracker == nil {
		rlTracker = NewChannelRequestTracker()
	}
	return NewLoadBalancer(nil, nil,
		NewWeightStrategy(),
		NewWeightAdaptiveCooldownStrategy(tracker),
		NewRateLimitAwareStrategy(rlTracker, nil),
	)
}

func defaultWeightAdaptiveRequestSettings(maxChannelRetries int, emptyDetection bool) *RequestSettings {
	return &RequestSettings{
		RetryPolicy: biz.RetryPolicy{
			Enabled:                maxChannelRetries >= 0,
			MaxChannelRetries:      max(maxChannelRetries, 0),
			EmptyResponseDetection: emptyDetection,
			LoadBalancerStrategy:   biz.LoadBalancerStrategyWeightAdaptive,
		},
	}
}

func TestWeightAdaptive_HealthyDeterministicOrderByWeight(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	candidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "ch-low", OrderingWeight: 10}}},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-high", OrderingWeight: 100}}},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-mid", OrderingWeight: 50}}},
	}

	for range 100 {
		sorted := lb.Sort(ctx, candidates, "claude-opus-4-6", true, sortAllCandidates)
		require.Equal(t, []int{1, 2, 3}, []int{
			sorted[0].Channel.ID,
			sorted[1].Channel.ID,
			sorted[2].Channel.ID,
		})
	}
}

func TestWeightAdaptive_ChannelModelGranularityAndWeightCascade(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	candidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-100", OrderingWeight: 100}}},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-50", OrderingWeight: 50}}},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "ch-20", OrderingWeight: 20}}},
	}

	// Channel 1 fails on model-a -> cools down model-a only.
	tracker.RecordFailure(ctx, 1, "model-a", false, 0)

	// model-a shifts deterministically to next highest weight: ch2(50) -> ch3(20) -> ch1(cooling).
	sortedA := lb.Sort(ctx, candidates, "model-a", true, sortAllCandidates)
	require.Equal(t, []int{2, 3, 1}, []int{
		sortedA[0].Channel.ID,
		sortedA[1].Channel.ID,
		sortedA[2].Channel.ID,
	})

	// model-b on Channel 1 is unaffected and remains #1.
	sortedB := lb.Sort(ctx, candidates, "model-b", true, sortAllCandidates)
	require.Equal(t, []int{1, 2, 3}, []int{
		sortedB[0].Channel.ID,
		sortedB[1].Channel.ID,
		sortedB[2].Channel.ID,
	})

	// Channel 2 also fails on model-a -> cascades deterministically to ch3(20).
	tracker.RecordFailure(ctx, 2, "model-a", false, 0)
	sortedA2 := lb.Sort(ctx, candidates, "model-a", true, sortAllCandidates)
	require.Equal(t, 3, sortedA2[0].Channel.ID)
}

func TestWeightAdaptive_BackoffLadderRetryAfterConcurrentAndTTL(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)

	// 1st cooldown: 1m.
	tracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
	st := tracker.Snapshot(1, "gpt-5")
	require.True(t, st.Cooling)
	require.False(t, st.ProbeEligible)
	require.Equal(t, 1, st.FailureCount)
	require.Equal(t, 1*time.Minute, st.Remaining)

	// Concurrent failure while still inside active cooldown must NOT escalate ladder.
	now = now.Add(10 * time.Second)
	tracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
	st = tracker.Snapshot(1, "gpt-5")
	require.Equal(t, 1, st.FailureCount)
	require.Equal(t, 50*time.Second, st.Remaining)

	// Longer explicit Retry-After extends cooldownUntil without escalating count.
	tracker.RecordFailure(ctx, 1, "gpt-5", false, 90*time.Second)
	st = tracker.Snapshot(1, "gpt-5")
	require.Equal(t, 1, st.FailureCount)
	require.Equal(t, 90*time.Second, st.Remaining)

	// Expire and fail probe repeatedly: 2m -> 4m -> 8m -> 15m -> 15m (capped).
	expected := []time.Duration{
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		15 * time.Minute,
		15 * time.Minute,
	}
	for i, want := range expected {
		now = st.CooldownUntil.Add(time.Second)
		acquired, skip := tracker.TryBeginProbe(1, "gpt-5")
		require.True(t, acquired)
		require.False(t, skip)

		tracker.RecordFailure(ctx, 1, "gpt-5", true, 0)
		st = tracker.Snapshot(1, "gpt-5")
		require.Equal(t, i+2, st.FailureCount)
		require.Equal(t, want, st.Remaining)
	}

	// Idle beyond 30m TTL lazily resets to healthy.
	now = now.Add(31 * time.Minute)
	st = tracker.Snapshot(1, "gpt-5")
	require.False(t, st.Cooling)
	require.Zero(t, st.FailureCount)
}

func TestWeightAdaptive_SingleFlightProbeRecoveryAndBudgetGuard(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	ch1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-100", OrderingWeight: 100}}}
	ch2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-50", OrderingWeight: 50}}}
	ch3 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "ch-20", OrderingWeight: 20}}}
	candidates := []*ChannelModelsCandidate{ch1, ch2}

	tracker.RecordFailure(ctx, 1, "gpt-5", false, 0)

	// Still cooling at 30s -> ch2 wins.
	now = now.Add(30 * time.Second)
	sorted := lb.Sort(ctx, candidates, "gpt-5", false, sortAllCandidates)
	require.Equal(t, 2, sorted[0].Channel.ID)

	// At 61s -> ch1 becomes probe-eligible and rises back to #1.
	now = now.Add(31 * time.Second)
	sorted = lb.Sort(ctx, candidates, "gpt-5", false, sortAllCandidates)
	require.Equal(t, 1, sorted[0].Channel.ID)

	// Request 1 starts probing ch1.
	outbound1 := &PersistentOutboundTransformer{
		state: &PersistenceState{
			OriginalModel:           "gpt-5",
			Settings:                defaultWeightAdaptiveRequestSettings(2, false),
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
			CurrentCandidateIndex:   0,
			CurrentCandidate:        ch1,
		},
	}
	mw1 := withWeightAdaptiveCooldown(outbound1, tracker).(*weightAdaptiveCooldownMiddleware)
	_, err := mw1.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)
	require.True(t, mw1.pending.wasProbe)

	// While Request 1 is probing, Sort places ch2 ahead of ch1 for concurrent new sessions.
	sortedDuringProbe := lb.Sort(ctx, candidates, "gpt-5", false, sortAllCandidates)
	require.Equal(t, 2, sortedDuringProbe[0].Channel.ID)

	// Request 2 with remaining channel switch budget skips ch1 locally without recording failure.
	outbound2 := &PersistentOutboundTransformer{
		state: &PersistenceState{
			OriginalModel:           "gpt-5",
			Settings:                defaultWeightAdaptiveRequestSettings(2, false),
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
			CurrentCandidateIndex:   0,
			CurrentCandidate:        ch1,
		},
	}
	mw2 := withWeightAdaptiveCooldown(outbound2, tracker).(*weightAdaptiveCooldownMiddleware)
	_, err = mw2.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.ErrorIs(t, err, errSkipCandidateByWeightAdaptiveProbe)
	require.False(t, outbound2.CanRetry(err))
	mw2.OnOutboundRawError(ctx, err)
	mw2.OnProcessEnd()
	require.Equal(t, 1, tracker.Snapshot(1, "gpt-5").FailureCount)

	// Request 3 at MaxChannelRetries boundary (e.g. quotaFallback appended extra candidates)
	// must NOT return internal skip error because pipeline has no switch budget left.
	outboundBudgetExhausted := &PersistentOutboundTransformer{
		state: &PersistenceState{
			OriginalModel:           "gpt-5",
			Settings:                defaultWeightAdaptiveRequestSettings(1, false),
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{ch2, ch1, ch3},
			CurrentCandidateIndex:   1, // equals MaxChannelRetries=1; ch3 is unreachable
			CurrentCandidate:        ch1,
		},
	}
	mwBudget := withWeightAdaptiveCooldown(outboundBudgetExhausted, tracker).(*weightAdaptiveCooldownMiddleware)
	_, err = mwBudget.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)
	require.False(t, mwBudget.pending.wasProbe)

	// Request 4 with retries disabled must also never return internal skip error even if len(candidates) > 1.
	outboundRetriesDisabled := &PersistentOutboundTransformer{
		state: &PersistenceState{
			OriginalModel: "gpt-5",
			Settings: &RequestSettings{
				RetryPolicy: biz.RetryPolicy{
					Enabled:              false,
					MaxChannelRetries:    3,
					LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
				},
			},
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
			CurrentCandidateIndex:   0,
			CurrentCandidate:        ch1,
		},
	}
	mwDisabled := withWeightAdaptiveCooldown(outboundRetriesDisabled, tracker).(*weightAdaptiveCooldownMiddleware)
	_, err = mwDisabled.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)

	// Request 1 succeeds -> ch1 recovers immediately to healthy.
	_, err = mw1.OnOutboundLlmResponse(ctx, &llm.Response{})
	require.NoError(t, err)
	mw1.OnProcessEnd()
	require.False(t, tracker.Snapshot(1, "gpt-5").Cooling)
	require.Equal(t, 1, lb.Sort(ctx, candidates, "gpt-5", false, sortAllCandidates)[0].Channel.ID)
}

func TestWeightAdaptive_MiddlewareCommitsCooldownOnlyAfterLeavingChannel(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)

	ch1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-100", OrderingWeight: 100}}}
	ch2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-50", OrderingWeight: 50}}}

	t.Run("same-channel retry succeeds without cooling down channel", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, tracker).(*weightAdaptiveCooldownMiddleware)

		// Attempt 1 fails with 503.
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		mw.OnOutboundRawError(ctx, &httpclient.Error{StatusCode: http.StatusServiceUnavailable})
		require.False(t, tracker.Snapshot(1, "gpt-5").Cooling, "must not cool down before same-channel retries finish")

		// Same-channel retry succeeds.
		_, err = mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		_, err = mw.OnOutboundLlmResponse(ctx, &llm.Response{})
		require.NoError(t, err)
		mw.OnProcessEnd()

		require.False(t, tracker.Snapshot(1, "gpt-5").Cooling)
	})

	t.Run("leaving failed channel commits cooldown and honors 429 Retry-After", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, tracker).(*weightAdaptiveCooldownMiddleware)

		// Attempt on ch1 fails with 429 + Retry-After: 180s.
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		mw.OnOutboundRawError(ctx, &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Headers:    http.Header{"Retry-After": []string{"180"}},
		})
		require.False(t, tracker.Snapshot(1, "gpt-5").Cooling)

		// Switch to ch2 -> commits ch1 cooldown immediately.
		outbound.state.CurrentCandidateIndex = 1
		outbound.state.CurrentCandidate = ch2
		_, err = mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)

		st := tracker.Snapshot(1, "gpt-5")
		require.True(t, st.Cooling)
		require.Equal(t, 180*time.Second, st.Remaining)

		// ch2 succeeds.
		_, err = mw.OnOutboundLlmResponse(ctx, &llm.Response{})
		require.NoError(t, err)
		mw.OnProcessEnd()
		require.False(t, tracker.Snapshot(2, "gpt-5").Cooling)
	})

	t.Run("empty response detection defers RecordSuccess and preserves probe backoff", func(t *testing.T) {
		localNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		localTracker := newWeightAdaptiveTestTracker(&localNow)
		localTracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
		localNow = localNow.Add(2 * time.Minute)

		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, true),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, localTracker).(*weightAdaptiveCooldownMiddleware)

		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		require.True(t, mw.pending.wasProbe)

		// Empty HTTP 200 response with usage-only body must NOT reset backoff before empty detection runs.
		_, err = mw.OnOutboundLlmResponse(ctx, &llm.Response{Usage: &llm.Usage{CompletionTokens: 5}})
		require.NoError(t, err)
		require.True(t, localTracker.Snapshot(1, "gpt-5").Probing)

		mw.OnOutboundRawError(ctx, pipeline.ErrEmptyResponse)
		outbound.state.CurrentCandidateIndex = 1
		outbound.state.CurrentCandidate = ch2
		_, err = mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)

		st := localTracker.Snapshot(1, "gpt-5")
		require.True(t, st.Cooling)
		require.False(t, st.Probing)
		require.Equal(t, 2, st.FailureCount, "probe empty response must escalate backoff instead of resetting to 1")
		require.Equal(t, 2*time.Minute, st.Remaining)
	})

	t.Run("context canceled does not trigger cooldown", func(t *testing.T) {
		localNow := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
		localTracker := newWeightAdaptiveTestTracker(&localNow)
		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, localTracker).(*weightAdaptiveCooldownMiddleware)

		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		mw.OnOutboundRawError(ctx, context.Canceled)
		mw.OnProcessEnd()

		require.False(t, localTracker.Snapshot(1, "gpt-5").Cooling)
	})
}

func TestWeightAdaptive_AllCoolingSoftFallbackAndExhaustedLast(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	rlTracker := NewChannelRequestTracker()
	lb := buildWeightAdaptiveTestLB(tracker, rlTracker)

	ch1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-100", OrderingWeight: 100}}}
	ch2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-50", OrderingWeight: 50}}}
	ch3 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "ch-90-rl", OrderingWeight: 90}}}
	candidates := []*ChannelModelsCandidate{ch1, ch2, ch3}

	// ch3 is hard rate-limit cooled (-10000).
	rlTracker.SetCooldown(3, time.Now().Add(time.Minute))

	// ch1 enters 4m cooldown (3rd failure); ch2 enters 1m cooldown (1st failure).
	tracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
	now = now.Add(2 * time.Minute)
	tracker.RecordFailure(ctx, 1, "gpt-5", true, 0)
	now = now.Add(3 * time.Minute)
	tracker.RecordFailure(ctx, 1, "gpt-5", true, 0) // 4m remaining
	tracker.RecordFailure(ctx, 2, "gpt-5", false, 0) // 1m remaining

	// No healthy candidates remain: ch2 (shorter cooldown 1m) beats ch1 (4m),
	// and both still beat hard-exhausted ch3.
	sorted := lb.Sort(ctx, candidates, "gpt-5", false, sortAllCandidates)
	require.Equal(t, []int{2, 1, 3}, []int{
		sorted[0].Channel.ID,
		sorted[1].Channel.ID,
		sorted[2].Channel.ID,
	})
}

func TestWeightAdaptive_StickyPreservedAndFallbackStrictlyByWeight(t *testing.T) {
	ctx := contexts.WithTrace(context.Background(), &ent.Trace{ID: 99})
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	ch1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-100", OrderingWeight: 100}}}
	ch2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-50", OrderingWeight: 50}}}
	ch3 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "ch-20", OrderingWeight: 20}}}

	// ch1 was put into cooldown by another session.
	tracker.RecordFailure(ctx, 1, "gpt-5", false, 0)

	policy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    2,
		LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
		TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
	}
	selector := WithTraceStickyLoadBalancedSelector(
		&staticChannelSelector{candidates: []*ChannelModelsCandidate{ch3, ch1, ch2}},
		lb,
		policy,
		&fakePreviousChannelProvider{traceChannelIDs: map[int]int{99: 1}},
	)

	// Existing sticky session still pins ch1 first, with deterministic weight-ordered fallbacks ch2 -> ch3.
	result, err := selector.Select(ctx, &llm.Request{Model: "gpt-5"})
	require.NoError(t, err)
	require.Equal(t, []int{1, 2, 3}, []int{
		result[0].Channel.ID,
		result[1].Channel.ID,
		result[2].Channel.ID,
	})
	require.True(t, result[0].TraceSticky)

	// Even if a probe is concurrently running on ch1, sticky candidate is not skipped by probe lock.
	now = now.Add(2 * time.Minute)
	acquired, _ := tracker.TryBeginProbe(1, "gpt-5")
	require.True(t, acquired)

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			OriginalModel:           "gpt-5",
			Settings:                defaultWeightAdaptiveRequestSettings(2, false),
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: result,
			CurrentCandidateIndex:   0,
			CurrentCandidate:        result[0],
		},
	}
	mw := withWeightAdaptiveCooldown(outbound, tracker).(*weightAdaptiveCooldownMiddleware)
	_, err = mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)
	require.False(t, mw.pending.wasProbe)
}

func TestWeightAdaptive_StreamProbeHandoffNonChatAndResponsesRecovery(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	ch1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-100", OrderingWeight: 100}}}
	ch2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-50", OrderingWeight: 50}}}

	t.Run("stream probe holds lease across OnProcessEnd and recovers on first token", func(t *testing.T) {
		tracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
		now = now.Add(2 * time.Minute)

		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, tracker).(*weightAdaptiveCooldownMiddleware)
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		require.True(t, mw.pending.wasProbe)

		wrapped, err := mw.OnOutboundLlmStream(ctx, &stubErrResponseStream{
			events: []*llm.Response{{
				Choices: []llm.Choice{{
					Delta: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
				}},
			}},
		})
		require.NoError(t, err)

		// pipeline.Process returns stream and fires OnProcessEnd before client consumes chunks.
		mw.OnProcessEnd()
		require.True(t, tracker.Snapshot(1, "gpt-5").Probing, "probe lease must remain held until stream yields output or closes")

		require.True(t, wrapped.Next())
		require.NotNil(t, wrapped.Current())
		require.False(t, tracker.Snapshot(1, "gpt-5").Cooling)
		require.NoError(t, wrapped.Close())
	})

	t.Run("stream error before output escalates probe cooldown and releases lease", func(t *testing.T) {
		tracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
		now = now.Add(2 * time.Minute)

		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, tracker).(*weightAdaptiveCooldownMiddleware)
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)

		wrapped, err := mw.OnOutboundLlmStream(ctx, &stubErrResponseStream{
			err: errors.New("upstream stream broke"),
		})
		require.NoError(t, err)
		mw.OnProcessEnd()

		require.False(t, wrapped.Next())
		require.NoError(t, wrapped.Close())

		st := tracker.Snapshot(1, "gpt-5")
		require.True(t, st.Cooling)
		require.False(t, st.Probing)
		require.Equal(t, 2, st.FailureCount)
		require.Equal(t, 2*time.Minute, st.Remaining)
	})

	t.Run("handed-off stream ResponsesRecoveryError releases lease without penalty", func(t *testing.T) {
		localNow := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
		localTracker := newWeightAdaptiveTestTracker(&localNow)
		localTracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
		localNow = localNow.Add(2 * time.Minute)

		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, localTracker).(*weightAdaptiveCooldownMiddleware)
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)

		wrapped, err := mw.OnOutboundLlmStream(ctx, &stubErrResponseStream{
			err: shared.ResponsesRecoveryError(),
		})
		require.NoError(t, err)
		mw.OnProcessEnd()

		require.False(t, wrapped.Next())
		require.NoError(t, wrapped.Close())

		st := localTracker.Snapshot(1, "gpt-5")
		require.False(t, st.Probing)
		require.Equal(t, 1, st.FailureCount)
		require.True(t, st.ProbeEligible)
	})

	t.Run("non-chat TTS stream recovers cooldown on speech delta and clean EOF", func(t *testing.T) {
		localNow := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
		localTracker := newWeightAdaptiveTestTracker(&localNow)
		localTracker.RecordFailure(ctx, 1, "tts-1", false, 0)
		localNow = localNow.Add(2 * time.Minute)

		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "tts-1",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, localTracker).(*weightAdaptiveCooldownMiddleware)
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)

		wrapped, err := mw.OnOutboundLlmStream(ctx, &stubErrResponseStream{
			events: []*llm.Response{{
				SpeechStreamEvent: &llm.SpeechStreamEvent{AudioBase64: "AAAA"},
			}},
		})
		require.NoError(t, err)
		mw.OnProcessEnd()

		require.True(t, wrapped.Next())
		require.NotNil(t, wrapped.Current())
		require.False(t, localTracker.Snapshot(1, "tts-1").Cooling)
		require.NoError(t, wrapped.Close())
	})

	t.Run("autoAggregateStream recovers via OnInboundRawResponse and handles failure before Close", func(t *testing.T) {
		localNow := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
		localTracker := newWeightAdaptiveTestTracker(&localNow)
		localTracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
		localNow = localNow.Add(2 * time.Minute)

		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, localTracker).(*weightAdaptiveCooldownMiddleware)
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)

		wrapped, err := mw.OnOutboundLlmStream(ctx, &stubErrResponseStream{
			events: []*llm.Response{{
				Choices: []llm.Choice{{Delta: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("ok")}}}},
			}},
		})
		require.NoError(t, err)
		require.True(t, wrapped.Next())
		require.NotNil(t, wrapped.Current())
		// autoAggregateStream calls OnInboundRawResponse before defer Close().
		_, err = mw.OnInboundRawResponse(ctx, &httpclient.Response{StatusCode: http.StatusOK})
		require.NoError(t, err)
		require.NoError(t, wrapped.Close())
		mw.OnProcessEnd()
		require.False(t, localTracker.Snapshot(1, "gpt-5").Cooling)

		// Now simulate autoAggregateStream failure (OnOutboundRawError before defer Close()).
		localTracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
		localNow = localNow.Add(2 * time.Minute)
		mw2 := withWeightAdaptiveCooldown(outbound, localTracker).(*weightAdaptiveCooldownMiddleware)
		_, err = mw2.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		wrapped2, err := mw2.OnOutboundLlmStream(ctx, &stubErrResponseStream{})
		require.NoError(t, err)
		mw2.OnOutboundRawError(ctx, pipeline.ErrEmptyStreamChunks)
		require.NoError(t, wrapped2.Close())
		mw2.OnProcessEnd()

		st := localTracker.Snapshot(1, "gpt-5")
		require.True(t, st.Cooling)
		require.False(t, st.Probing)
		require.Equal(t, 2, st.FailureCount)
		require.Equal(t, 2*time.Minute, st.Remaining)
	})

	t.Run("responses recovery error on OnOutboundRawError releases probe lease without penalty", func(t *testing.T) {
		localNow := time.Date(2026, 12, 20, 14, 30, 0, 0, time.UTC)
		localTracker := newWeightAdaptiveTestTracker(&localNow)
		localTracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
		localNow = localNow.Add(2 * time.Minute)

		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           "gpt-5",
				Settings:                defaultWeightAdaptiveRequestSettings(2, false),
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        ch1,
			},
		}
		mw := withoutResponsesRecoveryPenalty(withWeightAdaptiveCooldown(outbound, localTracker))
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		require.True(t, localTracker.Snapshot(1, "gpt-5").Probing)

		mw.OnOutboundRawError(ctx, shared.ResponsesRecoveryError())
		mw.OnProcessEnd()

		st := localTracker.Snapshot(1, "gpt-5")
		require.False(t, st.Probing)
		require.Equal(t, 1, st.FailureCount)
		require.True(t, st.ProbeEligible)
	})
}

// weightAdaptivePipelineTestHarness exercises full pipeline.Process (including
// preReadLlmStream, same-channel retry, first-event timeout, and NextChannel).
type weightAdaptiveStubInbound struct{}

func (weightAdaptiveStubInbound) APIFormat() llm.APIFormat { return llm.APIFormatOpenAIChatCompletion }

func (weightAdaptiveStubInbound) TransformError(_ context.Context, err error) *httpclient.Error {
	return &httpclient.Error{StatusCode: http.StatusBadGateway, Body: []byte(err.Error())}
}

func (weightAdaptiveStubInbound) TransformRequest(_ context.Context, _ *httpclient.Request) (*llm.Request, error) {
	return &llm.Request{Model: "gpt-5", Stream: lo.ToPtr(true)}, nil
}

func (weightAdaptiveStubInbound) TransformResponse(_ context.Context, _ *llm.Response) (*httpclient.Response, error) {
	return &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
}

func (weightAdaptiveStubInbound) TransformStream(_ context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	return streams.Map(stream, func(resp *llm.Response) *httpclient.StreamEvent {
		return &httpclient.StreamEvent{Data: []byte(`{"ok":true}`)}
	}), nil
}

func (weightAdaptiveStubInbound) AggregateStreamChunks(_ context.Context, _ []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return []byte(`{"ok":true}`), llm.ResponseMeta{}, nil
}

type weightAdaptiveStubOutbound struct {
	streamFn func(attempt int, chID int) streams.Stream[*llm.Response]
	attempts atomic.Int32
}

func (o *weightAdaptiveStubOutbound) APIFormat() llm.APIFormat {
	return llm.APIFormatOpenAIChatCompletion
}

func (o *weightAdaptiveStubOutbound) TransformError(_ context.Context, err *httpclient.Error) *llm.ResponseError {
	return &llm.ResponseError{StatusCode: err.StatusCode}
}

func (o *weightAdaptiveStubOutbound) TransformRequest(_ context.Context, _ *llm.Request) (*httpclient.Request, error) {
	return &httpclient.Request{Method: http.MethodPost, URL: "https://mock.local/v1/chat/completions"}, nil
}

func (o *weightAdaptiveStubOutbound) TransformResponse(_ context.Context, _ *httpclient.Response) (*llm.Response, error) {
	return &llm.Response{Choices: []llm.Choice{{Message: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("ok")}}}}}, nil
}

func (o *weightAdaptiveStubOutbound) TransformStream(_ context.Context, req *httpclient.Request, raw streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	_ = raw.Close()
	attempt := int(o.attempts.Add(1))
	chID := 1
	if req.Headers != nil && req.Headers.Get("X-Test-Channel") == "2" {
		chID = 2
	}
	return o.streamFn(attempt, chID), nil
}

func (o *weightAdaptiveStubOutbound) AggregateStreamChunks(_ context.Context, _ *httpclient.Request, _ []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return []byte(`{"ok":true}`), llm.ResponseMeta{}, nil
}

type weightAdaptiveStubExecutor struct {
	doStreamFn func(ctx context.Context, req *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error)
}

func (e *weightAdaptiveStubExecutor) Do(_ context.Context, _ *httpclient.Request) (*httpclient.Response, error) {
	return &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
}

func (e *weightAdaptiveStubExecutor) DoStream(ctx context.Context, req *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error) {
	if e.doStreamFn != nil {
		return e.doStreamFn(ctx, req)
	}
	return streams.SliceStream([]*httpclient.StreamEvent{{Data: []byte("chunk")}}), nil
}

type weightAdaptiveRetryOutbound struct {
	*PersistentOutboundTransformer
	delegate transformer.Outbound
}

func (w *weightAdaptiveRetryOutbound) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	httpReq, err := w.delegate.TransformRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	if httpReq.Headers == nil {
		httpReq.Headers = http.Header{}
	}
	if w.state.CurrentCandidate != nil && w.state.CurrentCandidate.Channel != nil && w.state.CurrentCandidate.Channel.ID == 2 {
		httpReq.Headers.Set("X-Test-Channel", "2")
	} else {
		httpReq.Headers.Set("X-Test-Channel", "1")
	}
	return httpReq, nil
}

func (w *weightAdaptiveRetryOutbound) TransformStream(ctx context.Context, req *httpclient.Request, raw streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	return w.delegate.TransformStream(ctx, req, raw)
}

func (w *weightAdaptiveRetryOutbound) PrepareForRetry(_ context.Context) error { return nil }

func (w *weightAdaptiveRetryOutbound) NextChannel(_ context.Context) error {
	w.state.CurrentCandidateIndex++
	if w.state.CurrentCandidateIndex >= len(w.state.ChannelModelsCandidates) {
		return errors.New("no more candidates")
	}
	w.state.CurrentCandidate = w.state.ChannelModelsCandidates[w.state.CurrentCandidateIndex]
	return nil
}

func TestWeightAdaptive_PipelinePreReadStreamRetryAndProbeLeasePreservation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ch1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-100", OrderingWeight: 100}}}
	ch2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-50", OrderingWeight: 50}}}

	t.Run("pre-read stream error retried on same channel and succeeds without cooling", func(t *testing.T) {
		tracker := newWeightAdaptiveTestTracker(&now)
		state := &PersistenceState{
			OriginalModel:           "gpt-5",
			Settings:                defaultWeightAdaptiveRequestSettings(1, true),
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
			CurrentCandidateIndex:   0,
			CurrentCandidate:        ch1,
		}
		persOutbound := &PersistentOutboundTransformer{state: state}
		stubOut := &weightAdaptiveStubOutbound{
			streamFn: func(attempt int, _ int) streams.Stream[*llm.Response] {
				if attempt == 1 {
					return &stubErrResponseStream{err: &httpclient.Error{StatusCode: http.StatusServiceUnavailable}}
				}
				// Verify ch1 was NOT cooled down before same-channel retry ran.
				require.False(t, tracker.Snapshot(1, "gpt-5").Cooling)
				return &stubErrResponseStream{
					events: []*llm.Response{{Choices: []llm.Choice{{Delta: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("ok")}}}}}},
				}
			},
		}
		out := &weightAdaptiveRetryOutbound{PersistentOutboundTransformer: persOutbound, delegate: stubOut}
		pipe := pipeline.NewFactory(&weightAdaptiveStubExecutor{}).Pipeline(
			weightAdaptiveStubInbound{},
			out,
			pipeline.WithRetry(1, 1, 0),
			pipeline.WithEmptyResponseDetection(),
			pipeline.WithMiddlewares(withWeightAdaptiveCooldown(persOutbound, tracker)),
		)

		res, err := pipe.Process(ctx, &httpclient.Request{})
		require.NoError(t, err)
		require.NotNil(t, res.EventStream)
		for res.EventStream.Next() {
		}
		require.NoError(t, res.EventStream.Close())
		require.Equal(t, int32(2), stubOut.attempts.Load())
		require.False(t, tracker.Snapshot(1, "gpt-5").Cooling)
	})

	t.Run("probe empty stream keeps single-flight lock during retry then escalates on failover", func(t *testing.T) {
		tracker := newWeightAdaptiveTestTracker(&now)
		tracker.RecordFailure(ctx, 1, "gpt-5", false, 0)
		now = now.Add(2 * time.Minute)

		state := &PersistenceState{
			OriginalModel:           "gpt-5",
			Settings:                defaultWeightAdaptiveRequestSettings(1, true),
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{ch1, ch2},
			CurrentCandidateIndex:   0,
			CurrentCandidate:        ch1,
		}
		persOutbound := &PersistentOutboundTransformer{state: state}
		stubOut := &weightAdaptiveStubOutbound{
			streamFn: func(attempt int, chID int) streams.Stream[*llm.Response] {
				if chID == 1 {
					// On same-channel retry (attempt 2), probe lock MUST still be held!
					if attempt == 2 {
						require.True(t, tracker.Snapshot(1, "gpt-5").Probing, "probe lease must not leak during same-channel retry")
					}
					return &stubErrResponseStream{} // empty stream -> ErrEmptyResponse in preReadLlmStream
				}
				// Switched to ch2 -> ch1 must now be escalated to 2m cooldown and lease released.
				st := tracker.Snapshot(1, "gpt-5")
				require.True(t, st.Cooling)
				require.False(t, st.Probing)
				require.Equal(t, 2, st.FailureCount)
				require.Equal(t, 2*time.Minute, st.Remaining)
				return &stubErrResponseStream{
					events: []*llm.Response{{Choices: []llm.Choice{{Delta: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("backup")}}}}}},
				}
			},
		}
		out := &weightAdaptiveRetryOutbound{PersistentOutboundTransformer: persOutbound, delegate: stubOut}
		pipe := pipeline.NewFactory(&weightAdaptiveStubExecutor{}).Pipeline(
			weightAdaptiveStubInbound{},
			out,
			pipeline.WithRetry(1, 1, 0),
			pipeline.WithEmptyResponseDetection(),
			pipeline.WithMiddlewares(withWeightAdaptiveCooldown(persOutbound, tracker)),
		)

		res, err := pipe.Process(ctx, &httpclient.Request{})
		require.NoError(t, err)
		for res.EventStream.Next() {
		}
		require.NoError(t, res.EventStream.Close())
		require.Equal(t, int32(3), stubOut.attempts.Load())
		require.False(t, tracker.Snapshot(2, "gpt-5").Cooling)
	})
}

func TestWeightAdaptive_SharedTrackerAndForgetChannel(t *testing.T) {
	ctx := context.Background()
	mgr := NewChannelLimiterManager()
	require.NotNil(t, mgr.WeightAdaptiveCooldown())

	mgr.WeightAdaptiveCooldown().RecordFailure(ctx, 7, "claude-opus-4-6", false, 0)
	mgr.WeightAdaptiveCooldown().RecordFailure(ctx, 7, "gpt-5", false, 0)
	mgr.WeightAdaptiveCooldown().RecordFailure(ctx, 8, "claude-opus-4-6", false, 0)

	mgr.Forget(7)

	require.False(t, mgr.WeightAdaptiveCooldown().Snapshot(7, "claude-opus-4-6").Cooling)
	require.False(t, mgr.WeightAdaptiveCooldown().Snapshot(7, "gpt-5").Cooling)
	require.True(t, mgr.WeightAdaptiveCooldown().Snapshot(8, "claude-opus-4-6").Cooling)
}

func TestRealtimeWeightAdaptive_ProbeAtomicResolutionAndHighestWeightFallback(t *testing.T) {
	ctx, db := setupTest(t)
	project := db.Project.Create().SetName("wa-rt-project").SaveX(ctx)
	ctx = contexts.WithProjectID(ctx, project.ID)
	system := newTestSystemService(db)
	require.NoError(t, system.SetRetryPolicy(ctx, &biz.RetryPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive}))
	channels := newTestChannelServiceForChannels(db)

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)

	actual := "gpt-realtime-2.1-mini"
	price := objects.ModelPrice{}
	for _, code := range []objects.PriceItemCode{
		objects.PriceItemCodeRealtimeInputAudio,
		objects.PriceItemCodeRealtimeInputImage,
		objects.PriceItemCodeRealtimeCachedInputText,
		objects.PriceItemCodeRealtimeCachedInputAudio,
		objects.PriceItemCodeRealtimeCachedInputImage,
	} {
		rate := decimal.NewFromInt(1)
		price.Items = append(price.Items, objects.ModelPriceItem{ItemCode: code, Pricing: objects.Pricing{Mode: objects.PricingModeUsagePerUnit, UsagePerUnit: &rate}})
	}

	createRealtimeChannel := func(name string, weight int) *biz.Channel {
		row := db.Channel.Create().
			SetType(channel.TypeOpenai).
			SetName(name).
			SetOrderingWeight(weight).
			SetBaseURL("https://api.openai.com/v1").
			SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-upstream"}).
			SetSupportedModels([]string{actual}).
			SetDefaultTestModel(actual).
			SetStatus(channel.StatusEnabled).
			SetSettings(&objects.ChannelSettings{
				Realtime: &objects.ChannelRealtimeConfig{
					Enabled:  true,
					Protocol: "openai/realtime-ws",
					BaseURL:  "wss://api.openai.com",
					Path:     "/v1/realtime",
				},
			}).
			SaveX(ctx)
		db.ChannelModelPrice.Create().SetChannelID(row.ID).SetModelID(actual).SetReferenceID(name + "-price").SetPrice(price).SaveX(ctx)
		built, err := channels.GetChannel(ctx, row.ID)
		require.NoError(t, err)
		channels.PreloadModelPricesForTest(ctx, built)
		return built
	}

	ch1 := createRealtimeChannel("rt-high", 100)
	ch2 := createRealtimeChannel("rt-low", 50)
	key := db.APIKey.Create().
		SetName("wa-rt-key").
		SetKey("synthetic-wa-rt-client").
		SetProjectID(project.ID).
		SetType(apikey.TypeUser).
		SetScopes([]string{"read_channels", "write_requests"}).
		SaveX(ctx)
	key.Edges.Project = project
	ctx = contexts.WithAPIKey(ctx, key)

	selector := &staticChannelSelector{candidates: []*ChannelModelsCandidate{
		{
			Channel:   ch1,
			APIFormat: llm.APIFormatOpenAIRealtimeWebSocket.String(),
			Models: []biz.ChannelModelEntry{
				{RequestModel: "voice-model", ActualModel: actual},
				{RequestModel: "voice-model", ActualModel: actual},
			},
		},
		{
			Channel:   ch2,
			APIFormat: llm.APIFormatOpenAIRealtimeWebSocket.String(),
			Models:    []biz.ChannelModelEntry{{RequestModel: "voice-model", ActualModel: actual}},
		},
	}}

	service := &RealtimeService{
		Channels:               channels,
		Selector:               selector,
		System:                 system,
		Usage:                  biz.NewUsageLogService(db, system, channels),
		weightAdaptiveCooldown: tracker,
		LoadBalancers: map[string]*LoadBalancer{
			biz.LoadBalancerStrategyWeightAdaptive: buildWeightAdaptiveTestLB(tracker, nil),
		},
	}

	// 1. Verify RecordRealtimeFailure atomically escalates probe without pre-EndProbe race.
	tracker.RecordFailure(ctx, ch1.ID, "voice-model", false, 0)
	now = now.Add(2 * time.Minute)
	acq, _ := tracker.TryBeginProbe(ch1.ID, "voice-model")
	require.True(t, acq)

	target := &RealtimeTarget{
		Channel:               ch1,
		RoutingModel:          "voice-model",
		WeightAdaptiveEnabled: true,
		WeightAdaptiveProbe:   true,
	}
	service.RecordRealtimeFailure(ctx, target)
	require.False(t, target.WeightAdaptiveProbe)
	st := tracker.Snapshot(ch1.ID, "voice-model")
	require.True(t, st.Cooling)
	require.False(t, st.Probing)
	require.Equal(t, 2, st.FailureCount)
	require.Equal(t, 2*time.Minute, st.Remaining)

	// 2. RecordRealtimeSuccess clears cooldown atomically.
	service.RecordRealtimeSuccess(ctx, target)
	require.False(t, tracker.Snapshot(ch1.ID, "voice-model").Cooling)

	// 3. When ch1 is mid-probe and ch2 is healthy, Prepare skips ch1 (despite multiple routes) and selects ch2.
	tracker.RecordFailure(ctx, ch1.ID, "voice-model", false, 0)
	now = now.Add(2 * time.Minute)
	acq1, _ := tracker.TryBeginProbe(ch1.ID, "voice-model")
	require.True(t, acq1)

	preparedHealthy, err := service.Prepare(ctx, "voice-model", false)
	require.NoError(t, err)
	require.Equal(t, ch2.ID, preparedHealthy.Channel.ID)

	// 4. When BOTH ch1(100) and ch2(50) are mid-probe, Prepare must fall back to highest-weight ch1 (not last ch2).
	tracker.RecordFailure(ctx, ch2.ID, "voice-model", false, 0)
	now = now.Add(2 * time.Minute)
	acq2, _ := tracker.TryBeginProbe(ch2.ID, "voice-model")
	require.True(t, acq2)

	preparedFallback, err := service.Prepare(ctx, "voice-model", false)
	require.NoError(t, err)
	require.Equal(t, ch1.ID, preparedFallback.Channel.ID, "all-probing fallback must pick highest-weight candidate")
	require.False(t, preparedFallback.WeightAdaptiveProbe)
}
