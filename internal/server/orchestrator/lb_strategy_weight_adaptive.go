// 职责: 为权重优先自适应调度提供渠道-模型维度的分层健康评分策略。
// 关联文件:
//   internal/server/orchestrator/weight_adaptive_cooldown.go
//   internal/server/orchestrator/lb_strategy_weight.go
//   internal/server/orchestrator/lb_strategy_rate_limit.go
//   internal/server/orchestrator/orchestrator.go
//   internal/server/orchestrator/realtime.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   健康层固定返回 3000 分，冷却层返回 (0, 500]，确保健康渠道始终排在冷却渠道之前，
//   且两者均严格高于 RateLimitAwareStrategy 的 -10000 耗尽惩罚，维持三层确定性顺序。

package orchestrator

import (
	"context"
	"time"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

const (
	// weightAdaptiveHealthyScore separates healthy and probe-ready channels cleanly
	// above actively cooling channels regardless of ordering weight differences,
	// while remaining well below rateLimitExhaustedScore (-10000) when exhausted.
	weightAdaptiveHealthyScore = 3000.0

	// weightAdaptiveCoolingMaxScore caps soft-cooled fallback scores well below
	// weightAdaptiveHealthyScore so cooling candidates only win when no healthy
	// candidate remains.
	weightAdaptiveCoolingMaxScore = 500.0

	weightAdaptiveCoolingScaleSeconds = 60.0
)

// WeightAdaptiveCooldownStrategy scores candidates into deterministic health tiers
// for the weight-adaptive load balancer:
//   - Healthy or probe-ready candidates receive weightAdaptiveHealthyScore so
//     WeightStrategy + RateLimitAwareStrategy strictly order them by weight.
//   - Actively cooling (or concurrently probing) candidates receive a deterministic
//     fallback score in (0, weightAdaptiveCoolingMaxScore] that favors channels
//     closest to recovery when all healthy channels are unavailable.
type WeightAdaptiveCooldownStrategy struct {
	tracker *WeightAdaptiveCooldownTracker
}

// NewWeightAdaptiveCooldownStrategy creates a new weight-adaptive cooldown scoring strategy.
func NewWeightAdaptiveCooldownStrategy(tracker *WeightAdaptiveCooldownTracker) *WeightAdaptiveCooldownStrategy {
	return &WeightAdaptiveCooldownStrategy{
		tracker: tracker,
	}
}

// Name returns the strategy name.
func (s *WeightAdaptiveCooldownStrategy) Name() string {
	return "WeightAdaptiveCooldown"
}

// Score calculates the tiered cooldown score for (channel, requestedModel).
func (s *WeightAdaptiveCooldownStrategy) Score(ctx context.Context, channel *biz.Channel, _ *biz.AggregatedMetrics) float64 {
	score, _ := s.score(ctx, channel)
	return score
}

// ScoreWithDebug calculates the tiered cooldown score with diagnostic details.
func (s *WeightAdaptiveCooldownStrategy) ScoreWithDebug(ctx context.Context, channel *biz.Channel, _ *biz.AggregatedMetrics) (float64, StrategyScore) {
	startTime := time.Now()
	score, state := s.score(ctx, channel)
	modelID := requestedModelFromContext(ctx)

	tier := "healthy"
	if state.Cooling {
		switch {
		case state.ProbeEligible:
			tier = "probe_ready"
		case state.Probing:
			tier = "probing_in_flight"
		default:
			tier = "cooling"
		}
	}

	details := map[string]any{
		"channel_id":      channel.ID,
		"model_id":        modelID,
		"tier":            tier,
		"cooldown_count":  state.FailureCount,
		"probe_eligible":  state.ProbeEligible,
		"probing":         state.Probing,
		"remaining_ms":    state.Remaining.Milliseconds(),
		"score":           score,
		"ordering_weight": channel.OrderingWeight,
	}
	if !state.CooldownUntil.IsZero() {
		details["cooldown_until"] = state.CooldownUntil.Format(time.RFC3339)
	}

	if log.DebugEnabled(ctx) {
		log.Debug(ctx, "WeightAdaptiveCooldownStrategy: scoring",
			log.Int("channel_id", channel.ID),
			log.String("channel_name", channel.Name),
			log.String("model_id", modelID),
			log.String("tier", tier),
			log.Float64("score", score),
		)
	}

	return score, StrategyScore{
		StrategyName: s.Name(),
		Score:        score,
		Details:      details,
		Duration:     time.Since(startTime),
	}
}

func (s *WeightAdaptiveCooldownStrategy) score(ctx context.Context, channel *biz.Channel) (float64, WeightAdaptiveCooldownState) {
	if s.tracker == nil || channel == nil {
		return weightAdaptiveHealthyScore, WeightAdaptiveCooldownState{}
	}

	modelID := requestedModelFromContext(ctx)
	if modelID == "" {
		return weightAdaptiveHealthyScore, WeightAdaptiveCooldownState{}
	}

	state := s.tracker.Snapshot(channel.ID, modelID)
	if !state.Cooling || state.ProbeEligible {
		return weightAdaptiveHealthyScore, state
	}

	if state.Probing {
		return weightAdaptiveCoolingMaxScore, state
	}

	remainingSeconds := state.Remaining.Seconds()
	if remainingSeconds < 0 {
		remainingSeconds = 0
	}

	score := weightAdaptiveCoolingMaxScore / (1.0 + remainingSeconds/weightAdaptiveCoolingScaleSeconds)

	return score, state
}
