// 职责: 管理权重优先自适应模式下的渠道-模型退避冷却、单飞试探锁与请求生命周期跟踪。
// 关联文件:
//   internal/server/orchestrator/lb_strategy_weight_adaptive.go
//   internal/server/orchestrator/orchestrator.go
//   internal/server/orchestrator/channel_limiter_manager.go
//   internal/server/orchestrator/outbound.go
//   internal/server/orchestrator/responses_health.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   冷却键按 (channelID, actualModel) 维度追踪，避免同渠道多模型切换时误判为同模型重试。
//   仅在离开失败渠道/模型或整个请求耗尽重试时提交冷却，同一模型重试成功后不会误冷却。
//   冷却期内并发老会话失败不会重复叠加退避阶梯，避免短暂抖动被瞬间拉满到最大冷却时长。
//   流式请求在 OnProcessEnd 才正式将试探租约交接给客户端，预读阶段（preReadLlmStream）或
//   autoAggregateStream 失败时会把租约交还给中间件，由重试循环统一结算。

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

const (
	defaultWeightAdaptiveBaseCooldown    = 1 * time.Minute
	defaultWeightAdaptiveMaxCooldown     = 15 * time.Minute
	defaultWeightAdaptiveFailureStatsTTL = 30 * time.Minute
	defaultWeightAdaptivePruneThreshold  = 256
	defaultWeightAdaptivePruneInterval   = 5 * time.Minute
)

// errSkipCandidateByWeightAdaptiveProbe is returned before dispatch when another
// request is already running the single-flight probe for an expired cooldown slot
// and remaining channel-switch budget allows moving to the next candidate.
var errSkipCandidateByWeightAdaptiveProbe = errors.New("skip candidate: weight-adaptive probe already in progress")

// errSkipModelByWeightAdaptiveProbe wraps errSkipCandidateByWeightAdaptiveProbe so
// shared local-skip checks treat both identically, while PersistentOutboundTransformer.CanRetry
// can advance to the next model inside the same candidate without failing the whole channel.
var errSkipModelByWeightAdaptiveProbe = fmt.Errorf("skip model: %w", errSkipCandidateByWeightAdaptiveProbe)

func weightAdaptiveEntryModelID(entry biz.ChannelModelEntry, fallbackModel string) string {
	if entry.ActualModel != "" {
		return entry.ActualModel
	}
	if entry.RequestModel != "" {
		return entry.RequestModel
	}

	return fallbackModel
}

func weightAdaptiveCandidatePrimaryModelID(candidate *ChannelModelsCandidate, fallbackModel string) string {
	if candidate != nil && len(candidate.Models) > 0 {
		return weightAdaptiveEntryModelID(candidate.Models[0], fallbackModel)
	}

	return fallbackModel
}

func weightAdaptiveCurrentModelID(outbound *PersistentOutboundTransformer) string {
	if outbound == nil || outbound.state == nil {
		return ""
	}
	if outbound.state.CurrentCandidate != nil &&
		outbound.state.CurrentModelIndex >= 0 &&
		outbound.state.CurrentModelIndex < len(outbound.state.CurrentCandidate.Models) {
		return weightAdaptiveEntryModelID(
			outbound.state.CurrentCandidate.Models[outbound.state.CurrentModelIndex],
			outbound.GetRequestedModel(),
		)
	}

	return outbound.GetRequestedModel()
}

// WeightAdaptiveCooldownState is a point-in-time snapshot for one (channel, model) pair.
type WeightAdaptiveCooldownState struct {
	Cooling       bool
	ProbeEligible bool
	Probing       bool
	FailureCount  int
	Remaining     time.Duration
	CooldownUntil time.Time
}

type weightAdaptiveCooldownEntry struct {
	mu                sync.Mutex
	failureCount      int
	lastFailureAt     time.Time
	lastTouchedAt     time.Time
	cooldownUntil     time.Time
	probingInProgress int32
}

// WeightAdaptiveCooldownTracker tracks per-(channel, model) exponential backoff
// cooldowns and single-flight recovery probes for the weight-adaptive strategy.
type WeightAdaptiveCooldownTracker struct {
	mu              sync.RWMutex
	entries         map[biz.ChannelModelKey]*weightAdaptiveCooldownEntry
	lastPrunedAt    time.Time
	pruneThreshold  int
	pruneInterval   time.Duration
	baseCooldown    time.Duration
	maxCooldown     time.Duration
	failureStatsTTL time.Duration
	now             func() time.Time
}

// NewWeightAdaptiveCooldownTracker creates a tracker with default backoff settings
// (1m -> 2m -> 4m -> 8m -> 15m cap, 30m idle TTL auto-reset).
func NewWeightAdaptiveCooldownTracker() *WeightAdaptiveCooldownTracker {
	return &WeightAdaptiveCooldownTracker{
		entries:         make(map[biz.ChannelModelKey]*weightAdaptiveCooldownEntry),
		pruneThreshold:  defaultWeightAdaptivePruneThreshold,
		pruneInterval:   defaultWeightAdaptivePruneInterval,
		baseCooldown:    defaultWeightAdaptiveBaseCooldown,
		maxCooldown:     defaultWeightAdaptiveMaxCooldown,
		failureStatsTTL: defaultWeightAdaptiveFailureStatsTTL,
		now:             time.Now,
	}
}

func (t *WeightAdaptiveCooldownTracker) currentTime() time.Time {
	if t != nil && t.now != nil {
		return t.now()
	}

	return time.Now()
}

func (t *WeightAdaptiveCooldownTracker) getEntry(channelID int, modelID string) *weightAdaptiveCooldownEntry {
	key := biz.ChannelModelKey{ChannelID: channelID, ModelID: modelID}

	t.mu.RLock()
	entry := t.entries[key]
	t.mu.RUnlock()

	return entry
}

func (t *WeightAdaptiveCooldownTracker) effectivePruneThreshold() int {
	if t.pruneThreshold > 0 {
		return t.pruneThreshold
	}

	return defaultWeightAdaptivePruneThreshold
}

func (t *WeightAdaptiveCooldownTracker) effectivePruneInterval() time.Duration {
	if t.pruneInterval > 0 {
		return t.pruneInterval
	}

	return defaultWeightAdaptivePruneInterval
}

func (t *WeightAdaptiveCooldownTracker) maybePruneExpiredLocked(now time.Time, keepKey biz.ChannelModelKey) {
	if len(t.entries) < t.effectivePruneThreshold() {
		return
	}
	if !t.lastPrunedAt.IsZero() && now.Sub(t.lastPrunedAt) < t.effectivePruneInterval() {
		return
	}
	t.lastPrunedAt = now

	for k, e := range t.entries {
		if k == keepKey || e == nil {
			continue
		}
		if !e.mu.TryLock() {
			continue
		}
		idleAnchor := e.lastTouchedAt
		if e.lastFailureAt.After(idleAnchor) {
			idleAnchor = e.lastFailureAt
		}
		expired := atomic.LoadInt32(&e.probingInProgress) == 0 &&
			!now.Before(e.cooldownUntil) &&
			!idleAnchor.IsZero() &&
			now.Sub(idleAnchor) > t.failureStatsTTL
		e.mu.Unlock()
		if expired {
			delete(t.entries, k)
		}
	}
}

func (t *WeightAdaptiveCooldownTracker) getOrCreateEntry(channelID int, modelID string, now time.Time) *weightAdaptiveCooldownEntry {
	key := biz.ChannelModelKey{ChannelID: channelID, ModelID: modelID}

	t.mu.RLock()
	existing, ok := t.entries[key]
	needPrune := len(t.entries) >= t.effectivePruneThreshold() &&
		(t.lastPrunedAt.IsZero() || now.Sub(t.lastPrunedAt) >= t.effectivePruneInterval())
	t.mu.RUnlock()
	if ok && !needPrune {
		return existing
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.maybePruneExpiredLocked(now, key)

	if entry, found := t.entries[key]; found {
		return entry
	}

	entry := &weightAdaptiveCooldownEntry{lastTouchedAt: now}
	t.entries[key] = entry

	return entry
}

// ForgetChannel removes all cached cooldown entries for channelID when a channel
// is updated or deleted so entries do not linger indefinitely in memory.
func (t *WeightAdaptiveCooldownTracker) ForgetChannel(channelID int) {
	if t == nil || channelID == 0 {
		return
	}

	t.mu.Lock()
	for key := range t.entries {
		if key.ChannelID == channelID {
			delete(t.entries, key)
		}
	}
	t.mu.Unlock()
}

// Snapshot returns the current cooldown and probe eligibility state for (channelID, modelID).
// Expired failure stats beyond failureStatsTTL are lazily reset to healthy.
func (t *WeightAdaptiveCooldownTracker) Snapshot(channelID int, modelID string) WeightAdaptiveCooldownState {
	if t == nil || channelID == 0 || modelID == "" {
		return WeightAdaptiveCooldownState{}
	}

	entry := t.getEntry(channelID, modelID)
	if entry == nil {
		return WeightAdaptiveCooldownState{}
	}

	now := t.currentTime()

	entry.mu.Lock()
	defer entry.mu.Unlock()

	if t.resetIfTTLExpiredLocked(entry, now) || entry.failureCount == 0 {
		return WeightAdaptiveCooldownState{}
	}

	if now.Before(entry.cooldownUntil) {
		return WeightAdaptiveCooldownState{
			Cooling:       true,
			FailureCount:  entry.failureCount,
			Remaining:     entry.cooldownUntil.Sub(now),
			CooldownUntil: entry.cooldownUntil,
		}
	}

	probing := atomic.LoadInt32(&entry.probingInProgress) != 0

	return WeightAdaptiveCooldownState{
		Cooling:       true,
		ProbeEligible: !probing,
		Probing:       probing,
		FailureCount:  entry.failureCount,
		CooldownUntil: entry.cooldownUntil,
	}
}

// TryBeginProbe attempts to claim the single-flight probe lease for an expired
// cooldown entry. Returns:
//   - acquired=true when this caller owns the probe lease and should proceed;
//   - acquired=false, skip=true when the entry's cooldown expired and another
//     caller already holds the probe lease;
//   - acquired=false, skip=false when the entry is healthy or still actively cooling.
func (t *WeightAdaptiveCooldownTracker) TryBeginProbe(channelID int, modelID string) (acquired bool, skip bool) {
	if t == nil || channelID == 0 || modelID == "" {
		return false, false
	}

	entry := t.getEntry(channelID, modelID)
	if entry == nil {
		return false, false
	}

	now := t.currentTime()

	entry.mu.Lock()
	defer entry.mu.Unlock()

	if t.resetIfTTLExpiredLocked(entry, now) || entry.failureCount == 0 {
		return false, false
	}

	if now.Before(entry.cooldownUntil) {
		return false, false
	}

	if atomic.CompareAndSwapInt32(&entry.probingInProgress, 0, 1) {
		return true, false
	}

	return false, true
}

// EndProbe releases an active single-flight probe lease without altering cooldown counters.
func (t *WeightAdaptiveCooldownTracker) EndProbe(channelID int, modelID string) {
	if t == nil || channelID == 0 || modelID == "" {
		return
	}

	entry := t.getEntry(channelID, modelID)
	if entry == nil {
		return
	}

	atomic.StoreInt32(&entry.probingInProgress, 0)
}

// RecordSuccess clears any cooldown state and releases the probe lease for (channelID, modelID).
func (t *WeightAdaptiveCooldownTracker) RecordSuccess(ctx context.Context, channelID int, modelID string) {
	if t == nil || channelID == 0 || modelID == "" {
		return
	}

	entry := t.getEntry(channelID, modelID)
	if entry == nil {
		return
	}

	now := t.currentTime()
	entry.mu.Lock()
	prevFailures := entry.failureCount
	entry.failureCount = 0
	entry.lastFailureAt = time.Time{}
	entry.lastTouchedAt = now
	entry.cooldownUntil = time.Time{}
	atomic.StoreInt32(&entry.probingInProgress, 0)
	entry.mu.Unlock()

	if prevFailures > 0 {
		log.Info(ctx, "weight-adaptive channel model recovered from cooldown",
			log.Int("channel_id", channelID),
			log.String("model_id", modelID),
			log.Int("previous_cooldown_count", prevFailures),
		)
	}
}

// RecordFailure records an exhausted channel attempt for (channelID, modelID) and
// places or extends its exponential backoff cooldown.
//
// Concurrent failures while an active cooldown has not yet expired do not escalate
// the backoff ladder so simultaneous sticky failures during a brief glitch cannot
// jump straight to maxCooldown.
func (t *WeightAdaptiveCooldownTracker) RecordFailure(
	ctx context.Context,
	channelID int,
	modelID string,
	wasProbe bool,
	retryAfter time.Duration,
) {
	if t == nil || channelID == 0 || modelID == "" {
		return
	}

	now := t.currentTime()
	entry := t.getOrCreateEntry(channelID, modelID, now)

	entry.mu.Lock()
	if wasProbe {
		atomic.StoreInt32(&entry.probingInProgress, 0)
	}

	t.resetIfTTLExpiredLocked(entry, now)

	var appliedDuration time.Duration

	switch {
	case entry.failureCount == 0:
		entry.failureCount = 1
		appliedDuration = max(t.backoffDuration(entry.failureCount), retryAfter)
		entry.cooldownUntil = now.Add(appliedDuration)
	case wasProbe || !now.Before(entry.cooldownUntil):
		entry.failureCount++
		appliedDuration = max(t.backoffDuration(entry.failureCount), retryAfter)
		entry.cooldownUntil = now.Add(appliedDuration)
	default:
		// Still inside an active cooldown: avoid escalating backoff for concurrent
		// failures, but still honor a longer explicit Retry-After header.
		if retryAfter > 0 {
			candidateUntil := now.Add(retryAfter)
			if candidateUntil.After(entry.cooldownUntil) {
				entry.cooldownUntil = candidateUntil
				appliedDuration = retryAfter
			}
		}
	}

	entry.lastFailureAt = now
	entry.lastTouchedAt = now
	cooldownCount := entry.failureCount
	cooldownUntil := entry.cooldownUntil
	entry.mu.Unlock()

	if appliedDuration > 0 {
		log.Warn(ctx, "weight-adaptive channel model entered cooldown",
			log.Int("channel_id", channelID),
			log.String("model_id", modelID),
			log.Int("cooldown_count", cooldownCount),
			log.Bool("was_probe", wasProbe),
			log.Duration("cooldown_duration", appliedDuration),
			log.Time("cooldown_until", cooldownUntil),
		)
	}
}

func (t *WeightAdaptiveCooldownTracker) backoffDuration(count int) time.Duration {
	if count <= 1 {
		return t.baseCooldown
	}

	shift := min(count-1, 10)
	d := t.baseCooldown << shift
	if d <= 0 || d > t.maxCooldown {
		return t.maxCooldown
	}

	return d
}

func (t *WeightAdaptiveCooldownTracker) resetIfTTLExpiredLocked(entry *weightAdaptiveCooldownEntry, now time.Time) bool {
	if entry.failureCount == 0 || entry.lastFailureAt.IsZero() {
		return false
	}

	if now.Sub(entry.lastFailureAt) <= t.failureStatsTTL {
		return false
	}

	entry.failureCount = 0
	entry.lastFailureAt = time.Time{}
	entry.cooldownUntil = time.Time{}
	atomic.StoreInt32(&entry.probingInProgress, 0)

	return true
}

func withWeightAdaptiveCooldown(
	outbound *PersistentOutboundTransformer,
	tracker *WeightAdaptiveCooldownTracker,
) pipeline.Middleware {
	return &weightAdaptiveCooldownMiddleware{
		outbound:           outbound,
		tracker:            tracker,
		lastCandidateIndex: -1,
	}
}

type weightAdaptivePendingAttempt struct {
	channelID  int
	modelID    string
	hasError   bool
	retryAfter time.Duration
	wasProbe   bool
}

type weightAdaptiveCooldownMiddleware struct {
	pipeline.DummyMiddleware

	outbound *PersistentOutboundTransformer
	tracker  *WeightAdaptiveCooldownTracker

	pending               weightAdaptivePendingAttempt
	activeStream          *weightAdaptiveStream
	lastCandidateIndex    int
	sameCandidateRetries  int
	candidateStartAttempt int
}

func (m *weightAdaptiveCooldownMiddleware) Name() string {
	return "weight-adaptive-cooldown"
}

func (m *weightAdaptiveCooldownMiddleware) shouldTrack() bool {
	return m.outbound != nil &&
		m.outbound.state != nil &&
		m.outbound.state.RoutingPolicy.LoadBalancerStrategy == biz.LoadBalancerStrategyWeightAdaptive &&
		m.tracker != nil
}

func (m *weightAdaptiveCooldownMiddleware) canSwitchChannel() bool {
	if m.outbound == nil || m.outbound.state == nil || !m.outbound.HasMoreChannels() {
		return false
	}

	retryPolicy := m.outbound.state.settings().RetryPolicy
	if !retryPolicy.Enabled || retryPolicy.MaxChannelRetries <= 0 {
		return false
	}

	return m.outbound.state.CurrentCandidateIndex < retryPolicy.MaxChannelRetries
}

func (m *weightAdaptiveCooldownMiddleware) canSwitchModel() bool {
	if m.outbound == nil || m.outbound.state == nil || m.outbound.state.CurrentCandidate == nil {
		return false
	}
	if m.outbound.state.CurrentModelIndex+1 >= len(m.outbound.state.CurrentCandidate.Models) {
		return false
	}

	retryPolicy := m.outbound.state.settings().RetryPolicy
	if !retryPolicy.Enabled {
		return false
	}

	limit := m.outbound.SameChannelRetryLimit(retryPolicy.MaxSingleChannelRetries)
	if limit <= 0 {
		return false
	}

	retriesUsed := m.sameCandidateRetries
	if attemptDelta := m.outbound.state.OutboundAttempt - m.candidateStartAttempt; attemptDelta > retriesUsed {
		retriesUsed = attemptDelta
	}
	if m.outbound.state.CurrentModelIndex > retriesUsed {
		retriesUsed = m.outbound.state.CurrentModelIndex
	}

	return retriesUsed < limit
}

func (m *weightAdaptiveCooldownMiddleware) emptyResponseDetectionEnabled() bool {
	if m.outbound == nil || m.outbound.state == nil {
		return false
	}

	retryPolicy := m.outbound.state.settings().RetryPolicy

	return retryPolicy.Enabled && retryPolicy.EmptyResponseDetection
}

func hasStatefulResponsesContinuation(state *PersistenceState) bool {
	if state == nil || state.ResponsesContinuation == nil {
		return false
	}

	c := state.ResponsesContinuation

	return c.previous != "" && !c.complete
}

func (m *weightAdaptiveCooldownMiddleware) reclaimActiveStream() {
	ws := m.activeStream
	if ws == nil {
		return
	}

	ws.reclaimed = true
	m.activeStream = nil
	if m.pending.channelID == 0 && ws.channelID != 0 {
		m.pending = weightAdaptivePendingAttempt{
			channelID: ws.channelID,
			modelID:   ws.modelID,
			wasProbe:  ws.wasProbe,
		}
	} else if ws.wasProbe {
		m.pending.wasProbe = true
	}
	ws.wasProbe = false
}

func (m *weightAdaptiveCooldownMiddleware) releaseProbeLease() {
	m.reclaimActiveStream()
	if !m.pending.wasProbe || m.tracker == nil {
		return
	}

	m.tracker.EndProbe(m.pending.channelID, m.pending.modelID)
	m.pending.wasProbe = false
}

func (m *weightAdaptiveCooldownMiddleware) commitPendingFailure(ctx context.Context) {
	m.reclaimActiveStream()
	if m.pending.channelID == 0 || m.tracker == nil {
		m.pending = weightAdaptivePendingAttempt{}
		return
	}

	if m.pending.hasError {
		m.tracker.RecordFailure(
			ctx,
			m.pending.channelID,
			m.pending.modelID,
			m.pending.wasProbe,
			m.pending.retryAfter,
		)
	} else if m.pending.wasProbe {
		m.tracker.EndProbe(m.pending.channelID, m.pending.modelID)
	}

	m.pending = weightAdaptivePendingAttempt{}
}

func (m *weightAdaptiveCooldownMiddleware) commitSuccess(ctx context.Context) {
	if m.activeStream != nil {
		ws := m.activeStream
		ws.recorded = true
		ws.wasProbe = false
		ws.reclaimed = true
		m.activeStream = nil
		m.pending = weightAdaptivePendingAttempt{}
		m.tracker.RecordSuccess(ctx, ws.channelID, ws.modelID)
		return
	}

	if m.pending.channelID != 0 {
		channelID := m.pending.channelID
		modelID := m.pending.modelID
		m.pending = weightAdaptivePendingAttempt{}
		m.tracker.RecordSuccess(ctx, channelID, modelID)
		return
	}

	channel := m.outbound.GetCurrentChannel()
	modelID := weightAdaptiveCurrentModelID(m.outbound)
	if channel != nil && modelID != "" {
		m.tracker.RecordSuccess(ctx, channel.ID, modelID)
	}
}

func (m *weightAdaptiveCooldownMiddleware) OnOutboundRawRequest(
	ctx context.Context,
	request *httpclient.Request,
) (*httpclient.Request, error) {
	if !m.shouldTrack() {
		return request, nil
	}

	m.reclaimActiveStream()

	candidateIndex := m.outbound.state.CurrentCandidateIndex
	if m.lastCandidateIndex != candidateIndex {
		m.lastCandidateIndex = candidateIndex
		m.sameCandidateRetries = 0
		m.candidateStartAttempt = m.outbound.state.OutboundAttempt
	} else {
		m.sameCandidateRetries++
	}

	channel := m.outbound.GetCurrentChannel()
	modelID := weightAdaptiveCurrentModelID(m.outbound)
	if channel == nil || modelID == "" {
		return request, nil
	}

	// Same-(channel, actualModel) retry: keep existing pending error/probe state until
	// this model either succeeds or is left behind by model switch / NextChannel / OnProcessEnd.
	if m.pending.channelID == channel.ID && m.pending.modelID == modelID {
		return request, nil
	}

	// Leaving a previous (channel, model) pair (model switch or NextChannel happened):
	// commit its cooldown now before starting the next target.
	if m.pending.channelID != 0 {
		m.commitPendingFailure(ctx)
	}

	wasProbe := false
	preserveOriginAffinity := (m.outbound.state.CurrentCandidate != nil && m.outbound.state.CurrentCandidate.TraceSticky) ||
		hasStatefulResponsesContinuation(m.outbound.state)
	// Sticky sessions and stateful Responses API continuations preserve existing
	// origin affinity without claiming or skipping on single-flight recovery probes.
	if !preserveOriginAffinity {
		acquired, skip := m.tracker.TryBeginProbe(channel.ID, modelID)
		if skip {
			if m.canSwitchModel() {
				log.Debug(ctx, "skipping model by weight-adaptive probe lock: another probe in progress",
					log.Int("channel_id", channel.ID),
					log.String("model_id", modelID),
				)

				return nil, errSkipModelByWeightAdaptiveProbe
			}
			if m.canSwitchChannel() {
				log.Debug(ctx, "skipping candidate by weight-adaptive probe lock: another probe in progress",
					log.Int("channel_id", channel.ID),
					log.String("model_id", modelID),
				)

				return nil, errSkipCandidateByWeightAdaptiveProbe
			}
		}
		wasProbe = acquired
	}

	m.pending = weightAdaptivePendingAttempt{
		channelID: channel.ID,
		modelID:   modelID,
		wasProbe:  wasProbe,
	}

	return request, nil
}

func (m *weightAdaptiveCooldownMiddleware) OnOutboundLlmResponse(
	ctx context.Context,
	response *llm.Response,
) (*llm.Response, error) {
	if !m.shouldTrack() {
		return response, nil
	}

	// OnOutboundLlmResponse runs before emptyResponseDetection in notStream and
	// autoStreamFromNonStream. Defer RecordSuccess when empty detection may still
	// reject this response, so backoff count and probe ownership remain intact.
	if m.emptyResponseDetectionEnabled() && !hasWeightAdaptiveContent(response) {
		return response, nil
	}

	m.commitSuccess(ctx)

	return response, nil
}

func (m *weightAdaptiveCooldownMiddleware) OnInboundRawResponse(
	ctx context.Context,
	response *httpclient.Response,
) (*httpclient.Response, error) {
	if !m.shouldTrack() {
		return response, nil
	}

	// Finalize success for autoAggregateStream (which never calls OnOutboundLlmResponse)
	// and for any non-streaming response whose success was deferred in OnOutboundLlmResponse.
	if m.activeStream != nil || (m.pending.channelID != 0 && !m.pending.hasError) {
		m.commitSuccess(ctx)
	}

	return response, nil
}

func (m *weightAdaptiveCooldownMiddleware) OnInboundRawStream(
	ctx context.Context,
	stream streams.Stream[*httpclient.StreamEvent],
) (streams.Stream[*httpclient.StreamEvent], error) {
	if !m.shouldTrack() {
		return stream, nil
	}

	// Finalize success for autoStreamFromNonStream if OnOutboundLlmResponse deferred it.
	if m.activeStream == nil && m.pending.channelID != 0 && !m.pending.hasError {
		m.commitSuccess(ctx)
	}

	return stream, nil
}

func (m *weightAdaptiveCooldownMiddleware) OnOutboundRawError(ctx context.Context, err error) {
	if !m.shouldTrack() {
		return
	}

	m.reclaimActiveStream()

	// If PrepareForRetry/NextChannel already moved to a new (channel, model) target
	// and an earlier OnOutboundRawRequest middleware failed before our OnOutboundRawRequest
	// ran, settle the previous target first so its probe lease or error state is not
	// overwritten or prematurely released by the new target's error.
	if m.pending.channelID != 0 {
		curChannel := m.outbound.GetCurrentChannel()
		curModelID := weightAdaptiveCurrentModelID(m.outbound)
		if curChannel != nil && (curChannel.ID != m.pending.channelID || (curModelID != "" && curModelID != m.pending.modelID)) {
			m.commitPendingFailure(ctx)
		}
	}

	if isLocalAdmissionError(err) || errors.Is(err, errSkipCandidateByWeightAdaptiveProbe) {
		m.releaseProbeLease()
		return
	}

	if errors.Is(err, context.Canceled) {
		m.releaseProbeLease()
		m.pending = weightAdaptivePendingAttempt{}
		return
	}

	if m.pending.channelID == 0 {
		channel := m.outbound.GetCurrentChannel()
		modelID := weightAdaptiveCurrentModelID(m.outbound)
		if channel == nil || modelID == "" {
			return
		}
		m.pending = weightAdaptivePendingAttempt{
			channelID: channel.ID,
			modelID:   modelID,
		}
	}

	m.pending.hasError = true
	if ExtractStatusCodeFromError(err) == http.StatusTooManyRequests && httpclient.HasRetryAfterHeader(err) {
		if parsed, ok := httpclient.ParseRetryAfter(err); ok && parsed > m.pending.retryAfter {
			m.pending.retryAfter = parsed
		}
	}
}

func (m *weightAdaptiveCooldownMiddleware) OnOutboundLlmStream(
	ctx context.Context,
	stream streams.Stream[*llm.Response],
) (streams.Stream[*llm.Response], error) {
	if !m.shouldTrack() {
		return stream, nil
	}

	channelID := m.pending.channelID
	modelID := m.pending.modelID
	wasProbe := m.pending.wasProbe
	if channelID == 0 {
		if channel := m.outbound.GetCurrentChannel(); channel != nil {
			channelID = channel.ID
		}
		modelID = weightAdaptiveCurrentModelID(m.outbound)
	}

	ws := &weightAdaptiveStream{
		ctx:        ctx,
		stream:     stream,
		state:      m.outbound.state,
		tracker:    m.tracker,
		middleware: m,
		channelID:  channelID,
		modelID:    modelID,
		wasProbe:   wasProbe,
	}
	m.activeStream = ws
	m.pending = weightAdaptivePendingAttempt{}

	return ws, nil
}

func (m *weightAdaptiveCooldownMiddleware) OnProcessEnd() {
	if !m.shouldTrack() {
		return
	}

	// If a live stream is still active when pipeline.Process returns, Process
	// succeeded and is handing the stream off to the caller.
	if m.activeStream != nil {
		ws := m.activeStream
		ws.handedOff = true
		m.activeStream = nil
		m.pending = weightAdaptivePendingAttempt{}
		if ws.sawContent && !ws.recorded {
			m.tracker.RecordSuccess(ws.ctx, ws.channelID, ws.modelID)
			ws.recorded = true
			ws.wasProbe = false
		}
		return
	}

	if m.pending.channelID == 0 {
		return
	}

	m.commitPendingFailure(context.Background())
}

//nolint:containedctx // ctx is used for parent-cancellation detection and structured logging on stream close.
type weightAdaptiveStream struct {
	ctx        context.Context
	stream     streams.Stream[*llm.Response]
	state      *PersistenceState
	tracker    *WeightAdaptiveCooldownTracker
	middleware *weightAdaptiveCooldownMiddleware
	channelID  int
	modelID    string
	wasProbe   bool

	handedOff  bool
	reclaimed  bool
	sawContent bool
	recorded   bool
	closed     bool
}

func (s *weightAdaptiveStream) Next() bool {
	return s.stream.Next()
}

func (s *weightAdaptiveStream) Current() *llm.Response {
	event := s.stream.Current()
	if event == nil || s.tracker == nil || s.recorded {
		return event
	}

	if hasWeightAdaptiveContent(event) {
		s.sawContent = true
		if s.handedOff {
			s.tracker.RecordSuccess(s.ctx, s.channelID, s.modelID)
			s.recorded = true
			s.wasProbe = false
		}
	}

	return event
}

func (s *weightAdaptiveStream) Err() error {
	return s.stream.Err()
}

func (s *weightAdaptiveStream) Close() error {
	if !s.closed {
		s.closed = true
		switch {
		case s.reclaimed || s.recorded:
			// Already handled by middleware handback or earlier success recording.
		case !s.handedOff:
			// Closed inside pipeline.Process (e.g. preReadLlmStream or TransformStream
			// failure): hand probe ownership back to the middleware so retries,
			// NextChannel, or OnProcessEnd settle cooldown/backoff in one place.
			if s.middleware != nil && s.middleware.activeStream == s {
				s.middleware.reclaimActiveStream()
			}
		case s.tracker != nil:
			streamErr := s.stream.Err()
			parentCanceled := errors.Is(s.ctx.Err(), context.Canceled)
			recoveryErr := shared.IsResponsesRecoveryError(streamErr)
			failedStream := (streamErr != nil && !errors.Is(streamErr, io.EOF)) ||
				(s.state != nil && s.state.OutboundStreamTerminal == streamTerminalFailed)
			switch {
			case parentCanceled || recoveryErr:
				if s.wasProbe {
					s.tracker.EndProbe(s.channelID, s.modelID)
					s.wasProbe = false
				}
			case failedStream:
				s.tracker.RecordFailure(s.ctx, s.channelID, s.modelID, s.wasProbe, 0)
				s.recorded = true
				s.wasProbe = false
			default:
				// Handed-off stream finished cleanly without error (covers non-chat
				// protocols such as TTS/STT/Completion even if no delta chunks matched).
				s.tracker.RecordSuccess(s.ctx, s.channelID, s.modelID)
				s.recorded = true
				s.wasProbe = false
			}
		}
	}

	return s.stream.Close()
}

// hasWeightAdaptiveContent mirrors pipeline empty-response content checks across
// chat and non-chat modalities so valid responses and streams are recognized uniformly.
func hasWeightAdaptiveContent(resp *llm.Response) bool {
	if resp == nil || resp == llm.DoneResponse || resp.Object == "[DONE]" {
		return false
	}

	if hasMeaningfulStreamOutput(resp) {
		return true
	}

	if resp.Moderation != nil && len(resp.Moderation.Results) > 0 {
		return true
	}
	if resp.Embedding != nil && len(resp.Embedding.Data) > 0 {
		return true
	}
	if resp.Rerank != nil && len(resp.Rerank.Results) > 0 {
		return true
	}
	if resp.Image != nil && len(resp.Image.Data) > 0 {
		return true
	}
	if resp.Video != nil &&
		(resp.Video.ID != "" || resp.Video.Status != "" || resp.Video.VideoURL != "" || resp.Video.Error != nil) {
		return true
	}
	if resp.Compact != nil && len(resp.Compact.Output) > 0 {
		return true
	}
	if resp.Speech != nil && len(resp.Speech.Audio) > 0 {
		return true
	}
	if resp.Transcription != nil && (resp.Transcription.Text != "" || len(resp.Transcription.Raw) > 0) {
		return true
	}
	if resp.SpeechStreamEvent != nil && resp.SpeechStreamEvent.AudioBase64 != "" {
		return true
	}
	if resp.SpeechAudioChunk != nil && len(resp.SpeechAudioChunk.Audio) > 0 {
		return true
	}
	if resp.TranscriptionStreamEvent != nil &&
		(resp.TranscriptionStreamEvent.Delta != "" || resp.TranscriptionStreamEvent.Text != "" || resp.TranscriptionStreamEvent.Type != "") {
		return true
	}
	if resp.AlphaSearch != nil && len(resp.AlphaSearch.Body) > 0 {
		return true
	}
	if resp.SystemOne != nil && len(resp.SystemOne.Answers) > 0 {
		return true
	}
	if resp.Decisions != nil && len(resp.Decisions.Answers) > 0 {
		return true
	}
	if resp.Completion != nil {
		for _, choice := range resp.Completion.Choices {
			if choice.Text != "" {
				return true
			}
		}
	}

	for _, choice := range resp.Choices {
		if choice.FinishReason != nil && *choice.FinishReason == "content_filter" {
			return true
		}
		if hasWeightAdaptiveMessageContent(choice.Message) || hasWeightAdaptiveMessageContent(choice.Delta) {
			return true
		}
	}

	return false
}

func hasWeightAdaptiveMessageContent(msg *llm.Message) bool {
	if msg == nil {
		return false
	}

	if msg.Content.Content != nil && *msg.Content.Content != "" {
		return true
	}
	if len(msg.Content.MultipleContent) > 0 || len(msg.ToolCalls) > 0 {
		return true
	}
	if msg.ReasoningContent != nil && *msg.ReasoningContent != "" {
		return true
	}
	if msg.Reasoning != nil && *msg.Reasoning != "" {
		return true
	}
	if msg.ReasoningSignature != nil && *msg.ReasoningSignature != "" {
		return true
	}
	if msg.Refusal != "" {
		return true
	}
	if msg.Audio != nil && (msg.Audio.Data != "" || msg.Audio.Transcript != "") {
		return true
	}

	return false
}
