// 职责: 验证指纹检测编排器的纯净请求构造、思维链隔离、达标早停、限流串行重试与错误/取消处理。
// 关联文件:
//   internal/server/orchestrator/fingerprint.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
)

type stubDetector struct{}

func (stubDetector) BuiltAt() string { return "2026-12-19T00:00:00Z" }

func (stubDetector) Analyze(outputs []lmfpd.Output, _ bool) (*lmfpd.Analysis, error) {
	used := 0
	for _, out := range outputs {
		if len(lmfpd.ParseNumbers(out.Text)) >= max(80, (out.ExpectedCount*55+99)/100) {
			used++
		}
	}
	decision := "partial"
	var prob *float64
	if used == 3 {
		decision, prob = "scored", lo.ToPtr(0.95)
	}
	return &lmfpd.Analysis{
		Decision: decision, Prediction: "claude-sonnet-4.5", PredictionName: "Claude Sonnet 4.5",
		Probability: prob, UsedOutputs: used,
	}, nil
}

type fakeStream struct {
	events    []*httpclient.StreamEvent
	index     int
	closed    atomic.Bool
	finalized atomic.Bool
}

func (s *fakeStream) Next() bool {
	if s.closed.Load() || s.index >= len(s.events) {
		return false
	}
	s.index++
	return true
}
func (s *fakeStream) Current() *httpclient.StreamEvent { return s.events[s.index-1] }
func (s *fakeStream) Err() error                       { return nil }
func (s *fakeStream) Close() error                     { s.closed.Store(true); return nil }
func (s *fakeStream) WaitForFinalization()             { s.finalized.Store(true) }

func numSeq(start, n int) string {
	parts := make([]string, n)
	for i := range n {
		parts[i] = strconv.Itoa(start + i%150)
	}
	return strings.Join(parts, " ")
}

func sseChunk(model, content, reasoning, finish string) *httpclient.StreamEvent {
	delta := map[string]any{}
	if content != "" {
		delta["content"] = content
	}
	if reasoning != "" {
		delta["reasoning_content"] = reasoning
	}
	choice := map[string]any{"index": 0, "delta": delta}
	if finish != "" {
		choice["finish_reason"] = finish
	}
	b, _ := json.Marshal(map[string]any{"model": model, "choices": []any{choice}})
	return &httpclient.StreamEvent{Data: b}
}

func TestFingerprintOrchestrator_CleanPayloadReasoningIsolationAndEarlyCap(t *testing.T) {
	var mu sync.Mutex
	var payloads []map[string]any
	var opened []*fakeStream

	orch := NewFingerprintOrchestrator(nil, nil)
	orch.retryBackoff = 5 * time.Millisecond
	orch.loadFn = func(context.Context) (FingerprintDetector, error) { return stubDetector{}, nil }
	orch.challengesFn = func(int) ([]lmfpd.Challenge, error) {
		return []lmfpd.Challenge{
			{ID: "c1", ExpectedCount: 100, Prompt: "p0"},
			{ID: "c2", ExpectedCount: 102, Prompt: "p1"},
			{ID: "c3", ExpectedCount: 104, Prompt: "p2"},
		}, nil
	}
	orch.runnerFn = func(_ context.Context, req *httpclient.Request) (ChatCompletionResult, error) {
		var p map[string]any
		require.NoError(t, json.Unmarshal(req.Body, &p))
		st := &fakeStream{events: []*httpclient.StreamEvent{
			sseChunk("real-m", "", numSeq(210, 120), ""), // reasoning numbers must be ignored
			sseChunk("real-m", "1", "", ""),
			sseChunk("real-m", "2 "+numSeq(5, 115)+" ", "", ""),
			sseChunk("real-m", numSeq(300, 30), "", "stop"), // must not be read after cap
		}}
		mu.Lock()
		payloads = append(payloads, p)
		opened = append(opened, st)
		mu.Unlock()
		return ChatCompletionResult{ChatCompletionStream: st}, nil
	}

	res, err := orch.Detect(context.Background(), FingerprintRequest{Model: "gpt-test", Parallel: 3}, nil)
	require.NoError(t, err)
	require.Empty(t, res.Error)
	require.False(t, res.DistributionWarning)
	require.Equal(t, "scored", res.Analysis.Decision)

	for _, p := range payloads {
		require.NotContains(t, p, "temperature")
		require.NotContains(t, p, "max_tokens")
		require.Len(t, p["messages"], 1)
	}
	for _, st := range opened {
		require.True(t, st.closed.Load())
		require.True(t, st.finalized.Load())
		require.Equal(t, 3, st.index)
	}
	require.Equal(t, 12, lmfpd.ParseNumbers(res.Samples[0].text)[0])
	require.Equal(t, "truncated", res.Samples[0].State)
	require.Equal(t, "real-m", res.Samples[0].ResponseModel)
}

func TestFingerprintOrchestrator_RateLimitSerialRetryAndPermanentError(t *testing.T) {
	t.Run("429 downgrades to serial retry", func(t *testing.T) {
		var attempts [3]atomic.Int32
		var inFlight atomic.Int32
		var retryParallel atomic.Bool

		orch := NewFingerprintOrchestrator(nil, nil)
		orch.retryBackoff = 5 * time.Millisecond
		orch.loadFn = func(context.Context) (FingerprintDetector, error) { return stubDetector{}, nil }
		orch.challengesFn = func(int) ([]lmfpd.Challenge, error) {
			return []lmfpd.Challenge{
				{ID: "c1", ExpectedCount: 100, Prompt: "0"},
				{ID: "c2", ExpectedCount: 101, Prompt: "1"},
				{ID: "c3", ExpectedCount: 102, Prompt: "2"},
			}, nil
		}
		orch.runnerFn = func(_ context.Context, req *httpclient.Request) (ChatCompletionResult, error) {
			var p struct{ Messages []struct{ Content string } }
			require.NoError(t, json.Unmarshal(req.Body, &p))
			idx := int(p.Messages[0].Content[0] - '0')
			cur := attempts[idx].Add(1)
			active := inFlight.Add(1)
			defer inFlight.Add(-1)

			if cur == 1 && idx > 0 {
				return ChatCompletionResult{}, &httpclient.Error{StatusCode: http.StatusTooManyRequests}
			}
			if cur == 2 && active > 1 {
				retryParallel.Store(true)
			}
			body, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{
					"index": 0, "message": map[string]any{"content": numSeq(10, 105)}, "finish_reason": "stop",
				}},
			})
			return ChatCompletionResult{ChatCompletion: &httpclient.Response{StatusCode: 200, Body: body}}, nil
		}

		res, err := orch.Detect(context.Background(), FingerprintRequest{Model: "m", Parallel: 3}, nil)
		require.NoError(t, err)
		require.False(t, retryParallel.Load())
		require.Equal(t, "scored", res.Analysis.Decision)
		require.Equal(t, int32(2), attempts[1].Load())
		require.Equal(t, int32(2), attempts[2].Load())
	})

	t.Run("401 skips retry", func(t *testing.T) {
		var calls atomic.Int32
		orch := NewFingerprintOrchestrator(nil, nil)
		orch.retryBackoff = 5 * time.Millisecond
		orch.loadFn = func(context.Context) (FingerprintDetector, error) { return stubDetector{}, nil }
		orch.runnerFn = func(context.Context, *httpclient.Request) (ChatCompletionResult, error) {
			calls.Add(1)
			return ChatCompletionResult{}, &httpclient.Error{StatusCode: http.StatusUnauthorized}
		}

		res, err := orch.Detect(context.Background(), FingerprintRequest{Model: "m", Parallel: 1}, nil)
		require.NoError(t, err)
		require.Equal(t, int32(3), calls.Load())
		require.NotEmpty(t, res.Error)
		require.Nil(t, res.Analysis)
	})
}
