// 职责: 提供测试场模型指纹检测能力，懒加载 Dubias 检测器、通过内部编排器采样并执行离线指纹评分。
// 关联文件:
//   internal/server/api/playground_fingerprint.go
//   internal/server/api/playground.go
//   internal/server/orchestrator/orchestrator.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   采样请求固定不带 system、temperature 与 max_tokens；并发样本用 contexts.ForkRequest 隔离，关闭流前需等待 FinalizationWaiter。
//   模型网关模式下单轮 3 次采样通过上下文首选渠道锚定到同一上游目标（故障时保留跨渠道回退并在混采时标记告警），避免多渠道混合分布导致指纹失真。

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/samber/lo"
	"github.com/tidwall/gjson"
	"golang.org/x/sync/singleflight"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

const (
	fingerprintChallengeCount = 3
	fingerprintRetryBackoff   = 1500 * time.Millisecond
	fingerprintEmitInterval   = 150 * time.Millisecond
)

var fingerprintNormalFinishes = map[string]bool{"": true, "stop": true, "end_turn": true, "completed": true}

type preferredFingerprintChannelKey struct{}

func withPreferredFingerprintChannelID(ctx context.Context, channelID int) context.Context {
	if channelID <= 0 {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, preferredFingerprintChannelKey{}, channelID)
}

func preferredFingerprintChannelID(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	id, _ := ctx.Value(preferredFingerprintChannelKey{}).(int)
	return id
}

type FingerprintRequest struct {
	Model     string
	ChannelID *objects.GUID
	Parallel  int
}

type FingerprintSample struct {
	Index         int    `json:"index"`
	State         string `json:"state"`
	Count         int    `json:"count"`
	ExpectedCount int    `json:"expected_count"`
	ResponseModel string `json:"response_model,omitempty"`
	ChannelID     int    `json:"channel_id,omitempty"`
	ChannelName   string `json:"channel_name,omitempty"`
	Error         string `json:"error,omitempty"`
	text          string
	numbers       []int
	retryable     bool
	finishReason  string
}

type FingerprintResult struct {
	BuiltAt              string              `json:"built_at"`
	EffectiveParallel    int                 `json:"effective_parallel"`
	Samples              []FingerprintSample `json:"samples"`
	Analysis             *lmfpd.Analysis     `json:"analysis"`
	DistributionWarning  bool                `json:"distribution_warning,omitempty"`
	MixedChannelsWarning bool                `json:"mixed_channels_warning,omitempty"`
	Error                string              `json:"error,omitempty"`
}

// FingerprintDetector is the minimal scoring interface satisfied by *lmfpd.Detector.
type FingerprintDetector interface {
	BuiltAt() string
	Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error)
}

type FingerprintOrchestrator struct {
	channelService *biz.ChannelService
	chat           *ChatCompletionOrchestrator

	mu       sync.RWMutex
	detector FingerprintDetector
	loadSF   singleflight.Group

	// Test hooks.
	loadFn       func(ctx context.Context) (FingerprintDetector, error)
	runnerFn     func(ctx context.Context, req *httpclient.Request) (ChatCompletionResult, error)
	challengesFn func(count int) ([]lmfpd.Challenge, error)
	retryBackoff time.Duration
}

func NewFingerprintOrchestrator(channelService *biz.ChannelService, chat *ChatCompletionOrchestrator) *FingerprintOrchestrator {
	return &FingerprintOrchestrator{
		channelService: channelService,
		chat:           chat,
		challengesFn:   lmfpd.GenerateChallenges,
		retryBackoff:   fingerprintRetryBackoff,
	}
}

func (o *FingerprintOrchestrator) getDetector(ctx context.Context) (FingerprintDetector, error) {
	o.mu.RLock()
	det := o.detector
	o.mu.RUnlock()
	if det != nil {
		return det, nil
	}

	resCh := o.loadSF.DoChan("load", func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if o.loadFn != nil {
			return o.loadFn(loadCtx)
		}
		return lmfpd.Load(loadCtx, lmfpd.LoadOptions{})
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-resCh:
		if res.Err != nil {
			return nil, fmt.Errorf("load fingerprint detector: %w", res.Err)
		}
		loaded, ok := res.Val.(FingerprintDetector)
		if !ok || loaded == nil {
			return nil, errors.New("load fingerprint detector: empty detector")
		}
		o.mu.Lock()
		o.detector = loaded
		o.mu.Unlock()
		return loaded, nil
	}
}

func (o *FingerprintOrchestrator) Detect(
	ctx context.Context,
	req FingerprintRequest,
	onSample func(FingerprintSample),
) (*FingerprintResult, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		return nil, errors.New("model is required")
	}

	detector, err := o.getDetector(ctx)
	if err != nil {
		return nil, err
	}

	parallel := req.Parallel
	if parallel <= 0 || parallel > fingerprintChallengeCount {
		parallel = fingerprintChallengeCount
	}
	useStream := true

	runner := o.runnerFn
	if runner == nil {
		processor := o.chat
		if req.ChannelID != nil {
			if o.channelService != nil {
				ch, chErr := o.channelService.GetChannel(ctx, req.ChannelID.ID)
				if chErr != nil {
					return nil, fmt.Errorf("load channel %d: %w", req.ChannelID.ID, chErr)
				}
				if ch.Settings != nil && ch.Settings.RateLimit != nil && ch.Settings.RateLimit.MaxConcurrent != nil && *ch.Settings.RateLimit.MaxConcurrent > 0 {
					parallel = min(parallel, int(*ch.Settings.RateLimit.MaxConcurrent))
				}
				if ch.Policies.Stream == objects.CapabilityPolicyForbid {
					useStream = false
				}
			}
			processor = processor.WithChannelSelector(NewSpecifiedChannelSelector(o.channelService, *req.ChannelID))
		} else if primaryCh, singleForbid := o.preselectGatewayChannel(ctx, model); primaryCh != nil {
			ctx = withPreferredFingerprintChannelID(ctx, primaryCh.ID)
			if primaryCh.Settings != nil && primaryCh.Settings.RateLimit != nil && primaryCh.Settings.RateLimit.MaxConcurrent != nil && *primaryCh.Settings.RateLimit.MaxConcurrent > 0 {
				parallel = min(parallel, int(*primaryCh.Settings.RateLimit.MaxConcurrent))
			}
			if singleForbid {
				useStream = false
			}
		}
		runner = processor.Process
	}

	challenges, err := o.challengesFn(fingerprintChallengeCount)
	if err != nil {
		return nil, fmt.Errorf("generate challenges: %w", err)
	}

	var emitMu sync.Mutex
	emit := func(s FingerprintSample) {
		if onSample == nil {
			return
		}
		emitMu.Lock()
		defer emitMu.Unlock()
		onSample(s)
	}

	samples := make([]FingerprintSample, len(challenges))
	for i, ch := range challenges {
		samples[i] = FingerprintSample{Index: i, State: "queued", ExpectedCount: ch.ExpectedCount}
		emit(samples[i])
	}

	// Wave 1: run challenges with bounded concurrency.
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, ch := range challenges {
		idx, challenge := i, ch
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Error(ctx, "panic in fingerprint sampler", log.Any("panic", r), log.Int("index", idx))
					samples[idx] = FingerprintSample{Index: idx, State: "failed", ExpectedCount: challenge.ExpectedCount, Error: "internal sampling error"}
					emit(samples[idx])
				}
			}()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				samples[idx] = FingerprintSample{Index: idx, State: "cancelled", ExpectedCount: challenge.ExpectedCount}
				emit(samples[idx])
				return
			}
			defer func() { <-sem }()
			samples[idx] = o.runSample(ctx, runner, model, idx, challenge, useStream, emit)
			emit(samples[idx])
		}()
	}
	wg.Wait()

	// Wave 2: serially retry failed retryable samples (e.g. 429 on single-concurrency channels).
	for i, ch := range challenges {
		if ctx.Err() != nil || samples[i].State != "failed" || !samples[i].retryable {
			continue
		}
		retrying := samples[i]
		retrying.State = "retrying"
		emit(retrying)

		timer := time.NewTimer(o.retryBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			samples[i] = FingerprintSample{Index: i, State: "cancelled", ExpectedCount: ch.ExpectedCount}
			emit(samples[i])
			continue
		case <-timer.C:
		}

		samples[i] = o.runSample(ctx, runner, model, i, ch, useStream, emit)
		emit(samples[i])
	}

	res := &FingerprintResult{
		BuiltAt:           detector.BuiltAt(),
		EffectiveParallel: parallel,
		Samples:           samples,
	}
	if ctx.Err() != nil {
		res.Error = "Cancelled. This round was not scored."
		return res, nil
	}

	outputs := make([]lmfpd.Output, len(samples))
	valid := 0
	validChannels := make(map[int]struct{}, len(samples))
	for i, s := range samples {
		if s.State == "complete" || s.State == "truncated" {
			valid++
			outputs[i] = lmfpd.Output{Text: s.text, ExpectedCount: s.ExpectedCount}
			if s.ChannelID > 0 {
				validChannels[s.ChannelID] = struct{}{}
			}
			if len(s.numbers) > 0 && slices.Min(s.numbers) >= 200 {
				res.DistributionWarning = true
			}
		} else {
			outputs[i] = lmfpd.Output{ExpectedCount: s.ExpectedCount}
		}
	}
	if len(validChannels) > 1 {
		res.MixedChannelsWarning = true
	}
	if valid == 0 {
		res.Error = "No valid samples. This round cannot be scored."
		return res, nil
	}

	analysis, err := detector.Analyze(outputs, false)
	if err != nil {
		res.Error = err.Error()
		return res, nil
	}
	res.Analysis = analysis
	if analysis.Decision == "not_model" || analysis.Decision == "unscorable" {
		res.Error = analysis.Evidence.Reason
	}
	return res, nil
}

// preselectGatewayChannel resolves one initial gateway channel for the detection
// round so all 3 challenges target a consistent upstream distribution while
// keeping remaining candidates available for failover if the primary fails.
func (o *FingerprintOrchestrator) preselectGatewayChannel(ctx context.Context, model string) (primary *biz.Channel, singleForbid bool) {
	if o.chat == nil || o.chat.channelSelector == nil {
		return nil, false
	}

	probeCtx := authz.WithSystemBypass(
		contexts.WithStickyKeySlot(contexts.EnsureContainer(contexts.ForkRequest(ctx))),
		"fingerprint-preselect",
	)
	settings := o.chat.loadRequestSettings(probeCtx)
	probeCtx = withRequestSettings(probeCtx, settings)
	apiKey, _ := contexts.GetAPIKey(probeCtx)

	selector := applyAPIKeyProfileSelectors(o.chat.channelSelector, apiKey)
	selector = WithStreamPolicySelector(selector)
	selector = WithChannelCooldownFilterSelector(selector)

	loadBalancers := map[string]*LoadBalancer{
		biz.LoadBalancerStrategyAdaptive:       o.chat.adaptiveLoadBalancer,
		biz.LoadBalancerStrategyWeightAdaptive: o.chat.weightAdaptiveLoadBalancer,
		biz.LoadBalancerStrategyFailover:       o.chat.failoverLoadBalancer,
		biz.LoadBalancerStrategyCircuitBreaker: o.chat.circuitBreakerLoadBalancer,
		biz.LoadBalancerStrategyRoundRobin:     o.chat.roundRobinLoadBalancer,
	}
	routingPolicy := deriveRoutingPolicy(&settings.RetryPolicy, apiKey, nil)
	gate := NewQuotaRoutingGate(o.chat.quotaProvider, settings.QuotaRouting)
	lbSelector := WithRoutingPolicyLoadBalancedSelector(
		selector,
		loadBalancers,
		&settings.RetryPolicy,
		o.chat.RequestService,
		apiKey,
		&routingPolicy,
		gate,
	)
	lbSelector.disableFallbackSticky = true

	probeReq := &llm.Request{
		Model:       model,
		APIFormat:   llm.APIFormatOpenAIChatCompletion,
		RequestType: llm.RequestTypeChat,
		Stream:      lo.ToPtr(true),
	}
	candidates, err := lbSelector.Select(probeCtx, probeReq)
	if err != nil || len(candidates) == 0 || candidates[0] == nil || candidates[0].Channel == nil {
		return nil, false
	}

	ch := candidates[0].Channel
	return ch, len(candidates) == 1 && ch.Policies.Stream == objects.CapabilityPolicyForbid
}

func (o *FingerprintOrchestrator) attachSampleChannel(ctx context.Context, sample *FingerprintSample, channelID int) {
	if sample == nil || channelID <= 0 {
		return
	}
	sample.ChannelID = channelID
	if o.channelService != nil {
		if ch, err := o.channelService.GetChannel(ctx, channelID); err == nil && ch != nil {
			sample.ChannelName = ch.Name
		}
	}
}

func (o *FingerprintOrchestrator) runSample(
	ctx context.Context,
	runner func(context.Context, *httpclient.Request) (ChatCompletionResult, error),
	model string,
	index int,
	ch lmfpd.Challenge,
	useStream bool,
	emit func(FingerprintSample),
) FingerprintSample {
	sample := FingerprintSample{Index: index, State: "waiting", ExpectedCount: ch.ExpectedCount}
	emit(sample)

	body, _ := json.Marshal(map[string]any{
		"model":    model,
		"messages": []map[string]any{{"role": "user", "content": ch.Prompt}},
		"stream":   useStream,
	})

	resp, err := runner(contexts.ForkRequest(ctx), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    body,
	})
	if err != nil {
		if ctx.Err() != nil {
			sample.State = "cancelled"
			return sample
		}
		sample.State = "failed"
		sample.Error = formatFingerprintErr(err)
		sample.retryable = isFingerprintRetryable(err)
		return sample
	}

	if resp.Route.ChannelID > 0 {
		o.attachSampleChannel(ctx, &sample, resp.Route.ChannelID)
	}

	if resp.ChatCompletionStream != nil {
		return consumeFingerprintStream(ctx, resp.ChatCompletionStream, sample, emit)
	}
	if resp.ChatCompletion != nil {
		return consumeFingerprintJSON(resp.ChatCompletion.Body, sample)
	}
	sample.State, sample.Error, sample.retryable = "failed", "Empty response from upstream.", true
	return sample
}

func consumeFingerprintStream(
	ctx context.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	sample FingerprintSample,
	emit func(FingerprintSample),
) FingerprintSample {
	defer func() {
		_ = stream.Close()
		if waiter, ok := stream.(streams.FinalizationWaiter); ok {
			waiter.WaitForFinalization()
		}
	}()

	expectedChoices := 0
	if exp, ok := stream.(interface{ ExpectedStreamChoices() int }); ok {
		expectedChoices = exp.ExpectedStreamChoices()
	}
	tracker := NewStreamTerminalTracker(expectedChoices)
	terminalSeen, capped := false, false

	var raw strings.Builder
	var lastEmit time.Time
	parser := newFingerprintStreamNumberScanner(sample.ExpectedCount)

	for stream.Next() {
		if ctx.Err() != nil {
			sample.State = "cancelled"
			return sample
		}
		ev := stream.Current()
		if ev == nil {
			continue
		}
		if sample.State == "waiting" && len(ev.Data) > 0 {
			sample.State = "streaming"
			lastEmit = time.Now()
			emit(sample)
		}
		if !terminalSeen && tracker.Observe(ev) {
			terminalSeen = true
		}
		data := strings.TrimSpace(string(ev.Data))
		if data == "" || data == "[DONE]" {
			continue
		}

		var chunk llm.Response
		if json.Unmarshal(ev.Data, &chunk) != nil {
			continue
		}
		if chunk.Model != "" {
			sample.ResponseModel = chunk.Model
		}
		choice := primaryChoice(chunk.Choices)
		if choice == nil {
			continue
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			sample.finishReason = *choice.FinishReason
			if sample.finishReason == "content_filter" || sample.finishReason == "refusal" {
				sample.State, sample.Error = "failed", "The model refused the request."
				return sample
			}
		}
		if choice.Delta == nil {
			continue
		}
		if choice.Delta.Refusal != "" {
			sample.State, sample.Error = "failed", "The model refused the request."
			return sample
		}
		delta := contentText(choice.Delta.Content)
		if delta == "" {
			continue
		}

		raw.WriteString(delta)
		// Only advance over committed prefix bytes (excluding trailing digits that may belong
		// to a split token such as "1" + "2 "), avoiding per-chunk regex copies and O(N^2) reparses.
		committed := trimTrailingASCIIDigits(raw.String())
		count := parser.advance(committed)
		sample.Count = count
		if count >= sample.ExpectedCount {
			nums := lmfpd.ParseNumbers(committed)
			sample.Count = len(nums)
			if len(nums) >= sample.ExpectedCount {
				capped = true
				sample.numbers = nums[:sample.ExpectedCount]
				sample.Count = sample.ExpectedCount
				sample.text = joinInts(sample.numbers)
				sample.State = "truncated"
				break
			}
		}
		if time.Since(lastEmit) >= fingerprintEmitInterval {
			lastEmit = time.Now()
			emit(sample)
		}
	}

	if terminalSeen {
		if ack, ok := stream.(streams.DeliveryAcknowledger); ok {
			ack.AcknowledgeDelivery()
		}
	}
	if ctx.Err() != nil {
		sample.State = "cancelled"
		return sample
	}
	if capped {
		return sample
	}
	if err := stream.Err(); err != nil {
		sample.State, sample.Error, sample.retryable = "failed", formatFingerprintErr(err), isFingerprintRetryable(err)
		return sample
	}
	return finalizeSample(sample, raw.String())
}

func consumeFingerprintJSON(body []byte, sample FingerprintSample) FingerprintSample {
	var resp llm.Response
	if json.Unmarshal(body, &resp) != nil {
		sample.State, sample.Error, sample.retryable = "failed", "Invalid JSON response.", true
		return sample
	}
	if resp.Model != "" {
		sample.ResponseModel = resp.Model
	}
	choice := primaryChoice(resp.Choices)
	if choice == nil || choice.Message == nil {
		sample.State, sample.Error, sample.retryable = "failed", "Empty completion choice.", true
		return sample
	}
	if choice.FinishReason != nil {
		sample.finishReason = *choice.FinishReason
	}
	if sample.finishReason == "content_filter" || sample.finishReason == "refusal" || choice.Message.Refusal != "" {
		sample.State, sample.Error = "failed", "The model refused the request."
		return sample
	}
	return finalizeSample(sample, contentText(choice.Message.Content))
}

func finalizeSample(sample FingerprintSample, raw string) FingerprintSample {
	nums := lmfpd.ParseNumbers(raw)
	if len(nums) >= sample.ExpectedCount {
		sample.numbers = nums[:sample.ExpectedCount]
		sample.Count = sample.ExpectedCount
		sample.text = joinInts(sample.numbers)
		if len(nums) > sample.ExpectedCount || !fingerprintNormalFinishes[sample.finishReason] {
			sample.State = "truncated"
		} else {
			sample.State = "complete"
		}
		return sample
	}

	sample.Count = len(nums)
	if !fingerprintNormalFinishes[sample.finishReason] {
		sample.State = "failed"
		sample.Error = fmt.Sprintf("Response ended early (%s) with %d/%d numbers.", sample.finishReason, len(nums), sample.ExpectedCount)
		sample.retryable = sample.finishReason != "length"
		return sample
	}
	minReq := max(80, (sample.ExpectedCount*55+99)/100)
	if len(nums) < minReq {
		sample.State = "failed"
		sample.Error = fmt.Sprintf("Only %d/%d valid numbers parsed (min %d).", len(nums), sample.ExpectedCount, minReq)
		sample.retryable = true
		return sample
	}
	sample.State, sample.numbers, sample.text = "complete", nums, joinInts(nums)
	return sample
}

func primaryChoice(choices []llm.Choice) *llm.Choice {
	for i := range choices {
		if choices[i].Index == 0 {
			return &choices[i]
		}
	}
	if len(choices) > 0 {
		return &choices[0]
	}
	return nil
}

func contentText(c llm.MessageContent) string {
	if c.Content != nil {
		return *c.Content
	}
	var b strings.Builder
	for _, p := range c.MultipleContent {
		if p.Type == "text" && p.Text != nil {
			b.WriteString(*p.Text)
		}
	}
	return b.String()
}

func joinInts(nums []int) string {
	var b strings.Builder
	b.Grow(len(nums) * 4)
	for i, n := range nums {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strconv.Itoa(n))
	}
	return b.String()
}

func isFingerprintASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func trimTrailingASCIIDigits(s string) string {
	end := len(s)
	for end > 0 && isFingerprintASCIIDigit(s[end-1]) {
		end--
	}
	return s[:end]
}

func parseFingerprintNumberRange(digits string) (int, bool) {
	digits = strings.TrimLeft(digits, "0")
	if digits == "" || len(digits) > 3 {
		return 0, false
	}
	v, _ := strconv.Atoi(digits)
	return v, v >= 1 && v <= 355
}

func containsUnicodeLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// fingerprintStreamNumberScanner incrementally tracks the longest valid 1..355
// number run across committed stream text in O(N) total time without regex allocations.
type fingerprintStreamNumberScanner struct {
	bestLen     int
	currentLen  int
	previousEnd int
	scannedTo   int
}

func newFingerprintStreamNumberScanner(_ int) fingerprintStreamNumberScanner {
	return fingerprintStreamNumberScanner{}
}

func (p *fingerprintStreamNumberScanner) advance(committed string) int {
	for i := p.scannedTo; i < len(committed); {
		if !isFingerprintASCIIDigit(committed[i]) {
			i++
			continue
		}
		start := i
		for i < len(committed) && isFingerprintASCIIDigit(committed[i]) {
			i++
		}
		if p.currentLen > 0 && containsUnicodeLetter(committed[p.previousEnd:start]) {
			if p.currentLen > p.bestLen {
				p.bestLen = p.currentLen
			}
			p.currentLen = 0
		}
		if _, ok := parseFingerprintNumberRange(committed[start:i]); ok {
			p.currentLen++
		}
		p.previousEnd = i
	}
	p.scannedTo = len(committed)
	return max(p.bestLen, p.currentLen)
}

func isFingerprintRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if isChannelQueueError(err) || isLocalRPMExhaustedError(err) {
		return true
	}
	status := 0
	if httpErr, ok := xerrors.As[*httpclient.Error](err); ok && httpErr != nil {
		status = httpErr.StatusCode
	} else if llmErr, ok := xerrors.As[*llm.ResponseError](err); ok && llmErr != nil {
		status = llmErr.StatusCode
	} else {
		return true
	}
	return status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || status == 529 || (status >= 500 && status < 600)
}

func formatFingerprintErr(err error) string {
	if httpErr, ok := xerrors.As[*httpclient.Error](err); ok && httpErr != nil {
		if msg := gjson.GetBytes(httpErr.Body, "error.message").String(); msg != "" {
			return fmt.Sprintf("%d %s", httpErr.StatusCode, msg)
		}
		if msg := gjson.GetBytes(httpErr.Body, "message").String(); msg != "" {
			return fmt.Sprintf("%d %s", httpErr.StatusCode, msg)
		}
		return fmt.Sprintf("%d %s", httpErr.StatusCode, http.StatusText(httpErr.StatusCode))
	}
	if llmErr, ok := xerrors.As[*llm.ResponseError](err); ok && llmErr != nil && llmErr.Detail.Message != "" {
		return fmt.Sprintf("%d %s", llmErr.StatusCode, llmErr.Detail.Message)
	}
	return err.Error()
}
