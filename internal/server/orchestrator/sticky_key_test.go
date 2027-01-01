// 职责: 验证无显式 Trace/Thread 的降级粘性键推导、多轮会话粘性、混模型兜底与同权重随机打散。
// 关联文件:
//   internal/server/orchestrator/sticky_key.go
//   internal/server/orchestrator/candidates.go
//   internal/server/orchestrator/load_balancer.go
//   internal/server/biz/request.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func newStickyOrchestratorTestRequestService(t *testing.T) (context.Context, *ent.Client, *biz.RequestService) {
	t.Helper()

	client := enttest.NewEntClient(t, "sqlite3", "file:orch_sticky_"+time.Now().Format("20060102150405.000000000")+"?mode=memory&_fk=1")
	t.Cleanup(func() { client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	systemService := biz.NewSystemService(biz.SystemServiceParams{
		CacheConfig: cacheConfig,
		Ent:         client,
	})
	channelService := biz.NewChannelServiceForTest(client)
	usageLogService := biz.NewUsageLogService(client, systemService, channelService)
	dataStorageService := biz.NewDataStorageService(biz.DataStorageServiceParams{
		SystemService: systemService,
		CacheConfig:   cacheConfig,
		Client:        client,
	})

	return ctx, client, biz.NewRequestService(client, cacheConfig, systemService, usageLogService, dataStorageService, biz.NewLiveStreamRegistry())
}

func TestDeriveRequestStickyKey(t *testing.T) {
	baseCtx := contexts.WithAPIKey(contexts.WithProjectID(context.Background(), 7), &ent.APIKey{ID: 48})

	turn1 := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("You are a coding assistant.")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Fix the routing bug")}},
		},
	}

	turn2 := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("You are a coding assistant.")}},
			{Role: "user", Content: llm.MessageContent{
				MultipleContent: []llm.MessageContentPart{{
					Type:         "text",
					Text:         lo.ToPtr("Fix the routing bug"),
					CacheControl: &llm.CacheControl{Type: "ephemeral"},
				}},
			}},
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("Checking now.")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Also check equal weights")}},
		},
	}

	key1 := deriveRequestStickyKey(baseCtx, turn1)
	key2 := deriveRequestStickyKey(baseCtx, turn2)
	require.NotEmpty(t, key1)
	require.Equal(t, key1, key2, "multi-turn continuation and cache_control multipart text must keep identical sticky key")

	differentConversation := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("You are a coding assistant.")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Start another task")}},
		},
	}
	require.NotEqual(t, key1, deriveRequestStickyKey(baseCtx, differentConversation))

	differentModel := *turn1
	differentModel.Model = "trash"
	require.NotEqual(t, key1, deriveRequestStickyKey(baseCtx, &differentModel))

	differentAPIKeyCtx := contexts.WithAPIKey(contexts.WithProjectID(context.Background(), 7), &ent.APIKey{ID: 99})
	require.NotEqual(t, key1, deriveRequestStickyKey(differentAPIKeyCtx, turn1))

	// Explicit prompt_cache_key takes precedence over message prefix.
	withPCK1 := &llm.Request{
		Model:          "deepseek-v4.1-flash",
		PromptCacheKey: lo.ToPtr("sess-abc"),
		Messages:       []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("first")}}},
	}
	withPCK2 := &llm.Request{
		Model:          "deepseek-v4.1-flash",
		PromptCacheKey: lo.ToPtr("sess-abc"),
		Messages:       []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("second")}}},
	}
	pckKey := deriveRequestStickyKey(baseCtx, withPCK1)
	require.NotEmpty(t, pckKey)
	require.Equal(t, pckKey, deriveRequestStickyKey(baseCtx, withPCK2))
	require.NotEqual(t, key1, pckKey)

	// Document FileID/Filename and InputAudio URL/MIMEType must distinguish otherwise-empty payloads.
	docReq1 := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{
				MultipleContent: []llm.MessageContentPart{{
					Type:     "document",
					Document: &llm.DocumentURL{FileID: "file-aaa", Filename: "a.pdf"},
				}},
			},
		}},
	}
	docReq2 := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{
				MultipleContent: []llm.MessageContentPart{{
					Type:     "document",
					Document: &llm.DocumentURL{FileID: "file-bbb", Filename: "b.pdf"},
				}},
			},
		}},
	}
	require.NotEqual(t, deriveRequestStickyKey(baseCtx, docReq1), deriveRequestStickyKey(baseCtx, docReq2))

	audioReq1 := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{
				MultipleContent: []llm.MessageContentPart{{
					Type:       "input_audio",
					InputAudio: &llm.InputAudio{URL: "https://example.com/a.mp3", MIMEType: "audio/mpeg"},
				}},
			},
		}},
	}
	audioReq2 := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{
				MultipleContent: []llm.MessageContentPart{{
					Type:       "input_audio",
					InputAudio: &llm.InputAudio{URL: "https://example.com/b.mp3", MIMEType: "audio/mpeg"},
				}},
			},
		}},
	}
	require.NotEqual(t, deriveRequestStickyKey(baseCtx, audioReq1), deriveRequestStickyKey(baseCtx, audioReq2))

	// Non-chat requests or system-only requests without a user turn produce no sticky key.
	require.Empty(t, deriveRequestStickyKey(baseCtx, &llm.Request{Model: "text-embedding-3-small"}))
	require.Empty(t, deriveRequestStickyKey(baseCtx, &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("Only system")}},
		},
	}))

	// Long system prompts (>4KB) with dynamic trailing environment blocks must keep
	// the same sticky key across turns when the static leading prefix and first user turn match.
	staticSystemPrefix := strings.Repeat("You are an agentic coding assistant. Follow strict rules.\n", 100) // > 5KB
	longTurn1 := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr(staticSystemPrefix + "\n<env>open_files: a.go</env>")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Refactor the scheduler")}},
		},
	}
	longTurn2 := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr(staticSystemPrefix + "\n<env>open_files: a.go, b.go, c.go; time: 12:05:09</env>")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Refactor the scheduler")}},
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("Inspecting scheduler.")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Proceed")}},
		},
	}
	require.Equal(t, deriveRequestStickyKey(baseCtx, longTurn1), deriveRequestStickyKey(baseCtx, longTurn2))

	// Responses continuations with previous_response_id skip message-delta anchor hashing
	// when no explicit prompt_cache_key is present, but still honor explicit prompt_cache_key.
	require.Empty(t, deriveRequestStickyKey(baseCtx, &llm.Request{
		Model:              "gpt-5",
		PreviousResponseID: lo.ToPtr("resp_prev_1"),
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("delta turn")}},
		},
	}))
	require.NotEmpty(t, deriveRequestStickyKey(baseCtx, &llm.Request{
		Model:              "gpt-5",
		PreviousResponseID: lo.ToPtr("resp_prev_1"),
		PromptCacheKey:     lo.ToPtr("sess-explicit"),
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("delta turn")}},
		},
	}))
}

func TestLoadBalancedSelector_ConversationPrefixStickyWithoutTrace(t *testing.T) {
	ctx, client, reqService := newStickyOrchestratorTestRequestService(t)

	proj, err := client.Project.Create().SetName("p1").SetStatus(project.StatusActive).Save(ctx)
	require.NoError(t, err)

	ch259, err := client.Channel.Create().
		SetName("wb2api").
		SetType(channel.TypeOpenai).
		SetBaseURL("https://wb2api.example/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "k1"}).
		SetSupportedModels([]string{"deepseek-v4.1-flash"}).
		SetDefaultTestModel("deepseek-v4.1-flash").
		SetOrderingWeight(14).
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	ch260, err := client.Channel.Create().
		SetName("magpie-raccoon").
		SetType(channel.TypeOpenai).
		SetBaseURL("https://magpie.example/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "k2"}).
		SetSupportedModels([]string{"deepseek-v4.1-flash"}).
		SetDefaultTestModel("deepseek-v4.1-flash").
		SetOrderingWeight(14).
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	ch261, err := client.Channel.Create().
		SetName("autoclaw2api").
		SetType(channel.TypeOpenai).
		SetBaseURL("https://autoclaw.example/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "k3"}).
		SetSupportedModels([]string{"deepseek-v4.1-flash"}).
		SetDefaultTestModel("deepseek-v4.1-flash").
		SetOrderingWeight(15).
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	now := time.Date(2026, 12, 26, 12, 35, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)
	policy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    5,
		LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
		TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
	}

	makeCand := func(c *ent.Channel) *ChannelModelsCandidate {
		return &ChannelModelsCandidate{
			Channel:  &biz.Channel{Channel: c},
			Priority: 0,
			Models:   []biz.ChannelModelEntry{{RequestModel: "deepseek-v4.1-flash", ActualModel: "deepseek-v4.1-flash"}},
		}
	}

	// Simulate autoclaw2api (weight 15) currently in cooldown when Turn 1 arrives.
	tracker.RecordFailure(ctx, ch261.ID, "deepseek-v4.1-flash", false, 0)

	// Turn 1: no Trace/Thread in ctx; weight-adaptive picks one of the healthy equal-weight peers (ch259 or ch260) ahead of cooling ch261.
	turn1Ctx := contexts.WithStickyKeySlot(contexts.WithAPIKey(contexts.WithProjectID(ctx, proj.ID), &ent.APIKey{ID: 48}))
	turn1Req := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("sys prompt")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello turn 1")}},
		},
	}

	selector1 := WithTraceStickyLoadBalancedSelector(
		&staticChannelSelector{candidates: []*ChannelModelsCandidate{makeCand(ch261), makeCand(ch260), makeCand(ch259)}},
		lb,
		policy,
		reqService,
	)
	selected1, err := selector1.Select(turn1Ctx, turn1Req)
	require.NoError(t, err)
	require.Contains(t, []int{ch259.ID, ch260.ID}, selected1[0].Channel.ID)
	require.Equal(t, ch261.ID, selected1[2].Channel.ID, "cooling higher-weight channel must rank last")
	require.False(t, selected1[0].TraceSticky)

	// Persist chosen channel ch260 (no TraceID on request row!).
	dbReq1, err := client.Request.Create().
		SetProjectID(proj.ID).
		SetModelID("deepseek-v4.1-flash").
		SetFormat("openai/chat_completions").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(turn1Ctx)
	require.NoError(t, err)
	reqService.AssignRequestChannel(turn1Ctx, dbReq1, ch260.ID)

	// Advance clock so ch261 (higher weight 15) cooldown expires AND flip input slice order
	// so ch259 precedes ch260 (simulating an unrelated channel reload).
	now = now.Add(7 * time.Minute)

	turn2Req := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("sys prompt")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello turn 1")}},
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("hi there")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("turn 2 follow-up")}},
		},
	}

	selector2 := WithTraceStickyLoadBalancedSelector(
		&staticChannelSelector{candidates: []*ChannelModelsCandidate{makeCand(ch261), makeCand(ch259), makeCand(ch260)}},
		lb,
		policy,
		reqService,
	)
	// Repeated follow-up turns must ALWAYS stay pinned to ch260 despite random equal-weight initial routing.
	var turn2Ctx context.Context
	for range 20 {
		turn2Ctx = contexts.WithStickyKeySlot(contexts.WithAPIKey(contexts.WithProjectID(ctx, proj.ID), &ent.APIKey{ID: 48}))
		selected2, err := selector2.Select(turn2Ctx, turn2Req)
		require.NoError(t, err)
		require.Equal(t, ch260.ID, selected2[0].Channel.ID, "ongoing conversation must stay pinned to ch260 despite reload, random tie-break, and higher-weight cooldown expiry")
		require.True(t, selected2[0].TraceSticky)
	}

	// When Turn 2 is canceled by the client, sticky affinity must remain intact.
	dbReq2, err := client.Request.Create().
		SetProjectID(proj.ID).
		SetModelID("deepseek-v4.1-flash").
		SetFormat("openai/chat_completions").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(turn2Ctx)
	require.NoError(t, err)
	reqService.AssignRequestChannel(turn2Ctx, dbReq2, ch260.ID)
	require.NoError(t, reqService.UpdateRequestStatusFromError(turn2Ctx, dbReq2, context.Canceled, nil))

	selectedAfterCancel, err := selector2.Select(contexts.WithStickyKeySlot(contexts.WithAPIKey(contexts.WithProjectID(ctx, proj.ID), &ent.APIKey{ID: 48})), turn2Req)
	require.NoError(t, err)
	require.Equal(t, ch260.ID, selectedAfterCancel[0].Channel.ID)
	require.True(t, selectedAfterCancel[0].TraceSticky)

	// When a request terminally fails on ch260, sticky affinity is cleared so next turn re-balances.
	require.NoError(t, reqService.UpdateRequestStatusFromError(turn2Ctx, dbReq2, errors.New("upstream 500"), nil))
	selectedAfterFail, err := selector2.Select(contexts.WithStickyKeySlot(contexts.WithAPIKey(contexts.WithProjectID(ctx, proj.ID), &ent.APIKey{ID: 48})), turn2Req)
	require.NoError(t, err)
	require.Equal(t, ch261.ID, selectedAfterFail[0].Channel.ID, "after terminal failure clears sticky, probe-ready higher weight channel wins")
	require.False(t, selectedAfterFail[0].TraceSticky)
}

func TestLoadBalancedSelector_MixedModelTraceFallsBackToModelStickyKey(t *testing.T) {
	ctx, client, reqService := newStickyOrchestratorTestRequestService(t)

	proj, err := client.Project.Create().SetName("p-mixed").SetStatus(project.StatusActive).Save(ctx)
	require.NoError(t, err)
	traceEntity, err := client.Trace.Create().SetProjectID(proj.ID).SetTraceID("shared-trace-1").Save(ctx)
	require.NoError(t, err)

	policy := &biz.RetryPolicy{
		Enabled:              true,
		LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
		TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
	}
	now := time.Date(2026, 12, 26, 12, 40, 0, 0, time.UTC)
	lb := buildWeightAdaptiveTestLB(newWeightAdaptiveTestTracker(&now), nil)

	turnCtx := func() context.Context {
		return contexts.WithStickyKeySlot(contexts.WithTrace(contexts.WithProjectID(ctx, proj.ID), traceEntity))
	}

	mainReq := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("main conversation")}},
		},
	}

	// Turn 1: main model runs on channel 260.
	c1 := turnCtx()
	selMain := WithTraceStickyLoadBalancedSelector(
		&staticChannelSelector{candidates: []*ChannelModelsCandidate{stickyTestCandidate(259, 0), stickyTestCandidate(260, 0)}},
		lb,
		policy,
		reqService,
	)
	_, err = selMain.Select(c1, mainReq)
	require.NoError(t, err)
	reqMain, err := client.Request.Create().
		SetProjectID(proj.ID).
		SetTraceID(traceEntity.ID).
		SetModelID("deepseek-v4.1-flash").
		SetFormat("openai/chat_completions").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(c1)
	require.NoError(t, err)
	reqService.AssignRequestChannel(c1, reqMain, 260)

	// Interleaved auxiliary model in the same trace runs on channel 158, overwriting trace-level previous channel.
	cAux := turnCtx()
	auxReq := &llm.Request{
		Model: "trash",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("generate title")}},
		},
	}
	selAux := WithTraceStickyLoadBalancedSelector(
		&staticChannelSelector{candidates: []*ChannelModelsCandidate{stickyTestCandidate(158, 0)}},
		lb,
		policy,
		reqService,
	)
	_, err = selAux.Select(cAux, auxReq)
	require.NoError(t, err)
	reqAux, err := client.Request.Create().
		SetProjectID(proj.ID).
		SetTraceID(traceEntity.ID).
		SetModelID("trash").
		SetFormat("openai/chat_completions").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(cAux)
	require.NoError(t, err)
	reqService.AssignRequestChannel(cAux, reqAux, 158)

	// Turn 2: main model still recovers channel 260 via model-scoped fallback sticky key.
	c2 := turnCtx()
	selected, err := selMain.Select(c2, mainReq)
	require.NoError(t, err)
	require.Equal(t, 260, selected[0].Channel.ID)
	require.True(t, selected[0].TraceSticky)
}

func TestLoadBalancedSelector_NonWeightAdaptiveSkipsFallbackSticky(t *testing.T) {
	ctx, client, reqService := newStickyOrchestratorTestRequestService(t)

	proj, err := client.Project.Create().SetName("p-non-wa").SetStatus(project.StatusActive).Save(ctx)
	require.NoError(t, err)

	policy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    2,
		LoadBalancerStrategy: biz.LoadBalancerStrategyAdaptive,
		TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
	}
	nonWALB := NewLoadBalancer(nil, nil, NewWeightStrategy())

	req := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("adaptive request")}},
		},
	}

	turnCtx := contexts.WithStickyKeySlot(contexts.WithProjectID(ctx, proj.ID))
	stickyKey := deriveRequestStickyKey(turnCtx, req)
	require.NotEmpty(t, stickyKey)

	// Pre-populate fallback sticky cache with lower-weight channel 2.
	dbReq, err := client.Request.Create().
		SetProjectID(proj.ID).
		SetModelID("deepseek-v4.1-flash").
		SetFormat("openai/chat_completions").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(turnCtx)
	require.NoError(t, err)
	reqService.AssignRequestChannel(contexts.WithStickyKey(ctx, stickyKey), dbReq, 2)

	c1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "high", OrderingWeight: 100}}, Priority: 0}
	c2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "low", OrderingWeight: 10}}, Priority: 0}
	sel := WithTraceStickyLoadBalancedSelector(&staticChannelSelector{candidates: []*ChannelModelsCandidate{c1, c2}}, nonWALB, policy, reqService)

	selected, err := sel.Select(turnCtx, req)
	require.NoError(t, err)
	require.Equal(t, 1, selected[0].Channel.ID, "non-weight-adaptive strategy must not use fallback sticky")
	require.False(t, selected[0].TraceSticky)
	_, hasKey := contexts.GetStickyKey(turnCtx)
	require.False(t, hasKey, "non-weight-adaptive strategy must not set StickyKey on context")
}

func TestWeightAdaptive_EqualWeightRandomInitialAndStrictWeightTiers(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 55, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)

	candidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 240, Name: "doubao", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 259, Name: "wb2api", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 260, Name: "magpie", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 263, Name: "qwen", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 222, Name: "codearts", OrderingWeight: 13}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 100, Name: "low", OrderingWeight: 5}}, Priority: 0},
	}

	equalWeightSet := map[int]bool{240: true, 259: true, 260: true, 263: true}
	topWinners := make(map[int]int, 4)

	for range 200 {
		sorted := lb.SortWithoutTracking(ctx, candidates, "deepseek-v4.1-flash", true, 6)
		require.Len(t, sorted, 6)
		for i := range 4 {
			require.True(t, equalWeightSet[sorted[i].Channel.ID], "top 4 must all be weight-14 peers")
		}
		require.Equal(t, 222, sorted[4].Channel.ID, "weight-13 channel must stay behind all weight-14 peers")
		require.Equal(t, 100, sorted[5].Channel.ID, "weight-5 channel must stay last")
		topWinners[sorted[0].Channel.ID]++
	}

	// All 4 equal-weight peers should be selected across 200 random initial routings (not stuck on smallest ID).
	for id := range equalWeightSet {
		require.Positive(t, topWinners[id], "equal-weight channel %d should win initial routing randomly", id)
	}

	// Multi-priority path must also randomize equal-weight ties within the same priority group
	// while keeping lower priority strictly behind.
	multiPriorityCandidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 240, Name: "doubao", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 259, Name: "wb2api", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 260, Name: "magpie", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 300, Name: "p1-high", OrderingWeight: 99}}, Priority: 1},
	}
	selector := &LoadBalancedSelector{}
	wa := lb.weightAdaptiveStrategy()
	multiWinners := make(map[int]int, 3)
	for range 120 {
		sorted := selector.sortWeightAdaptiveCandidates(ctx, lb, wa, multiPriorityCandidates, &llm.Request{Model: "deepseek-v4.1-flash"}, 4, false)
		require.Len(t, sorted, 4)
		require.Equal(t, 300, sorted[3].Channel.ID, "priority-1 channel must stay behind healthy priority-0 peers")
		multiWinners[sorted[0].Channel.ID]++
	}
	for _, id := range []int{240, 259, 260} {
		require.Positive(t, multiWinners[id], "multi-priority equal-weight peer %d should win initial routing randomly", id)
	}

	// Debug sort path must also keep strict weight tiers while randomizing equal-weight ties.
	debugCtx := EnableDebugMode(ctx, &DebugOptions{Enabled: true})
	debugWinners := make(map[int]int, 4)
	for range 120 {
		sorted := lb.SortWithoutTracking(debugCtx, candidates, "deepseek-v4.1-flash", true, 6)
		require.Len(t, sorted, 6)
		for i := range 4 {
			require.True(t, equalWeightSet[sorted[i].Channel.ID])
		}
		require.Equal(t, 222, sorted[4].Channel.ID)
		require.Equal(t, 100, sorted[5].Channel.ID)
		debugWinners[sorted[0].Channel.ID]++
	}
	for id := range equalWeightSet {
		require.Positive(t, debugWinners[id], "debug path equal-weight channel %d should win randomly", id)
	}
}

func TestWeightAdaptive_CoolingLayerHonorsPriorityBeforeRandomTieBreak(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC)
	tracker := newWeightAdaptiveTestTracker(&now)
	lb := buildWeightAdaptiveTestLB(tracker, nil)
	wa := lb.weightAdaptiveStrategy()
	selector := &LoadBalancedSelector{}

	// Two channels in different priority groups with identical weight (14) and identical
	// cooling score (both simultaneously failed -> same remaining cooldown).
	tracker.RecordFailure(ctx, 259, "deepseek-v4.1-flash", false, 0)
	tracker.RecordFailure(ctx, 260, "deepseek-v4.1-flash", false, 0)

	candidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 260, Name: "p1-cooling", OrderingWeight: 14}}, Priority: 1},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 259, Name: "p0-cooling", OrderingWeight: 14}}, Priority: 0},
	}

	// Across many sorts, priority 0 must ALWAYS rank ahead of priority 1 when composite scores tie.
	for range 100 {
		sorted := selector.sortWeightAdaptiveCandidates(ctx, lb, wa, candidates, &llm.Request{Model: "deepseek-v4.1-flash"}, 2, false)
		require.Len(t, sorted, 2)
		require.Equal(t, 259, sorted[0].Channel.ID, "coolingLayer must preserve lower association priority before random tie-break")
		require.Equal(t, 260, sorted[1].Channel.ID)
	}
}

func TestLoadBalancedSelector_FallbackStickyPreservedUnderQuotaBackpressure(t *testing.T) {
	ctx, client, reqService := newStickyOrchestratorTestRequestService(t)
	proj, err := client.Project.Create().SetName("p-quota-sticky").SetStatus(project.StatusActive).Save(ctx)
	require.NoError(t, err)

	now := time.Date(2026, 12, 26, 13, 5, 0, 0, time.UTC)
	lb := buildWeightAdaptiveTestLB(newWeightAdaptiveTestTracker(&now), nil)
	policy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    2,
		LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
		TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
	}

	req := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("backpressure sticky conversation")}},
		},
	}

	// Seed fallback sticky cache to channel 1 (which is now in quota backpressure sticky-only state).
	seedCtx := contexts.WithStickyKeySlot(contexts.WithProjectID(ctx, proj.ID))
	stickyKey := deriveRequestStickyKey(seedCtx, req)
	require.NotEmpty(t, stickyKey)
	dbReq, err := client.Request.Create().
		SetProjectID(proj.ID).
		SetModelID("deepseek-v4.1-flash").
		SetFormat("openai/chat_completions").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(seedCtx)
	require.NoError(t, err)
	reqService.AssignRequestChannel(contexts.WithStickyKey(ctx, stickyKey), dbReq, 1)

	quotaProvider := &mockQuotaStatusProvider{
		statuses: map[int]*biz.QuotaChannelStatus{
			1: quotaStickyOnlyStatus(),
			2: quotaRoutingStatus("available"),
		},
	}
	gate := NewQuotaRoutingGate(quotaProvider, biz.QuotaRoutingSettings{DefaultMode: objects.QuotaRoutingModeBackpressure})
	effective := EffectiveRoutingPolicy{}
	c1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch1", OrderingWeight: 14}}, Priority: 0}
	c2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch2", OrderingWeight: 14}}, Priority: 0}

	sel := WithRoutingPolicyLoadBalancedSelector(
		&staticChannelSelector{candidates: []*ChannelModelsCandidate{c1, c2}},
		map[string]*LoadBalancer{biz.LoadBalancerStrategyWeightAdaptive: lb},
		policy,
		reqService,
		nil,
		&effective,
		gate,
	)

	turnCtx := contexts.WithStickyKeySlot(contexts.WithProjectID(ctx, proj.ID))
	selected, err := sel.Select(turnCtx, req)
	require.NoError(t, err)
	require.Equal(t, 1, selected[0].Channel.ID, "fallback sticky channel must pass QuotaRoutingGate backpressure sticky-only check")
	require.True(t, selected[0].TraceSticky)
}

func TestLoadBalancedSelector_ResponsesContinuationOriginPinned(t *testing.T) {
	ctx, _, reqService := newStickyOrchestratorTestRequestService(t)
	now := time.Now().UTC()
	lb := buildWeightAdaptiveTestLB(newWeightAdaptiveTestTracker(&now), nil)

	candidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "c1", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "c2", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "c3", OrderingWeight: 14}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 4, Name: "c4", OrderingWeight: 14}}, Priority: 0},
	}

	req := &llm.Request{
		Model:              "gpt-5",
		PreviousResponseID: lo.ToPtr("resp_delta"),
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("delta turn 2")}},
		},
	}

	t.Run("stateful continuation stays pinned to origin even when requiredCount is 1", func(t *testing.T) {
		store := newResponsesSessionStore()
		store.byResponse[responsesSessionKey{scope: "api_key:1:project:1", responseID: "resp_delta"}] = &responsesSessionRecord{
			updatedAt: now,
			complete:  false,
			origin:    shared.ResponsesOrigin{ChannelID: 3, Format: "openai/responses", Model: "gpt-5"},
		}
		policy := &biz.RetryPolicy{
			Enabled:              false, // requiredCount = 1: random equal-weight selection without pin would drop origin 75% of the time.
			LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
			TraceStickyMode:      biz.TraceStickyDisabled,
		}
		for range 50 {
			cont := newResponsesContinuation(store, []byte(`{"previous_response_id":"resp_delta","input":"delta turn 2"}`))
			sel := WithTraceStickyLoadBalancedSelector(&staticChannelSelector{candidates: candidates}, lb, policy, reqService)
			sel.responsesContinuation = cont

			turnCtx := shared.WithSessionScope(contexts.WithStickyKeySlot(ctx), "api_key:1:project:1")
			selected, err := sel.Select(turnCtx, req)
			require.NoError(t, err)
			require.Len(t, selected, 1)
			require.Equal(t, 3, selected[0].Channel.ID, "stateful Responses continuation must always retain origin channel under weight-adaptive")
			require.False(t, selected[0].TraceSticky)
			_, hasKey := contexts.GetStickyKey(turnCtx)
			require.False(t, hasKey)
		}
	})

	t.Run("complete history continuation reuses origin as sticky when enabled without writing delta key", func(t *testing.T) {
		store := newResponsesSessionStore()
		store.byResponse[responsesSessionKey{scope: "api_key:1:project:1", responseID: "resp_complete"}] = &responsesSessionRecord{
			updatedAt: now,
			complete:  true,
			input:     []json.RawMessage{json.RawMessage(`{"role":"user","content":"turn 1"}`)},
			origin:    shared.ResponsesOrigin{ChannelID: 4, Format: "openai/responses", Model: "gpt-5"},
		}
		completeReq := &llm.Request{
			Model:              "gpt-5",
			PreviousResponseID: lo.ToPtr("resp_complete"),
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("turn 2")}},
			},
		}
		policy := &biz.RetryPolicy{
			Enabled:              true,
			MaxChannelRetries:    2,
			LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
			TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
		}
		for range 30 {
			cont := newResponsesContinuation(store, []byte(`{"previous_response_id":"resp_complete","input":"turn 2"}`))
			sel := WithTraceStickyLoadBalancedSelector(&staticChannelSelector{candidates: candidates}, lb, policy, reqService)
			sel.responsesContinuation = cont

			turnCtx := shared.WithSessionScope(contexts.WithStickyKeySlot(ctx), "api_key:1:project:1")
			selected, err := sel.Select(turnCtx, completeReq)
			require.NoError(t, err)
			require.Len(t, selected, 3)
			require.Equal(t, 4, selected[0].Channel.ID)
			require.True(t, selected[0].TraceSticky)
			_, hasKey := contexts.GetStickyKey(turnCtx)
			require.False(t, hasKey, "previous_response_id without prompt_cache_key must not write a delta sticky key")
		}
	})
}

func TestSpecifiedChannelSelector_SkipsFallbackStickyUnderWeightAdaptive(t *testing.T) {
	ctx, client, reqService := newStickyOrchestratorTestRequestService(t)
	channelService := biz.NewChannelServiceForTest(client)

	ch, err := client.Channel.Create().
		SetName("forced-playground-ch").
		SetType(channel.TypeOpenai).
		SetBaseURL("https://forced.example/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "k1"}).
		SetSupportedModels([]string{"deepseek-v4.1-flash"}).
		SetDefaultTestModel("deepseek-v4.1-flash").
		SetOrderingWeight(14).
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	now := time.Date(2026, 12, 26, 13, 15, 0, 0, time.UTC)
	lb := buildWeightAdaptiveTestLB(newWeightAdaptiveTestTracker(&now), nil)

	req := &llm.Request{
		Model: "deepseek-v4.1-flash",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
		},
	}

	// Direct wrapper around SpecifiedChannelSelector must not set fallback StickyKey.
	turnCtx := contexts.WithStickyKeySlot(ctx)
	directSel := WithTraceStickyLoadBalancedSelector(
		NewSpecifiedChannelSelector(channelService, objects.GUID{ID: ch.ID}),
		lb,
		&biz.RetryPolicy{
			Enabled:              true,
			MaxChannelRetries:    1,
			LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
			TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
		},
		reqService,
	)
	selected, err := directSel.Select(turnCtx, req)
	require.NoError(t, err)
	require.Len(t, selected, 1)
	require.Equal(t, ch.ID, selected[0].Channel.ID)
	_, hasKey := contexts.GetStickyKey(turnCtx)
	require.False(t, hasKey, "SpecifiedChannelSelector must not populate fallback StickyKey")

	// Full selectCandidates pipeline wrapping SpecifiedChannelSelector inside decorators must also skip fallback sticky.
	inbound := &PersistentInboundTransformer{
		state: &PersistenceState{
			RequestService:    reqService,
			CandidateSelector: NewSpecifiedChannelSelector(channelService, objects.GUID{ID: ch.ID}),
			LoadBalancers: map[string]*LoadBalancer{
				biz.LoadBalancerStrategyWeightAdaptive: lb,
			},
			Settings: &RequestSettings{
				RetryPolicy: biz.RetryPolicy{
					Enabled:              true,
					MaxChannelRetries:    1,
					LoadBalancerStrategy: biz.LoadBalancerStrategyWeightAdaptive,
					TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
				},
			},
		},
	}
	pipeCtx := contexts.WithStickyKeySlot(ctx)
	_, err = selectCandidates(inbound, nil).OnInboundLlmRequest(pipeCtx, req)
	require.NoError(t, err)
	require.Len(t, inbound.state.ChannelModelsCandidates, 1)
	require.Equal(t, ch.ID, inbound.state.ChannelModelsCandidates[0].Channel.ID)
	_, hasPipeKey := contexts.GetStickyKey(pipeCtx)
	require.False(t, hasPipeKey, "selectCandidates with SpecifiedChannelSelector must not populate fallback StickyKey")
}
