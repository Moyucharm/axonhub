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
	tracker.RecordFailure(ctx, ch1.ID, actual, false, 0)
	now = now.Add(2 * time.Minute)
	acq1, _ := tracker.TryBeginProbe(ch1.ID, actual)
	require.True(t, acq1)

	preparedHealthy, err := service.Prepare(ctx, "voice-model", false)
	require.NoError(t, err)
	require.Equal(t, ch2.ID, preparedHealthy.Channel.ID)

	// 4. When BOTH ch1(100) and ch2(50) are mid-probe, Prepare must fall back to highest-weight ch1 (not last ch2).
	tracker.RecordFailure(ctx, ch2.ID, actual, false, 0)
	now = now.Add(2 * time.Minute)
	acq2, _ := tracker.TryBeginProbe(ch2.ID, actual)
	require.True(t, acq2)

	preparedFallback, err := service.Prepare(ctx, "voice-model", false)
	require.NoError(t, err)
	require.Equal(t, ch1.ID, preparedFallback.Channel.ID, "all-probing fallback must pick highest-weight candidate")
	require.False(t, preparedFallback.WeightAdaptiveProbe)
}

func TestWeightAdaptive_SameChannelMultiModelCooldownAndReorder(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 19, 47, 52, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	const (
		requestedModel = "deepseek-v4.1-flash"
		primaryModel   = "global:deepseek-v4.1-flash"
		backupModel    = "global:deepseek-v4.1-flash-sg"
	)

	ch := &biz.Channel{
		Channel: &ent.Channel{
			ID:             42,
			Name:           "wb2api",
			OrderingWeight: 100,
			Credentials: objects.ChannelCredentials{
				APIKey: "sk-test-1",
			},
		},
	}

	makeCandidate := func() *ChannelModelsCandidate {
		return &ChannelModelsCandidate{
			Channel:  ch,
			Priority: 0,
			Models: []biz.ChannelModelEntry{
				{RequestModel: requestedModel, ActualModel: primaryModel},
				{RequestModel: requestedModel, ActualModel: backupModel},
			},
			modelAPIFormats: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatAnthropicMessage.String(),
			},
			APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
		}
	}

	// Step 1: Primary model fails with HTTP 400 (model is unavailable) and same-channel
	// retry switches to backup model on the same channel and succeeds.
	// Cooldown MUST be committed for (wb2api, global:deepseek-v4.1-flash) only.
	attemptModels := make([]string, 0, 2)
	initialCandidate := makeCandidate()
	settings := defaultWeightAdaptiveRequestSettings(2, false)
	settings.RetryPolicy.MaxSingleChannelRetries = 2
	state := &PersistenceState{
		OriginalModel:           requestedModel,
		Settings:                settings,
		RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
		ChannelModelsCandidates: []*ChannelModelsCandidate{initialCandidate},
		CurrentCandidateIndex:   0,
		CurrentCandidate:        initialCandidate,
		CurrentModelIndex:       0,
	}
	persOutbound := &PersistentOutboundTransformer{state: state}
	mw := withWeightAdaptiveCooldown(persOutbound, tracker).(*weightAdaptiveCooldownMiddleware)

	// Attempt #1: primaryModel fails with HTTP 400.
	attemptModels = append(attemptModels, persOutbound.GetCurrentModelID())
	_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)
	http400 := &httpclient.Error{StatusCode: http.StatusBadRequest, Body: []byte(`{"error":{"message":"model is unavailable"}}`)}
	mw.OnOutboundRawError(ctx, http400)
	require.True(t, persOutbound.CanRetry(http400), "same candidate has another model to try")

	// Advance to model #2 on the same channel.
	state.CurrentModelIndex = 1
	attemptModels = append(attemptModels, persOutbound.GetCurrentModelID())
	_, err = mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)

	// Leaving primaryModel immediately commits its cooldown while backupModel stays healthy.
	primaryState := tracker.Snapshot(ch.ID, primaryModel)
	require.True(t, primaryState.Cooling)
	require.Equal(t, 1, primaryState.FailureCount)
	require.Equal(t, 1*time.Minute, primaryState.Remaining)
	require.False(t, tracker.Snapshot(ch.ID, backupModel).Cooling)

	// Attempt #2 succeeds on backupModel.
	_, err = mw.OnOutboundLlmResponse(ctx, &llm.Response{
		Choices: []llm.Choice{{Message: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("ok")}}}},
	})
	require.NoError(t, err)
	mw.OnProcessEnd()

	require.Equal(t, []string{primaryModel, backupModel}, attemptModels)
	require.True(t, tracker.Snapshot(ch.ID, primaryModel).Cooling, "backup model success must NOT clear primary model cooldown")
	require.False(t, tracker.Snapshot(ch.ID, backupModel).Cooling)

	// Step 2: Subsequent non-sticky request on single-channel selector must reorder
	// Models so healthy backupModel runs first (with matching APIFormat), without mutating source candidate.
	sourceCandidate := makeCandidate()
	policy := &biz.RetryPolicy{
		Enabled:                 true,
		MaxChannelRetries:       2,
		MaxSingleChannelRetries: 2,
		LoadBalancerStrategy:    biz.LoadBalancerStrategyWeightAdaptive,
		TraceStickyMode:         biz.TraceStickyDisabled,
	}
	selector := WithLoadBalancedSelector(&staticChannelSelector{candidates: []*ChannelModelsCandidate{sourceCandidate}}, lb, policy)

	selected, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Len(t, selected, 1)
	require.Equal(t, []string{backupModel, primaryModel}, []string{
		selected[0].Models[0].ActualModel,
		selected[0].Models[1].ActualModel,
	})
	require.Equal(t, llm.APIFormatAnthropicMessage.String(), selected[0].APIFormat)
	require.Equal(t, []string{
		llm.APIFormatAnthropicMessage.String(),
		llm.APIFormatOpenAIChatCompletion.String(),
	}, selected[0].modelAPIFormats)
	// Original cached candidate must remain untouched.
	require.Equal(t, primaryModel, sourceCandidate.Models[0].ActualModel)
	require.Equal(t, llm.APIFormatOpenAIChatCompletion.String(), sourceCandidate.APIFormat)

	// Step 3: Active TraceSticky session pinned to wb2api must also reorder Models
	// to avoid the cooling primary model.
	stickyCtx := contexts.WithTrace(ctx, &ent.Trace{ID: 777})
	stickyPolicy := *policy
	stickyPolicy.TraceStickyMode = biz.TraceStickyPreferPreviousChannel
	stickySelector := WithTraceStickyLoadBalancedSelector(
		&staticChannelSelector{candidates: []*ChannelModelsCandidate{makeCandidate()}},
		lb,
		&stickyPolicy,
		&fakePreviousChannelProvider{traceChannelIDs: map[int]int{777: ch.ID}},
	)
	stickySelected, err := stickySelector.Select(stickyCtx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Len(t, stickySelected, 1)
	require.True(t, stickySelected[0].TraceSticky)
	require.Equal(t, backupModel, stickySelected[0].Models[0].ActualModel)

	// Step 4: After cooldown expires (probe_ready):
	// - Sticky session stays on healthy backupModel instead of probing.
	// - New non-sticky session puts primaryModel back at slot 0 to run single-flight probe.
	now = now.Add(61 * time.Second)

	stickyAfterExpiry, err := stickySelector.Select(stickyCtx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Equal(t, backupModel, stickyAfterExpiry[0].Models[0].ActualModel)

	probeSelected, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Equal(t, primaryModel, probeSelected[0].Models[0].ActualModel)

	// Request A claims single-flight probe lease on primaryModel.
	probeOutbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			OriginalModel:           requestedModel,
			Settings:                settings,
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: probeSelected,
			CurrentCandidateIndex:   0,
			CurrentCandidate:        probeSelected[0],
			CurrentModelIndex:       0,
		},
	}
	probeMW := withWeightAdaptiveCooldown(probeOutbound, tracker).(*weightAdaptiveCooldownMiddleware)
	_, err = probeMW.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)
	require.True(t, probeMW.pending.wasProbe)

	// While Request A is probing primaryModel, new selection routes directly to backupModel.
	duringProbeSelected, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Equal(t, backupModel, duringProbeSelected[0].Models[0].ActualModel)

	// If a racing request already selected [primaryModel, backupModel] before Request A claimed the lock,
	// OnOutboundRawRequest skips primaryModel locally via errSkipModelByWeightAdaptiveProbe so CanRetry advances to backupModel.
	raceCandidate := makeCandidate()
	raceOutbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			OriginalModel:           requestedModel,
			Settings:                settings,
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{raceCandidate},
			CurrentCandidateIndex:   0,
			CurrentCandidate:        raceCandidate,
			CurrentModelIndex:       0,
		},
	}
	raceMW := withWeightAdaptiveCooldown(raceOutbound, tracker).(*weightAdaptiveCooldownMiddleware)
	_, err = raceMW.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.ErrorIs(t, err, errSkipModelByWeightAdaptiveProbe)
	require.ErrorIs(t, err, errSkipCandidateByWeightAdaptiveProbe)
	require.True(t, raceOutbound.CanRetry(err), "model probe skip must advance to next model in same candidate")
	require.True(t, raceOutbound.skipKeyPoolExclusionForProbe)
	raceMW.OnOutboundRawError(ctx, err)
	raceMW.OnProcessEnd()
	require.Equal(t, 1, tracker.Snapshot(ch.ID, primaryModel).FailureCount, "local model probe skip must not escalate backoff")

	// Request A's probe fails again -> switches to backupModel -> primaryModel escalates to 2m cooldown.
	probeMW.OnOutboundRawError(ctx, http400)
	probeOutbound.state.CurrentModelIndex = 1
	_, err = probeMW.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)

	escalated := tracker.Snapshot(ch.ID, primaryModel)
	require.True(t, escalated.Cooling)
	require.False(t, escalated.Probing)
	require.Equal(t, 2, escalated.FailureCount)
	require.Equal(t, 2*time.Minute, escalated.Remaining)

	_, err = probeMW.OnOutboundLlmResponse(ctx, &llm.Response{
		Choices: []llm.Choice{{Message: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("ok")}}}},
	})
	require.NoError(t, err)
	probeMW.OnProcessEnd()
	require.False(t, tracker.Snapshot(ch.ID, backupModel).Cooling)
}

func TestWeightAdaptive_SameChannelMultiModelAcrossPrioritiesAndSticky(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	rlTracker := NewChannelRequestTracker()
	lb := buildWeightAdaptiveTestLB(tracker, rlTracker)

	const (
		requestedModel = "deepseek-v4.1-flash"
		primaryModel   = "global:deepseek-v4.1-flash"
		backupModel    = "global:deepseek-v4.1-flash-sg"
		thirdModel     = "global:deepseek-v4.1-flash-jp"
	)

	ch := &biz.Channel{Channel: &ent.Channel{ID: 42, Name: "wb2api", OrderingWeight: 100}}
	chExhausted := &biz.Channel{Channel: &ent.Channel{ID: 99, Name: "rl-exhausted", OrderingWeight: 100}}

	makeCandidates := func() []*ChannelModelsCandidate {
		return []*ChannelModelsCandidate{
			{
				Channel:         ch,
				Priority:        0,
				Models:          []biz.ChannelModelEntry{{RequestModel: requestedModel, ActualModel: primaryModel}},
				modelAPIFormats: []string{llm.APIFormatOpenAIChatCompletion.String()},
				APIFormat:       llm.APIFormatOpenAIChatCompletion.String(),
			},
			{
				Channel:         ch,
				Priority:        1,
				Models:          []biz.ChannelModelEntry{{RequestModel: requestedModel, ActualModel: backupModel}},
				modelAPIFormats: []string{llm.APIFormatAnthropicMessage.String()},
				APIFormat:       llm.APIFormatAnthropicMessage.String(),
			},
		}
	}

	policy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    2,
		LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
		TraceStickyMode:      biz.TraceStickyDisabled,
	}

	// Healthy: Priority 0 comes before Priority 1.
	selector := WithLoadBalancedSelector(&staticChannelSelector{candidates: makeCandidates()}, lb, policy)
	healthyOrder, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Equal(t, []string{primaryModel, backupModel}, []string{
		healthyOrder[0].Models[0].ActualModel,
		healthyOrder[1].Models[0].ActualModel,
	})

	// Primary model cools down -> healthy Priority 1 overtakes cooling Priority 0,
	// even when retries are disabled (requiredCount=1) or debug mode is enabled.
	tracker.RecordFailure(ctx, ch.ID, primaryModel, false, 0)

	cooledOrder, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Equal(t, []string{backupModel, primaryModel}, []string{
		cooledOrder[0].Models[0].ActualModel,
		cooledOrder[1].Models[0].ActualModel,
	})

	noRetryPolicy := *policy
	noRetryPolicy.Enabled = false
	noRetrySelector := WithLoadBalancedSelector(&staticChannelSelector{candidates: makeCandidates()}, lb, &noRetryPolicy)
	singlePick, err := noRetrySelector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Len(t, singlePick, 1)
	require.Equal(t, backupModel, singlePick[0].Models[0].ActualModel)

	// Debug path must also map same-channel candidates back by OriginalIndex rather than Channel.ID.
	debugOpts := DefaultDebugOptions()
	debugOpts.Enabled = true
	debugCtx := EnableDebugMode(ctx, debugOpts)
	debugSorted := lb.Sort(debugCtx, makeCandidates(), requestedModel, false, sortAllCandidates)
	require.Len(t, debugSorted, 2)
	require.Equal(t, []string{backupModel, primaryModel}, []string{
		debugSorted[0].Models[0].ActualModel,
		debugSorted[1].Models[0].ActualModel,
	})

	// TraceSticky on wb2api must merge distinct actual models across priorities so
	// backupModel is not dropped and gets reordered ahead of the cooling primaryModel.
	stickyCtx := contexts.WithTrace(ctx, &ent.Trace{ID: 888})
	stickyPolicy := *policy
	stickyPolicy.TraceStickyMode = biz.TraceStickyPreferPreviousChannel
	stickySelector := WithTraceStickyLoadBalancedSelector(
		&staticChannelSelector{candidates: makeCandidates()},
		lb,
		&stickyPolicy,
		&fakePreviousChannelProvider{traceChannelIDs: map[int]int{888: ch.ID}},
	)
	stickyResult, err := stickySelector.Select(stickyCtx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Len(t, stickyResult, 1)
	require.True(t, stickyResult[0].TraceSticky)
	require.Equal(t, []string{backupModel, primaryModel}, []string{
		stickyResult[0].Models[0].ActualModel,
		stickyResult[0].Models[1].ActualModel,
	})
	require.Equal(t, llm.APIFormatAnthropicMessage.String(), stickyResult[0].APIFormat)

	// After cooldown expires -> Priority 0 becomes probe_ready and returns to #1 for new sessions.
	now = now.Add(61 * time.Second)
	probeOrder, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Equal(t, []string{primaryModel, backupModel}, []string{
		probeOrder[0].Models[0].ActualModel,
		probeOrder[1].Models[0].ActualModel,
	})

	// While Priority 0 is actively probing, concurrent sessions pick healthy Priority 1.
	acquired, skip := tracker.TryBeginProbe(ch.ID, primaryModel)
	require.True(t, acquired)
	require.False(t, skip)

	duringProbeOrder, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Equal(t, []string{backupModel, primaryModel}, []string{
		duringProbeOrder[0].Models[0].ActualModel,
		duringProbeOrder[1].Models[0].ActualModel,
	})

	// When all candidates across priorities are cooling, shorter remaining cooldown wins
	// and hard rate-limit exhausted candidates still stay last.
	tracker.RecordFailure(ctx, ch.ID, primaryModel, true, 0) // 2m remaining
	tracker.RecordFailure(ctx, ch.ID, backupModel, false, 0) // 1m remaining
	rlTracker.SetCooldown(chExhausted.ID, time.Now().Add(time.Minute))

	allCooling := append(makeCandidates(), &ChannelModelsCandidate{
		Channel:  chExhausted,
		Priority: 0,
		Models:   []biz.ChannelModelEntry{{RequestModel: requestedModel, ActualModel: thirdModel}},
	})
	allCoolingSelector := WithLoadBalancedSelector(&staticChannelSelector{candidates: allCooling}, lb, policy)
	fallbackOrder, err := allCoolingSelector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	require.Equal(t, []string{backupModel, primaryModel, thirdModel}, []string{
		fallbackOrder[0].Models[0].ActualModel,
		fallbackOrder[1].Models[0].ActualModel,
		fallbackOrder[2].Models[0].ActualModel,
	})
}

func TestWeightAdaptive_MultiChannelWithMultiModelCandidateScoring(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 20, 30, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	const (
		requestedModel = "deepseek-v4.1-flash"
		primaryModel   = "global:deepseek-v4.1-flash"
		backupModel    = "global:deepseek-v4.1-flash-sg"
		peerModel      = "peer:deepseek-v4.1-flash"
	)

	makeCandidates := func() []*ChannelModelsCandidate {
		return []*ChannelModelsCandidate{
			{
				Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "wb2api", OrderingWeight: 100}},
				Models: []biz.ChannelModelEntry{
					{RequestModel: requestedModel, ActualModel: primaryModel},
					{RequestModel: requestedModel, ActualModel: backupModel},
				},
			},
			{
				Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "backup-ch", OrderingWeight: 50}},
				Models: []biz.ChannelModelEntry{
					{RequestModel: requestedModel, ActualModel: peerModel},
				},
			},
		}
	}

	// Only primaryModel cools down: wb2api still has healthy backupModel, so wb2api stays #1
	// and routes straight to backupModel.
	tracker.RecordFailure(ctx, 1, primaryModel, false, 0)
	sorted := lb.Sort(ctx, makeCandidates(), requestedModel, false, sortAllCandidates)
	require.Equal(t, []int{1, 2}, []int{sorted[0].Channel.ID, sorted[1].Channel.ID})
	require.Equal(t, []string{backupModel, primaryModel}, []string{
		sorted[0].Models[0].ActualModel,
		sorted[0].Models[1].ActualModel,
	})

	// Once backupModel ALSO cools down, wb2api drops to cooling tier and healthy backup-ch wins.
	tracker.RecordFailure(ctx, 1, backupModel, false, 0)
	sortedBothCooling := lb.Sort(ctx, makeCandidates(), requestedModel, false, sortAllCandidates)
	require.Equal(t, []int{2, 1}, []int{sortedBothCooling[0].Channel.ID, sortedBothCooling[1].Channel.ID})
}

type modelTrackingStubOutbound struct {
	models []string
}

func (o *modelTrackingStubOutbound) APIFormat() llm.APIFormat {
	return llm.APIFormatOpenAIChatCompletion
}

func (o *modelTrackingStubOutbound) TransformError(_ context.Context, err *httpclient.Error) *llm.ResponseError {
	return &llm.ResponseError{StatusCode: err.StatusCode}
}

func (o *modelTrackingStubOutbound) TransformRequest(_ context.Context, req *llm.Request) (*httpclient.Request, error) {
	o.models = append(o.models, req.Model)
	return &httpclient.Request{
		Method: http.MethodPost,
		URL:    "https://mock.local/v1/chat/completions",
		Headers: http.Header{
			"X-Actual-Model": []string{req.Model},
		},
	}, nil
}

func (o *modelTrackingStubOutbound) TransformResponse(_ context.Context, _ *httpclient.Response) (*llm.Response, error) {
	return &llm.Response{
		Choices: []llm.Choice{{
			Message: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("ok")}},
		}},
	}, nil
}

func (o *modelTrackingStubOutbound) TransformStream(_ context.Context, _ *httpclient.Request, raw streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	_ = raw.Close()
	return &stubErrResponseStream{
		events: []*llm.Response{{
			Choices: []llm.Choice{{
				Delta: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("ok")}},
			}},
		}},
	}, nil
}

func (o *modelTrackingStubOutbound) AggregateStreamChunks(_ context.Context, _ *httpclient.Request, _ []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return []byte(`{"ok":true}`), llm.ResponseMeta{}, nil
}

type nonStreamStubInbound struct {
	model string
}

func (i nonStreamStubInbound) APIFormat() llm.APIFormat { return llm.APIFormatOpenAIChatCompletion }

func (i nonStreamStubInbound) TransformError(_ context.Context, err error) *httpclient.Error {
	return &httpclient.Error{StatusCode: http.StatusBadGateway, Body: []byte(err.Error())}
}

func (i nonStreamStubInbound) TransformRequest(_ context.Context, _ *httpclient.Request) (*llm.Request, error) {
	return &llm.Request{Model: i.model, Stream: lo.ToPtr(false)}, nil
}

func (i nonStreamStubInbound) TransformResponse(_ context.Context, _ *llm.Response) (*httpclient.Response, error) {
	return &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
}

func (i nonStreamStubInbound) TransformStream(_ context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	return streams.Map(stream, func(_ *llm.Response) *httpclient.StreamEvent {
		return &httpclient.StreamEvent{Data: []byte(`{"ok":true}`)}
	}), nil
}

func (i nonStreamStubInbound) AggregateStreamChunks(_ context.Context, _ []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return []byte(`{"ok":true}`), llm.ResponseMeta{}, nil
}

type modelAwareStubExecutor struct {
	doFn func(ctx context.Context, req *httpclient.Request) (*httpclient.Response, error)
}

func (e *modelAwareStubExecutor) Do(ctx context.Context, req *httpclient.Request) (*httpclient.Response, error) {
	return e.doFn(ctx, req)
}

func (e *modelAwareStubExecutor) DoStream(_ context.Context, _ *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error) {
	return streams.SliceStream([]*httpclient.StreamEvent{{Data: []byte("chunk")}}), nil
}

func TestWeightAdaptive_PipelineSameChannelMultiModelEndToEndAndProbeSkip(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 21, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	const (
		requestedModel = "deepseek-v4.1-flash"
		primaryModel   = "global:deepseek-v4.1-flash"
		backupModel    = "global:deepseek-v4.1-flash-sg"
	)

	modelStub := &modelTrackingStubOutbound{}
	ch := &biz.Channel{
		Channel: &ent.Channel{
			ID:             42,
			Name:           "wb2api",
			OrderingWeight: 100,
			Credentials:    objects.ChannelCredentials{APIKey: "sk-wb2api"},
		},
		Outbound: modelStub,
	}

	baseCandidate := func() *ChannelModelsCandidate {
		return &ChannelModelsCandidate{
			Channel:  ch,
			Priority: 0,
			Models: []biz.ChannelModelEntry{
				{RequestModel: requestedModel, ActualModel: primaryModel},
				{RequestModel: requestedModel, ActualModel: backupModel},
			},
			modelAPIFormats: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIChatCompletion.String(),
			},
			APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
		}
	}

	policy := &biz.RetryPolicy{
		Enabled:                 true,
		MaxChannelRetries:       2,
		MaxSingleChannelRetries: 2,
		LoadBalancerStrategy:    biz.LoadBalancerStrategyWeightAdaptive,
		TraceStickyMode:         biz.TraceStickyDisabled,
	}
	selector := WithLoadBalancedSelector(&staticChannelSelector{candidates: []*ChannelModelsCandidate{baseCandidate()}}, lb, policy)

	var dispatched []string
	executor := &modelAwareStubExecutor{
		doFn: func(_ context.Context, req *httpclient.Request) (*httpclient.Response, error) {
			actual := req.Headers.Get("X-Actual-Model")
			dispatched = append(dispatched, actual)
			if actual == primaryModel {
				return nil, &httpclient.Error{
					StatusCode: http.StatusBadRequest,
					Body:       []byte(`{"error":{"message":"model is unavailable"}}`),
				}
			}
			return &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
		},
	}

	runRequest := func(candidates []*ChannelModelsCandidate) {
		settings := defaultWeightAdaptiveRequestSettings(2, false)
		settings.RetryPolicy.MaxSingleChannelRetries = 2
		state := &PersistenceState{
			OriginalModel:           requestedModel,
			Settings:                settings,
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: candidates,
			CurrentCandidateIndex:   0,
			CurrentModelIndex:       0,
		}
		persOutbound := &PersistentOutboundTransformer{state: state}
		pipe := pipeline.NewFactory(executor).Pipeline(
			nonStreamStubInbound{model: requestedModel},
			persOutbound,
			pipeline.WithRetry(2, 2, 0),
			pipeline.WithMiddlewares(withWeightAdaptiveCooldown(persOutbound, tracker)),
		)
		res, err := pipe.Process(ctx, &httpclient.Request{})
		require.NoError(t, err)
		require.NotNil(t, res)
	}

	// Request 1: tries primaryModel (400), retries backupModel on same channel and succeeds.
	cands1, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	runRequest(cands1)
	require.Equal(t, []string{primaryModel, backupModel}, dispatched)
	require.True(t, tracker.Snapshot(ch.ID, primaryModel).Cooling)
	require.False(t, tracker.Snapshot(ch.ID, backupModel).Cooling)

	// Request 2 (during cooldown): directly dispatches backupModel with ZERO retries on primaryModel.
	dispatched = nil
	cands2, err := selector.Select(ctx, &llm.Request{Model: requestedModel})
	require.NoError(t, err)
	runRequest(cands2)
	require.Equal(t, []string{backupModel}, dispatched, "cooling model must not be retried on subsequent requests")

	// Request 3 (race during single-flight probe): if candidate starts with [primaryModel, backupModel]
	// while another request holds the probe lease on primaryModel, pipeline skips primaryModel locally
	// and dispatches only backupModel without touching the upstream for primaryModel.
	now = now.Add(61 * time.Second)
	acquired, skip := tracker.TryBeginProbe(ch.ID, primaryModel)
	require.True(t, acquired)
	require.False(t, skip)

	dispatched = nil
	runRequest([]*ChannelModelsCandidate{baseCandidate()})
	require.Equal(t, []string{backupModel}, dispatched, "local model probe skip must advance directly to backupModel")
	require.Equal(t, 1, tracker.Snapshot(ch.ID, primaryModel).FailureCount)
	require.True(t, tracker.Snapshot(ch.ID, primaryModel).Probing, "other request's probe lease must remain intact")
	tracker.EndProbe(ch.ID, primaryModel)
}

func TestWeightAdaptive_StickyCrossPriorityMergeIsolationAndEdgeCases(t *testing.T) {
	ctx := contexts.WithTrace(context.Background(), &ent.Trace{ID: 501})
	now := time.Date(2026, 12, 23, 21, 15, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	waLB := buildWeightAdaptiveTestLB(tracker, nil)
	adaptiveLB := NewLoadBalancer(nil, nil, NewWeightStrategy())

	chA := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "chA", OrderingWeight: 100}}
	chB := &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "chB", OrderingWeight: 50}}

	makeCandidates := func() []*ChannelModelsCandidate {
		return []*ChannelModelsCandidate{
			{
				Channel:         chA,
				Priority:        0,
				Models:          []biz.ChannelModelEntry{{RequestModel: "m", ActualModel: "m-primary"}},
				modelAPIFormats: []string{llm.APIFormatOpenAIChatCompletion.String()},
				APIFormat:       llm.APIFormatOpenAIChatCompletion.String(),
			},
			{
				Channel:         chB,
				Priority:        0,
				Models:          []biz.ChannelModelEntry{{RequestModel: "m", ActualModel: "m-primary"}},
				modelAPIFormats: []string{llm.APIFormatOpenAIChatCompletion.String()},
				APIFormat:       llm.APIFormatOpenAIChatCompletion.String(),
			},
			{
				Channel:         chA,
				Priority:        1,
				Models:          []biz.ChannelModelEntry{{RequestModel: "m", ActualModel: "m-fallback"}},
				modelAPIFormats: []string{llm.APIFormatAnthropicMessage.String()},
				APIFormat:       llm.APIFormatAnthropicMessage.String(),
			},
		}
	}

	t.Run("non-weight-adaptive sticky does not merge lower-priority models", func(t *testing.T) {
		policy := &biz.RetryPolicy{
			Enabled:              true,
			MaxChannelRetries:    2,
			LoadBalancerStrategy: biz.LoadBalancerStrategyAdaptive,
			TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
		}
		selector := WithTraceStickyLoadBalancedSelector(
			&staticChannelSelector{candidates: makeCandidates()},
			adaptiveLB,
			policy,
			&fakePreviousChannelProvider{traceChannelIDs: map[int]int{501: chA.ID}},
		)
		res, err := selector.Select(ctx, &llm.Request{Model: "m"})
		require.NoError(t, err)
		require.Len(t, res, 2)
		require.Equal(t, chA.ID, res[0].Channel.ID)
		require.Len(t, res[0].Models, 1, "adaptive strategy must keep Priority 0 models only so failures fail over to Priority 0 chB")
		require.Equal(t, "m-primary", res[0].Models[0].ActualModel)
		require.Equal(t, chB.ID, res[1].Channel.ID)
	})

	t.Run("weight-adaptive merge handles duplicate primary entries and missing secondary format", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{
			{
				Channel:  chA,
				Priority: 0,
				Models: []biz.ChannelModelEntry{
					{RequestModel: "m", ActualModel: "m-primary"},
					{RequestModel: "m", ActualModel: "m-primary"},
				},
				APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
			},
			{
				Channel:  chA,
				Priority: 1,
				Models:   []biz.ChannelModelEntry{{RequestModel: "m", ActualModel: "m-fallback"}},
				// Intentionally empty APIFormat to verify modelAPIFormats is not polluted with "".
			},
		}
		policy := &biz.RetryPolicy{
			Enabled:              true,
			MaxChannelRetries:    2,
			LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
			TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
		}
		selector := WithTraceStickyLoadBalancedSelector(
			&staticChannelSelector{candidates: candidates},
			waLB,
			policy,
			&fakePreviousChannelProvider{traceChannelIDs: map[int]int{501: chA.ID}},
		)
		res, err := selector.Select(ctx, &llm.Request{Model: "m"})
		require.NoError(t, err)
		require.Len(t, res, 1)
		require.Equal(t, []string{"m-primary", "m-fallback"}, []string{
			res[0].Models[0].ActualModel,
			res[0].Models[1].ActualModel,
		})
		require.Nil(t, res[0].modelAPIFormats, "partial empty formats must leave modelAPIFormats nil for fallback resolution")
	})
}

func TestWeightAdaptive_CrossPriorityAllCoolingUsesCompositeScore(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 21, 30, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	rlTracker := NewChannelRequestTracker()
	lb := buildWeightAdaptiveTestLB(tracker, rlTracker)

	chHigh := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch-high", OrderingWeight: 100}}
	chLow := &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch-low", OrderingWeight: 10}}
	chExhausted := &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "ch-exhausted", OrderingWeight: 100}}

	// chLow entered cooldown 5s earlier (rem=55s, wa≈260.87, weight=10, rl=100 -> total≈370.87).
	// chHigh entered cooldown 5s later (rem=60s, wa=250.0, weight=100, rl=100 -> total=450.0).
	// Even with a second priority group present, coolingLayer must sort by composite score (chHigh > chLow).
	tracker.RecordFailure(ctx, chLow.ID, "m-low", false, 0)
	now = now.Add(5 * time.Second)
	tracker.RecordFailure(ctx, chHigh.ID, "m-high", false, 0)
	rlTracker.SetCooldown(chExhausted.ID, time.Now().Add(time.Minute))

	candidates := []*ChannelModelsCandidate{
		{Channel: chLow, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "m", ActualModel: "m-low"}}},
		{Channel: chHigh, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "m", ActualModel: "m-high"}}},
		{Channel: chExhausted, Priority: 1, Models: []biz.ChannelModelEntry{{RequestModel: "m", ActualModel: "m-exhausted"}}},
	}

	policy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    3,
		LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
		TraceStickyMode:      biz.TraceStickyDisabled,
	}
	selector := WithLoadBalancedSelector(&staticChannelSelector{candidates: candidates}, lb, policy)
	sorted, err := selector.Select(ctx, &llm.Request{Model: "m"})
	require.NoError(t, err)
	require.Equal(t, []int{chHigh.ID, chLow.ID, chExhausted.ID}, []int{
		sorted[0].Channel.ID,
		sorted[1].Channel.ID,
		sorted[2].Channel.ID,
	})
}

type keyPoolTrackingOutbound struct {
	ch *biz.Channel
}

func (o *keyPoolTrackingOutbound) APIFormat() llm.APIFormat { return llm.APIFormatOpenAIChatCompletion }

func (o *keyPoolTrackingOutbound) TransformError(_ context.Context, err *httpclient.Error) *llm.ResponseError {
	return &llm.ResponseError{StatusCode: err.StatusCode}
}

func (o *keyPoolTrackingOutbound) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	httpReq := &httpclient.Request{
		Method: http.MethodPost,
		URL:    "https://mock.local/v1/chat/completions",
		Headers: http.Header{
			"X-Actual-Model": []string{req.Model},
		},
	}
	if o.ch != nil {
		key := o.ch.Credentials.APIKey
		if o.ch.Credentials.IsAPIKeyPool() {
			for _, candidateKey := range o.ch.Credentials.GetEnabledCredentialRefs(o.ch.DisabledAPIKeys) {
				if !contexts.IsChannelAPIKeyExcluded(ctx, candidateKey) {
					key = candidateKey
					break
				}
			}
			_ = contexts.WithChannelAPIKey(ctx, key)
		}
		httpReq.Headers.Set("X-Used-Key", key)
	}
	return httpReq, nil
}

func (o *keyPoolTrackingOutbound) TransformResponse(_ context.Context, _ *httpclient.Response) (*llm.Response, error) {
	return &llm.Response{
		Choices: []llm.Choice{{Message: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("ok")}}}},
	}, nil
}

func (o *keyPoolTrackingOutbound) TransformStream(_ context.Context, _ *httpclient.Request, raw streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	_ = raw.Close()
	return &stubErrResponseStream{}, nil
}

func (o *keyPoolTrackingOutbound) AggregateStreamChunks(_ context.Context, _ *httpclient.Request, _ []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return []byte(`{"ok":true}`), llm.ResponseMeta{}, nil
}

func TestWeightAdaptive_PipelineKeyPoolProbeSkipPreservesKeyRetryBudget(t *testing.T) {
	ctx := contexts.EnsureContainer(context.Background())
	now := time.Date(2026, 12, 23, 21, 45, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)

	const (
		requestedModel = "deepseek-v4.1-flash"
		primaryModel   = "global:deepseek-v4.1-flash"
		backupModel    = "global:deepseek-v4.1-flash-sg"
	)

	ch := &biz.Channel{
		Channel: &ent.Channel{
			ID:             77,
			Name:           "wb2api-pool",
			OrderingWeight: 100,
			Credentials: objects.ChannelCredentials{
				Mode:    objects.APIKeyModePool,
				APIKeys: []string{"sk-pool-1", "sk-pool-2"},
			},
		},
	}
	ch.Outbound = &keyPoolTrackingOutbound{ch: ch}

	// Put primaryModel into active single-flight probe by another request.
	tracker.RecordFailure(ctx, ch.ID, primaryModel, false, 0)
	now = now.Add(61 * time.Second)
	acquired, skip := tracker.TryBeginProbe(ch.ID, primaryModel)
	require.True(t, acquired)
	require.False(t, skip)
	defer tracker.EndProbe(ch.ID, primaryModel)

	t.Run("2-key pool skips probing M0 locally and still retries M1 with second pool key", func(t *testing.T) {
		reqCtx := contexts.EnsureContainer(ctx)
		candidate := &ChannelModelsCandidate{
			Channel:  ch,
			Priority: 0,
			Models: []biz.ChannelModelEntry{
				{RequestModel: requestedModel, ActualModel: primaryModel},
				{RequestModel: requestedModel, ActualModel: backupModel},
			},
			APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
		}
		settings := defaultWeightAdaptiveRequestSettings(0, false)
		settings.RetryPolicy.MaxSingleChannelRetries = 2
		state := &PersistenceState{
			OriginalModel:           requestedModel,
			Settings:                settings,
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{candidate},
			CurrentCandidateIndex:   0,
			CurrentModelIndex:       0,
		}
		persOutbound := &PersistentOutboundTransformer{state: state}

		type dispatch struct {
			model string
			key   string
		}
		var calls []dispatch
		executor := &modelAwareStubExecutor{
			doFn: func(_ context.Context, req *httpclient.Request) (*httpclient.Response, error) {
				d := dispatch{
					model: req.Headers.Get("X-Actual-Model"),
					key:   req.Headers.Get("X-Used-Key"),
				}
				calls = append(calls, d)
				if len(calls) == 1 {
					return nil, &httpclient.Error{StatusCode: http.StatusServiceUnavailable}
				}
				return &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
			},
		}

		pipe := pipeline.NewFactory(executor).Pipeline(
			nonStreamStubInbound{model: requestedModel},
			persOutbound,
			pipeline.WithRetry(0, 2, 0),
			pipeline.WithMiddlewares(withWeightAdaptiveCooldown(persOutbound, tracker)),
		)
		res, err := pipe.Process(reqCtx, &httpclient.Request{})
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, []dispatch{
			{model: backupModel, key: "sk-pool-1"},
			{model: backupModel, key: "sk-pool-2"},
		}, calls, "local probe skip on M0 must not exclude sk-pool-1 or burn the 2-key retry budget")
		require.Equal(t, 1, persOutbound.probeModelSkips)
		require.Equal(t, 1, persOutbound.keyPoolRetries)
		require.False(t, tracker.Snapshot(ch.ID, backupModel).Cooling)
	})

	t.Run("MaxSingleChannelRetries=0 never leaks internal probe skip sentinel error", func(t *testing.T) {
		singleCh := &biz.Channel{
			Channel: &ent.Channel{
				ID:             ch.ID,
				Name:           "wb2api-no-retry",
				OrderingWeight: 100,
				Credentials:    objects.ChannelCredentials{APIKey: "sk-single"},
			},
		}
		singleCh.Outbound = &keyPoolTrackingOutbound{ch: singleCh}

		candidate := &ChannelModelsCandidate{
			Channel:  singleCh,
			Priority: 0,
			Models: []biz.ChannelModelEntry{
				{RequestModel: requestedModel, ActualModel: primaryModel},
				{RequestModel: requestedModel, ActualModel: backupModel},
			},
			APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
		}
		settings := defaultWeightAdaptiveRequestSettings(0, false)
		settings.RetryPolicy.MaxSingleChannelRetries = 0
		state := &PersistenceState{
			OriginalModel:           requestedModel,
			Settings:                settings,
			RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
			ChannelModelsCandidates: []*ChannelModelsCandidate{candidate},
			CurrentCandidateIndex:   0,
			CurrentModelIndex:       0,
		}
		persOutbound := &PersistentOutboundTransformer{state: state}
		var called []string
		executor := &modelAwareStubExecutor{
			doFn: func(_ context.Context, req *httpclient.Request) (*httpclient.Response, error) {
				called = append(called, req.Headers.Get("X-Actual-Model"))
				return &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
			},
		}

		pipe := pipeline.NewFactory(executor).Pipeline(
			nonStreamStubInbound{model: requestedModel},
			persOutbound,
			pipeline.WithRetry(0, 0, 0),
			pipeline.WithMiddlewares(withWeightAdaptiveCooldown(persOutbound, tracker)),
		)
		res, err := pipe.Process(ctx, &httpclient.Request{})
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, []string{primaryModel}, called, "with zero retry budget, middleware must allow fallback dispatch rather than returning internal skip error")
	})
}

func TestWeightAdaptive_PreMiddlewareErrorSettlesPreviousPendingTarget(t *testing.T) {
	ctx := context.Background()
	const (
		requestedModel = "deepseek-v4.1-flash"
		primaryModel   = "global:deepseek-v4.1-flash"
		backupModel    = "global:deepseek-v4.1-flash-sg"
	)

	newFixture := func(tracker *WeightAdaptiveCooldownTracker) (*PersistentOutboundTransformer, *weightAdaptiveCooldownMiddleware, *ChannelModelsCandidate) {
		cand := &ChannelModelsCandidate{
			Channel: &biz.Channel{Channel: &ent.Channel{ID: 42, Name: "wb2api", OrderingWeight: 100}},
			Models: []biz.ChannelModelEntry{
				{RequestModel: requestedModel, ActualModel: primaryModel},
				{RequestModel: requestedModel, ActualModel: backupModel},
			},
		}
		settings := defaultWeightAdaptiveRequestSettings(1, false)
		settings.RetryPolicy.MaxSingleChannelRetries = 1
		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           requestedModel,
				Settings:                settings,
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{cand},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        cand,
				CurrentModelIndex:       0,
			},
		}
		mw := withWeightAdaptiveCooldown(outbound, tracker).(*weightAdaptiveCooldownMiddleware)
		return outbound, mw, cand
	}

	t.Run("local admission error before OnOutboundRawRequest on M1 preserves M0 probe escalation", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)
		tracker := newWeightAdaptiveTestTracker(&now)
		tracker.RecordFailure(ctx, 42, primaryModel, false, 0)
		now = now.Add(61 * time.Second)

		outbound, mw, _ := newFixture(tracker)
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		require.True(t, mw.pending.wasProbe)
		mw.OnOutboundRawError(ctx, &httpclient.Error{StatusCode: http.StatusBadRequest})

		// Advance to M1; simulate an earlier middleware failing with plugin overload
		// before weightAdaptiveCooldown.OnOutboundRawRequest runs for M1.
		outbound.state.CurrentModelIndex = 1
		mw.OnOutboundRawError(ctx, NewPluginOverloadedError(&llm.ResponseError{StatusCode: http.StatusTooManyRequests}))
		mw.OnProcessEnd()

		st0 := tracker.Snapshot(42, primaryModel)
		require.True(t, st0.Cooling)
		require.False(t, st0.Probing)
		require.Equal(t, 2, st0.FailureCount, "M0 probe failure must escalate to 2m cooldown")
		require.Equal(t, 2*time.Minute, st0.Remaining)
		require.False(t, tracker.Snapshot(42, backupModel).Cooling, "local admission error must not cool down M1")
	})

	t.Run("pre-middleware 429 Retry-After on M1 does not overwrite M0 pending state", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 22, 10, 0, 0, time.UTC)
		tracker := newWeightAdaptiveTestTracker(&now)

		outbound, mw, _ := newFixture(tracker)
		_, err := mw.OnOutboundRawRequest(ctx, &httpclient.Request{})
		require.NoError(t, err)
		mw.OnOutboundRawError(ctx, &httpclient.Error{StatusCode: http.StatusBadRequest})

		outbound.state.CurrentModelIndex = 1
		mw.OnOutboundRawError(ctx, &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Headers:    http.Header{"Retry-After": []string{"180"}},
		})
		mw.OnProcessEnd()

		st0 := tracker.Snapshot(42, primaryModel)
		require.True(t, st0.Cooling)
		require.Equal(t, 1*time.Minute, st0.Remaining, "M0 must keep its own 1m cooldown without inheriting M1 Retry-After")

		st1 := tracker.Snapshot(42, backupModel)
		require.True(t, st1.Cooling)
		require.Equal(t, 180*time.Second, st1.Remaining, "M1 must record its own 180s Retry-After cooldown")
	})
}

func TestWeightAdaptive_PipelineStreamSameChannelMultiModelCooldown(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 22, 20, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	const (
		requestedModel = "deepseek-v4.1-flash"
		primaryModel   = "global:deepseek-v4.1-flash"
		backupModel    = "global:deepseek-v4.1-flash-sg"
	)

	var seenModels []string
	streamOutbound := &streamModelSwitchingStubOutbound{
		streamFn: func(model string) streams.Stream[*llm.Response] {
			seenModels = append(seenModels, model)
			if model == primaryModel {
				return &stubErrResponseStream{} // empty stream -> ErrEmptyResponse in preReadLlmStream
			}
			return &stubErrResponseStream{
				events: []*llm.Response{{
					Choices: []llm.Choice{{
						Delta: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("stream-ok")}},
					}},
				}},
			}
		},
	}

	ch := &biz.Channel{
		Channel: &ent.Channel{
			ID:             55,
			Name:           "wb2api-stream",
			OrderingWeight: 100,
			Credentials:    objects.ChannelCredentials{APIKey: "sk-stream"},
		},
		Outbound: streamOutbound,
	}
	cand := &ChannelModelsCandidate{
		Channel:  ch,
		Priority: 0,
		Models: []biz.ChannelModelEntry{
			{RequestModel: requestedModel, ActualModel: primaryModel},
			{RequestModel: requestedModel, ActualModel: backupModel},
		},
		APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
	}

	settings := defaultWeightAdaptiveRequestSettings(1, true)
	settings.RetryPolicy.MaxSingleChannelRetries = 2
	state := &PersistenceState{
		OriginalModel:           requestedModel,
		Settings:                settings,
		RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
		ChannelModelsCandidates: []*ChannelModelsCandidate{cand},
		CurrentCandidateIndex:   0,
		CurrentModelIndex:       0,
	}
	persOutbound := &PersistentOutboundTransformer{state: state}
	pipe := pipeline.NewFactory(&weightAdaptiveStubExecutor{}).Pipeline(
		weightAdaptiveStubInbound{},
		persOutbound,
		pipeline.WithRetry(1, 2, 0),
		pipeline.WithEmptyResponseDetection(),
		pipeline.WithMiddlewares(withWeightAdaptiveCooldown(persOutbound, tracker)),
	)

	res, err := pipe.Process(ctx, &httpclient.Request{})
	require.NoError(t, err)
	require.NotNil(t, res.EventStream)
	for res.EventStream.Next() {
	}
	require.NoError(t, res.EventStream.Close())

	require.Equal(t, []string{primaryModel, backupModel}, seenModels)
	require.True(t, tracker.Snapshot(ch.ID, primaryModel).Cooling, "empty stream on primaryModel must enter cooldown after switching to backupModel")
	require.False(t, tracker.Snapshot(ch.ID, backupModel).Cooling)

	// Next selection reorders straight to backupModel.
	policy := &biz.RetryPolicy{
		Enabled:                 true,
		MaxChannelRetries:       1,
		MaxSingleChannelRetries: 2,
		LoadBalancerStrategy:    biz.LoadBalancerStrategyWeightAdaptive,
	}
	selector := WithLoadBalancedSelector(&staticChannelSelector{candidates: []*ChannelModelsCandidate{cand}}, lb, policy)
	nextSelected, err := selector.Select(ctx, &llm.Request{Model: requestedModel, Stream: lo.ToPtr(true)})
	require.NoError(t, err)
	require.Equal(t, backupModel, nextSelected[0].Models[0].ActualModel)
}

type streamModelSwitchingStubOutbound struct {
	streamFn func(model string) streams.Stream[*llm.Response]
}

func (o *streamModelSwitchingStubOutbound) APIFormat() llm.APIFormat {
	return llm.APIFormatOpenAIChatCompletion
}

func (o *streamModelSwitchingStubOutbound) TransformError(_ context.Context, err *httpclient.Error) *llm.ResponseError {
	return &llm.ResponseError{StatusCode: err.StatusCode}
}

func (o *streamModelSwitchingStubOutbound) TransformRequest(_ context.Context, req *llm.Request) (*httpclient.Request, error) {
	return &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "https://mock.local/v1/chat/completions",
		Headers: http.Header{"X-Actual-Model": []string{req.Model}},
	}, nil
}

func (o *streamModelSwitchingStubOutbound) TransformResponse(_ context.Context, _ *httpclient.Response) (*llm.Response, error) {
	return &llm.Response{}, nil
}

func (o *streamModelSwitchingStubOutbound) TransformStream(_ context.Context, req *httpclient.Request, raw streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	_ = raw.Close()
	return o.streamFn(req.Headers.Get("X-Actual-Model")), nil
}

func (o *streamModelSwitchingStubOutbound) AggregateStreamChunks(_ context.Context, _ *httpclient.Request, _ []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return []byte(`{"ok":true}`), llm.ResponseMeta{}, nil
}

func TestRealtimeWeightAdaptive_PrunesIneligibleModelsAndTracksActualModel(t *testing.T) {
	ctx, db := setupTest(t)
	project := db.Project.Create().SetName("wa-rt-prune-project").SaveX(ctx)
	ctx = contexts.WithProjectID(ctx, project.ID)
	system := newTestSystemService(db)
	require.NoError(t, system.SetRetryPolicy(ctx, &biz.RetryPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive}))
	channels := newTestChannelServiceForChannels(db)

	now := time.Date(2026, 12, 23, 22, 30, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)

	const (
		validModelA = "gpt-realtime-2.1-mini"
		validModelB = "gpt-realtime-2.1"
		badModel    = "unsupported-realtime-model"
	)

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

	createRTChannel := func(name string, weight int, pricedModels ...string) *biz.Channel {
		row := db.Channel.Create().
			SetType(channel.TypeOpenai).
			SetName(name).
			SetOrderingWeight(weight).
			SetBaseURL("https://api.openai.com/v1").
			SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-upstream"}).
			SetSupportedModels([]string{badModel, validModelA, validModelB}).
			SetDefaultTestModel(validModelA).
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
		for _, m := range pricedModels {
			db.ChannelModelPrice.Create().SetChannelID(row.ID).SetModelID(m).SetReferenceID(name + "-" + m).SetPrice(price).SaveX(ctx)
		}
		built, err := channels.GetChannel(ctx, row.ID)
		require.NoError(t, err)
		channels.PreloadModelPricesForTest(ctx, built)
		return built
	}

	ch1 := createRTChannel("rt-high-mixed", 100, validModelA)
	// Attach an incomplete realtime price for validModelB on ch1 so ValidateOpenAIRealtimePrice rejects it.
	invalidRate := decimal.NewFromInt(1)
	invalidPrice := objects.ModelPrice{
		Items: []objects.ModelPriceItem{{
			ItemCode: objects.PriceItemCodeRealtimeInputAudio,
			Pricing:  objects.Pricing{Mode: objects.PricingModeUsagePerUnit, UsagePerUnit: &invalidRate},
		}},
	}
	db.ChannelModelPrice.Create().
		SetChannelID(ch1.ID).
		SetModelID(validModelB).
		SetReferenceID("rt-high-mixed-invalid-" + validModelB).
		SetPrice(invalidPrice).
		SaveX(ctx)
	ch2 := createRTChannel("rt-low-healthy", 50, validModelA)
	chMulti := createRTChannel("rt-single-multi", 100, validModelA, validModelB)
	// Reload channel service cache so UsageLogService.RealtimePrice sees the enabled channels and their prices.
	channels = newTestChannelServiceForChannels(db)
	ch1 = channels.GetEnabledChannel(ch1.ID)
	require.NotNil(t, ch1)
	channels.PreloadModelPricesForTest(ctx, ch1)
	ch2 = channels.GetEnabledChannel(ch2.ID)
	require.NotNil(t, ch2)
	channels.PreloadModelPricesForTest(ctx, ch2)
	chMulti = channels.GetEnabledChannel(chMulti.ID)
	require.NotNil(t, chMulti)
	channels.PreloadModelPricesForTest(ctx, chMulti)

	key := db.APIKey.Create().
		SetName("wa-rt-prune-key").
		SetKey("synthetic-wa-rt-prune").
		SetProjectID(project.ID).
		SetType(apikey.TypeUser).
		SetScopes([]string{"read_channels", "write_requests"}).
		SaveX(ctx)
	key.Edges.Project = project
	ctx = contexts.WithAPIKey(ctx, key)

	service := &RealtimeService{
		Channels:               channels,
		System:                 system,
		Usage:                  biz.NewUsageLogService(db, system, channels),
		weightAdaptiveCooldown: tracker,
		LoadBalancers: map[string]*LoadBalancer{
			biz.LoadBalancerStrategyWeightAdaptive: buildWeightAdaptiveTestLB(tracker, nil),
		},
	}

	// Case 1: ch1 has [badModel(unsupported), validModelB(invalid realtime price), validModelA(cooling)],
	// ch2 has [validModelA(healthy)]. Pruning ineligible models ensures ch1 is scored by
	// validModelA (cooling) and yields to healthy ch2.
	tracker.RecordFailure(ctx, ch1.ID, validModelA, false, 0)
	service.Selector = &staticChannelSelector{candidates: []*ChannelModelsCandidate{
		{
			Channel:   ch1,
			APIFormat: llm.APIFormatOpenAIRealtimeWebSocket.String(),
			Models: []biz.ChannelModelEntry{
				{RequestModel: "voice-alias", ActualModel: badModel},
				{RequestModel: "voice-alias", ActualModel: validModelB},
				{RequestModel: "voice-alias", ActualModel: validModelA},
			},
		},
		{
			Channel:   ch2,
			APIFormat: llm.APIFormatOpenAIRealtimeWebSocket.String(),
			Models:    []biz.ChannelModelEntry{{RequestModel: "voice-alias", ActualModel: validModelA}},
		},
	}}
	picked, err := service.Prepare(ctx, "voice-alias", false)
	require.NoError(t, err)
	require.Equal(t, ch2.ID, picked.Channel.ID, "ineligible model must be pruned before weight-adaptive scoring")
	require.Equal(t, validModelA, picked.Model)

	// Case 2: Single channel with [badModel, validModelA(cooling), validModelB(healthy)] picks validModelB.
	tracker.RecordFailure(ctx, chMulti.ID, validModelA, false, 0)
	service.Selector = &staticChannelSelector{candidates: []*ChannelModelsCandidate{
		{
			Channel:   chMulti,
			APIFormat: llm.APIFormatOpenAIRealtimeWebSocket.String(),
			Models: []biz.ChannelModelEntry{
				{RequestModel: "voice-alias", ActualModel: badModel},
				{RequestModel: "voice-alias", ActualModel: validModelA},
				{RequestModel: "voice-alias", ActualModel: validModelB},
			},
		},
	}}
	pickedMulti, err := service.Prepare(ctx, "voice-alias", false)
	require.NoError(t, err)
	require.Equal(t, chMulti.ID, pickedMulti.Channel.ID)
	require.Equal(t, validModelB, pickedMulti.Model)

	// Case 3: Target with Model != RoutingModel tracks cooldown & probe lease strictly by Target.Model.
	target := &RealtimeTarget{
		Channel:               chMulti,
		Model:                 validModelB,
		RoutingModel:          "voice-alias",
		WeightAdaptiveEnabled: true,
	}
	service.RecordRealtimeFailure(ctx, target)
	require.True(t, tracker.Snapshot(chMulti.ID, validModelB).Cooling)
	require.False(t, tracker.Snapshot(chMulti.ID, "voice-alias").Cooling)

	now = now.Add(2 * time.Minute)
	acq, _ := tracker.TryBeginProbe(chMulti.ID, validModelB)
	require.True(t, acq)
	target.WeightAdaptiveProbe = true
	service.ReleaseRealtimeProbe(target)
	require.False(t, tracker.Snapshot(chMulti.ID, validModelB).Probing)

	service.RecordRealtimeSuccess(ctx, target)
	require.False(t, tracker.Snapshot(chMulti.ID, validModelB).Cooling)
}

func TestWeightAdaptive_StatefulResponsesContinuationDoesNotSkipOrClaimProbe(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 22, 45, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)

	const (
		requestedModel = "deepseek-v4.1-flash"
		primaryModel   = "global:deepseek-v4.1-flash"
		backupModel    = "global:deepseek-v4.1-flash-sg"
	)

	ch := &biz.Channel{Channel: &ent.Channel{ID: 42, Name: "wb2api", OrderingWeight: 100}}
	cand := &ChannelModelsCandidate{
		Channel: ch,
		Models: []biz.ChannelModelEntry{
			{RequestModel: requestedModel, ActualModel: primaryModel},
			{RequestModel: requestedModel, ActualModel: backupModel},
		},
	}

	tracker.RecordFailure(ctx, ch.ID, primaryModel, false, 0)
	now = now.Add(61 * time.Second)
	acquired, skip := tracker.TryBeginProbe(ch.ID, primaryModel)
	require.True(t, acquired)
	require.False(t, skip)
	defer tracker.EndProbe(ch.ID, primaryModel)

	newMW := func(cont *responsesContinuation) *weightAdaptiveCooldownMiddleware {
		settings := defaultWeightAdaptiveRequestSettings(1, false)
		settings.RetryPolicy.MaxSingleChannelRetries = 2
		outbound := &PersistentOutboundTransformer{
			state: &PersistenceState{
				OriginalModel:           requestedModel,
				Settings:                settings,
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive},
				ChannelModelsCandidates: []*ChannelModelsCandidate{cand},
				CurrentCandidateIndex:   0,
				CurrentCandidate:        cand,
				CurrentModelIndex:       0,
				ResponsesContinuation:   cont,
			},
		}
		return withWeightAdaptiveCooldown(outbound, tracker).(*weightAdaptiveCooldownMiddleware)
	}

	// Incomplete stateful continuation (bound to origin) must pass through without skipping or claiming probe.
	mwStateful := newMW(&responsesContinuation{previous: "resp_prev_123", complete: false})
	_, err := mwStateful.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)
	require.False(t, mwStateful.pending.wasProbe)

	// Completed snapshot continuation is no longer pinned to origin and participates in single-flight probe skipping.
	mwComplete := newMW(&responsesContinuation{previous: "resp_prev_123", complete: true})
	_, err = mwComplete.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.ErrorIs(t, err, errSkipModelByWeightAdaptiveProbe)
}

func TestWeightAdaptive_LazyPruneExpiredEntriesAndMultiPriorityDebugSort(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	tracker.pruneThreshold = 3
	tracker.pruneInterval = time.Minute

	// Populate transient wildcard model entries on channel 1.
	tracker.RecordFailure(ctx, 1, "dyn-model-a", false, 0)
	tracker.RecordFailure(ctx, 1, "dyn-model-b", false, 0)
	tracker.RecordFailure(ctx, 1, "dyn-model-c", false, 0)
	tracker.RecordSuccess(ctx, 1, "dyn-model-c")

	// Entry with a long explicit Retry-After beyond failureStatsTTL must not be pruned while still cooling.
	tracker.RecordFailure(ctx, 1, "dyn-model-long-retry", false, 45*time.Minute)

	// Advance past failureStatsTTL (30m) + pruneInterval, while dyn-model-long-retry still has ~14m remaining.
	now = now.Add(31 * time.Minute)
	tracker.RecordFailure(ctx, 2, "fresh-model", false, 0)

	tracker.mu.RLock()
	_, hasA := tracker.entries[biz.ChannelModelKey{ChannelID: 1, ModelID: "dyn-model-a"}]
	_, hasB := tracker.entries[biz.ChannelModelKey{ChannelID: 1, ModelID: "dyn-model-b"}]
	_, hasC := tracker.entries[biz.ChannelModelKey{ChannelID: 1, ModelID: "dyn-model-c"}]
	_, hasLong := tracker.entries[biz.ChannelModelKey{ChannelID: 1, ModelID: "dyn-model-long-retry"}]
	_, hasFresh := tracker.entries[biz.ChannelModelKey{ChannelID: 2, ModelID: "fresh-model"}]
	tracker.mu.RUnlock()

	require.False(t, hasA, "expired failure entry should be lazily evicted")
	require.False(t, hasB, "expired failure entry should be lazily evicted")
	require.False(t, hasC, "recovered idle entry past TTL should be lazily evicted")
	require.True(t, hasLong, "still-cooling long Retry-After entry must be retained")
	require.True(t, hasFresh, "newly written entry must be retained")

	// Verify multi-priority weight-adaptive debug path exercises strategy debug scoring cleanly.
	lb := buildWeightAdaptiveTestLB(tracker, nil)
	lb.debug = true
	policy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    2,
		LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
	}
	p0Cooling := &ChannelModelsCandidate{
		Channel:  &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "p0-cooling", OrderingWeight: 100}},
		Priority: 0,
		Models:   []biz.ChannelModelEntry{{RequestModel: "fresh-model", ActualModel: "fresh-model"}},
	}
	p1Healthy := &ChannelModelsCandidate{
		Channel:  &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "p1-healthy", OrderingWeight: 50}},
		Priority: 1,
		Models:   []biz.ChannelModelEntry{{RequestModel: "fresh-model", ActualModel: "fresh-model"}},
	}
	selector := WithLoadBalancedSelector(
		&staticChannelSelector{candidates: []*ChannelModelsCandidate{p0Cooling, p1Healthy}},
		lb,
		policy,
	)
	ordered, err := selector.Select(ctx, &llm.Request{Model: "fresh-model"})
	require.NoError(t, err)
	require.Len(t, ordered, 2)
	require.Equal(t, 3, ordered[0].Channel.ID)
	require.Equal(t, 2, ordered[1].Channel.ID)
}

