// 职责: 为权重优先自适应调度提供渠道-模型维度的分层健康评分策略。
// 关联文件:
//   internal/server/orchestrator/weight_adaptive_cooldown.go
//   internal/server/orchestrator/load_balancer.go
//   internal/server/orchestrator/candidates.go
//   internal/server/orchestrator/lb_strategy_weight.go
//   internal/server/orchestrator/lb_strategy_rate_limit.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   健康层固定返回 3000 分，冷却层返回 (0, 500]，确保健康渠道始终排在冷却渠道之前，
//   且两者均严格高于 RateLimitAwareStrategy 的 -10000 耗尽惩罚，维持三层确定性顺序。
//   评分与模型重排均基于实际渠道模型（ActualModel），无模型列表时回退到请求模型。

package orchestrator

import (
	"context"
	"slices"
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
	score, _ := s.scoreModel(channel, requestedModelFromContext(ctx))
	return score
}

// ScoreCandidate calculates the tiered cooldown score using the candidate's
// primary actual channel model (falling back to requestedModel when Models is empty).
func (s *WeightAdaptiveCooldownStrategy) ScoreCandidate(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
	_ *biz.AggregatedMetrics,
) float64 {
	if candidate == nil {
		return weightAdaptiveHealthyScore
	}

	modelID := weightAdaptiveCandidatePrimaryModelID(candidate, requestedModelFromContext(ctx))
	score, _ := s.scoreModel(candidate.Channel, modelID)

	return score
}

// ScoreWithDebug calculates the tiered cooldown score with diagnostic details.
func (s *WeightAdaptiveCooldownStrategy) ScoreWithDebug(ctx context.Context, channel *biz.Channel, _ *biz.AggregatedMetrics) (float64, StrategyScore) {
	return s.scoreModelWithDebug(ctx, channel, requestedModelFromContext(ctx))
}

// ScoreCandidateWithDebug calculates the tiered cooldown score with diagnostic
// details using the candidate's primary actual channel model.
func (s *WeightAdaptiveCooldownStrategy) ScoreCandidateWithDebug(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
	_ *biz.AggregatedMetrics,
) (float64, StrategyScore) {
	if candidate == nil {
		return s.scoreModelWithDebug(ctx, nil, requestedModelFromContext(ctx))
	}

	modelID := weightAdaptiveCandidatePrimaryModelID(candidate, requestedModelFromContext(ctx))

	return s.scoreModelWithDebug(ctx, candidate.Channel, modelID)
}

func (s *WeightAdaptiveCooldownStrategy) scoreModelWithDebug(
	ctx context.Context,
	channel *biz.Channel,
	modelID string,
) (float64, StrategyScore) {
	startTime := time.Now()
	score, state := s.scoreModel(channel, modelID)

	return s.buildDebugScore(ctx, channel, modelID, score, state, startTime)
}

func (s *WeightAdaptiveCooldownStrategy) buildDebugScore(
	ctx context.Context,
	channel *biz.Channel,
	modelID string,
	score float64,
	state WeightAdaptiveCooldownState,
	startTime time.Time,
) (float64, StrategyScore) {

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

	channelID := 0
	channelName := ""
	orderingWeight := 0
	if channel != nil {
		channelID = channel.ID
		channelName = channel.Name
		orderingWeight = channel.OrderingWeight
	}

	details := map[string]any{
		"channel_id":      channelID,
		"model_id":        modelID,
		"tier":            tier,
		"cooldown_count":  state.FailureCount,
		"probe_eligible":  state.ProbeEligible,
		"probing":         state.Probing,
		"remaining_ms":    state.Remaining.Milliseconds(),
		"score":           score,
		"ordering_weight": orderingWeight,
	}
	if !state.CooldownUntil.IsZero() {
		details["cooldown_until"] = state.CooldownUntil.Format(time.RFC3339)
	}

	if log.DebugEnabled(ctx) {
		log.Debug(ctx, "WeightAdaptiveCooldownStrategy: scoring",
			log.Int("channel_id", channelID),
			log.String("channel_name", channelName),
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

func (s *WeightAdaptiveCooldownStrategy) scoreModel(channel *biz.Channel, modelID string) (float64, WeightAdaptiveCooldownState) {
	if s == nil || s.tracker == nil || channel == nil || modelID == "" {
		return weightAdaptiveHealthyScore, WeightAdaptiveCooldownState{}
	}

	state := s.tracker.Snapshot(channel.ID, modelID)

	return scoreWeightAdaptiveCooldownState(state), state
}

func scoreWeightAdaptiveCooldownState(state WeightAdaptiveCooldownState) float64 {
	if !state.Cooling || state.ProbeEligible {
		return weightAdaptiveHealthyScore
	}

	if state.Probing {
		return weightAdaptiveCoolingMaxScore
	}

	remainingSeconds := state.Remaining.Seconds()
	if remainingSeconds < 0 {
		remainingSeconds = 0
	}

	return weightAdaptiveCoolingMaxScore / (1.0 + remainingSeconds/weightAdaptiveCoolingScaleSeconds)
}

// ReorderCandidateModels returns a shallow copy of candidate whose Models (and
// aligned modelAPIFormats / APIFormat) are ordered by weight-adaptive health
// while preserving configuration order on ties.
//
// Non-sticky candidates treat healthy and probe-ready models in the same top
// tier so an expired higher-preference model regains slot 0 for a single-flight
// probe while an in-flight probe drops behind healthy fallbacks. Sticky
// candidates keep healthy models ahead of probe-ready models so active sessions
// stay on a healthy model instead of probing.
func (s *WeightAdaptiveCooldownStrategy) ReorderCandidateModels(
	candidate *ChannelModelsCandidate,
	requestedModel string,
) *ChannelModelsCandidate {
	if s == nil || s.tracker == nil || candidate == nil || candidate.Channel == nil || len(candidate.Models) <= 1 {
		return candidate
	}

	type rankedModel struct {
		index int
		tier  int
		score float64
	}

	ranked := make([]rankedModel, len(candidate.Models))
	for i, entry := range candidate.Models {
		modelID := weightAdaptiveEntryModelID(entry, requestedModel)
		state := s.tracker.Snapshot(candidate.Channel.ID, modelID)
		score := scoreWeightAdaptiveCooldownState(state)

		var tier int
		if candidate.TraceSticky {
			switch {
			case !state.Cooling:
				tier = 0
			case state.ProbeEligible:
				tier = 1
			default:
				tier = 2
			}
		} else {
			if !state.Cooling || state.ProbeEligible {
				tier = 0
			} else {
				tier = 1
			}
		}

		ranked[i] = rankedModel{
			index: i,
			tier:  tier,
			score: score,
		}
	}

	slices.SortStableFunc(ranked, func(a, b rankedModel) int {
		if a.tier != b.tier {
			if a.tier < b.tier {
				return -1
			}
			return 1
		}
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		if a.index < b.index {
			return -1
		}
		if a.index > b.index {
			return 1
		}

		return 0
	})

	changed := false
	for i, item := range ranked {
		if item.index != i {
			changed = true
			break
		}
	}
	if !changed {
		return candidate
	}

	cloned := *candidate
	reorderedModels := make([]biz.ChannelModelEntry, len(candidate.Models))
	for i, item := range ranked {
		reorderedModels[i] = candidate.Models[item.index]
	}
	cloned.Models = reorderedModels

	if len(candidate.modelAPIFormats) == len(candidate.Models) {
		reorderedFormats := make([]string, len(candidate.modelAPIFormats))
		for i, item := range ranked {
			reorderedFormats[i] = candidate.modelAPIFormats[item.index]
		}
		cloned.modelAPIFormats = reorderedFormats
		cloned.APIFormat = reorderedFormats[0]
	}

	return &cloned
}

// ReorderCandidatesModels reorders each candidate's internal Models slice without
// mutating the input slice or any shared candidate structs.
func (s *WeightAdaptiveCooldownStrategy) ReorderCandidatesModels(
	candidates []*ChannelModelsCandidate,
	requestedModel string,
) []*ChannelModelsCandidate {
	if s == nil || s.tracker == nil || len(candidates) == 0 {
		return candidates
	}

	var reordered []*ChannelModelsCandidate
	for i, candidate := range candidates {
		updated := s.ReorderCandidateModels(candidate, requestedModel)
		if updated == candidate {
			if reordered != nil {
				reordered[i] = candidate
			}
			continue
		}

		if reordered == nil {
			reordered = make([]*ChannelModelsCandidate, len(candidates))
			copy(reordered[:i], candidates[:i])
		}
		reordered[i] = updated
	}

	if reordered == nil {
		return candidates
	}

	return reordered
}

func (s *WeightAdaptiveCooldownStrategy) scoreCandidateWithState(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
) (float64, WeightAdaptiveCooldownState) {
	if s == nil || s.tracker == nil || candidate == nil || candidate.Channel == nil {
		return weightAdaptiveHealthyScore, WeightAdaptiveCooldownState{}
	}

	modelID := weightAdaptiveCandidatePrimaryModelID(candidate, requestedModelFromContext(ctx))

	return s.scoreModel(candidate.Channel, modelID)
}

func (s *WeightAdaptiveCooldownStrategy) scoreCandidateWithStateAndDebug(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
) (float64, WeightAdaptiveCooldownState, StrategyScore) {
	modelID := requestedModelFromContext(ctx)
	var channel *biz.Channel
	if candidate != nil {
		channel = candidate.Channel
		modelID = weightAdaptiveCandidatePrimaryModelID(candidate, modelID)
	}

	startTime := time.Now()
	score, state := s.scoreModel(channel, modelID)
	_, strategyScore := s.buildDebugScore(ctx, channel, modelID, score, state, startTime)

	return score, state, strategyScore
}
