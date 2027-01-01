// 职责: 验证公开状态页混合自动发现模式的去前缀归一、禁止误合并、禁用/公开卡不冲突、零脏名护栏、多跳重定向、配额裁剪与卡晋升无断档回填。
// 关联文件:
//   internal/server/biz/model_probe.go
//   internal/server/biz/model_probe_resolver.go
//   internal/server/biz/system.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
package biz

import (
	"fmt"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
)

func TestNormalizeAutoModelID_DeterministicAndNeverMergesDistinctNames(t *testing.T) {
	assert.Equal(t, "gpt-5.6-sol", NormalizeAutoModelID("gpt-5.6-sol"))
	assert.Equal(t, "gpt-5.6-sol", NormalizeAutoModelID("openai/gpt-5.6-sol"))
	assert.Equal(t, "gpt-5.6-sol", NormalizeAutoModelID("  OpenRouter/OpenAI/GPT-5.6-Sol/  "))
	// Distinct model names MUST stay strictly separate.
	assert.Equal(t, "gpt-5.6", NormalizeAutoModelID("gpt-5.6"))
	assert.NotEqual(t, NormalizeAutoModelID("gpt-5.6"), NormalizeAutoModelID("gpt-5.6-sol"))
	assert.Equal(t, "", NormalizeAutoModelID("   /  "))
}

func TestModelProbe_AutoDiscoveryGuardsCardsAndTypoTraffic(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:     true,
		MaxModels:   10,
		MinRequests: 2,
	}))

	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("primary-ch").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"gpt-5.6-sol", "claude-99-nova", "secret-internal", "public-card-model"}).
		SetDefaultTestModel("gpt-5.6-sol").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	// An enabled model card with publicAvailabilityEnabled=false MUST NEVER be resurrected by auto discovery.
	_, err = client.Model.Create().
		SetDeveloper("openai").
		SetModelID("secret-internal").
		SetType(model.TypeChat).
		SetName("Secret Internal").
		SetIcon("OpenAI").
		SetGroup("openai").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(false)}).
		Save(ctx)
	require.NoError(t, err)

	// An enabled public model card (without explicit route for prefixed alias) MUST NOT generate conflicting auto:<normID> rows.
	publicCard, err := client.Model.Create().
		SetDeveloper("google").
		SetModelID("public-card-model").
		SetType(model.TypeChat).
		SetName("Public Card Model").
		SetIcon("Gemini").
		SetGroup("google").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	endTime := time.Now().UTC().Truncate(5 * time.Minute)
	startTime := endTime.Add(-5 * time.Minute)
	ts := startTime.Add(time.Minute)

	createAPIReq := func(modelID string, status request.Status, channelID int) {
		b := client.Request.Create().
			SetModelID(modelID).
			SetSource(request.SourceAPI).
			SetRequestBody(objects.JSONRawMessage(`{}`)).
			SetStatus(status).
			SetCreatedAt(ts).
			SetUpdatedAt(ts)
		if channelID > 0 {
			b.SetChannelID(channelID)
		}
		_, err := b.Save(ctx)
		require.NoError(t, err)
	}

	// 1. Cross-prefix requests for the same model merge deterministically into auto:gpt-5.6-sol.
	createAPIReq("gpt-5.6-sol", request.StatusCompleted, ch.ID)
	createAPIReq("openai/gpt-5.6-sol", request.StatusCompleted, ch.ID)
	createAPIReq("openrouter/openai/GPT-5.6-Sol", request.StatusFailed, ch.ID)

	// 2. Brand-new Day-0 model configured in channel is still recorded even when failing 100%.
	createAPIReq("claude-99-nova", request.StatusFailed, ch.ID)
	createAPIReq("anthropic/claude-99-nova", request.StatusFailed, ch.ID)

	// 3. Unconfigured failing typo/404 model must NOT be collected or shown.
	createAPIReq("typo-nonexistent-404", request.StatusFailed, 0)
	createAPIReq("typo-nonexistent-404", request.StatusFailed, 0)
	createAPIReq("typo-nonexistent-404", request.StatusFailed, 0)

	// 4. Hidden card traffic (direct or prefixed) must NOT be resurrected as auto.
	createAPIReq("secret-internal", request.StatusCompleted, ch.ID)
	createAPIReq("openai/secret-internal", request.StatusCompleted, ch.ID)

	// 5. Prefixed traffic matching an enabled public card's normalized ID must NOT create a conflicting auto: row.
	createAPIReq("public-card-model", request.StatusCompleted, ch.ID)
	createAPIReq("google/public-card-model", request.StatusCompleted, ch.ID)

	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))

	rows, err := client.ModelProbe.Query().Order(ent.Asc(modelprobe.FieldProbeKey)).All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	assert.Equal(t, "auto:claude-99-nova", rows[0].ProbeKey)
	assert.Equal(t, 2, rows[0].TotalRequestCount)
	assert.Equal(t, 0, rows[0].SuccessRequestCount)
	assert.Equal(t, "auto:gpt-5.6-sol", rows[1].ProbeKey)
	assert.Equal(t, 3, rows[1].TotalRequestCount)
	assert.Equal(t, 2, rows[1].SuccessRequestCount)
	assert.Equal(t, modelCardProbeKey(publicCard.ID), rows[2].ProbeKey)
	assert.Equal(t, 1, rows[2].TotalRequestCount)

	// Public status returns card first, then auto models sorted deterministically (developer -> name -> modelId).
	resp, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, resp.Models, 3)

	assert.Equal(t, "public-card-model", resp.Models[0].ModelID)
	assert.Equal(t, PublicModelSourceCard, resp.Models[0].Source)

	assert.Equal(t, "claude-99-nova", resp.Models[1].ModelID)
	assert.Equal(t, PublicModelSourceAuto, resp.Models[1].Source)
	assert.Equal(t, "claude-99-nova", resp.Models[1].Name)
	assert.Equal(t, "anthropic", resp.Models[1].Developer)
	assert.Equal(t, "Claude", resp.Models[1].Icon)

	assert.Equal(t, "gpt-5.6-sol", resp.Models[2].ModelID)
	assert.Equal(t, PublicModelSourceAuto, resp.Models[2].Source)
	assert.Equal(t, "GPT-5.6 Sol", resp.Models[2].Name)
	assert.Equal(t, "OpenAI", resp.Models[2].Icon)
}

func TestModelProbe_AliasRedirectInstantMergeLosslessUndoAndCardBackfill(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	card, err := client.Model.Create().
		SetDeveloper("anthropic").
		SetModelID("claude-sonnet-4-6").
		SetType(model.TypeChat).
		SetName("Claude Sonnet 4.6").
		SetIcon("Claude").
		SetGroup("anthropic").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	endAligned := time.Now().UTC().Truncate(5 * time.Minute)
	earlierTs := endAligned.Add(-10 * time.Minute).Unix()
	latestTs := endAligned.Unix()

	// Historical auto probe from BEFORE the card existed at earlierTs, plus a boundary auto probe at latestTs
	// where the card ALREADY has a direct probe (backfill must NOT double-count latestTs!).
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:claude-sonnet-4-6").
		SetTotalRequestCount(5).
		SetSuccessRequestCount(5).
		SetTimestamp(earlierTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:claude-sonnet-4-6").
		SetTotalRequestCount(7).
		SetSuccessRequestCount(7).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.ModelProbe.Create().
		SetProbeKey(modelCardProbeKey(card.ID)).
		SetTotalRequestCount(10).
		SetSuccessRequestCount(9).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)

	// Distinct irregular alias auto probe at latestTs (e.g. client used "sonnet-4.6").
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:sonnet-4.6").
		SetTotalRequestCount(4).
		SetSuccessRequestCount(4).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)

	// Excluded auto model.
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:internal-probe").
		SetTotalRequestCount(50).
		SetSuccessRequestCount(50).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)

	// 1. Before redirect: card backfills earlierTs (5) and keeps latestTs (10, NOT 10+7); sonnet-4.6 is separate; internal-probe excluded.
	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:        true,
		MaxModels:      10,
		MinRequests:    2,
		ExcludedModels: []string{"internal-probe"},
	}))

	respBefore, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, respBefore.Models, 2)
	assert.Equal(t, "claude-sonnet-4-6", respBefore.Models[0].ModelID)
	assert.Equal(t, PublicModelSourceCard, respBefore.Models[0].Source)
	assert.Equal(t, 5, respBefore.Models[0].Points[9].TotalRequestCount)
	assert.Equal(t, 10, respBefore.Models[0].Points[11].TotalRequestCount)

	assert.Equal(t, "sonnet-4.6", respBefore.Models[1].ModelID)
	assert.Equal(t, PublicModelSourceAuto, respBefore.Models[1].Source)
	assert.Equal(t, 4, respBefore.Models[1].Points[11].TotalRequestCount)

	// 2. Add redirect sonnet-4.6 -> claude-sonnet-4-6: merges retroactively right away (10 + 4 = 14, 9 + 4 = 13).
	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:        true,
		MaxModels:      10,
		MinRequests:    2,
		ExcludedModels: []string{"internal-probe"},
		AliasRedirects: []PublicStatusAliasRedirect{
			{From: "sonnet-4.6", To: "claude-sonnet-4-6"},
		},
	}))

	respMerged, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, respMerged.Models, 1)
	assert.Equal(t, "claude-sonnet-4-6", respMerged.Models[0].ModelID)
	assert.Equal(t, 5, respMerged.Models[0].Points[9].TotalRequestCount)
	assert.Equal(t, 14, respMerged.Models[0].Points[11].TotalRequestCount)
	assert.Equal(t, 13, respMerged.Models[0].Points[11].SuccessRequestCount)

	// 3. Remove redirect: lossless undo restores both rows with original counts.
	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:        true,
		MaxModels:      10,
		MinRequests:    2,
		ExcludedModels: []string{"internal-probe"},
	}))

	respRestored, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, respRestored.Models, 2)
	assert.Equal(t, 10, respRestored.Models[0].Points[11].TotalRequestCount)
	assert.Equal(t, 4, respRestored.Models[1].Points[11].TotalRequestCount)
}

func TestModelProbe_DisabledAutoMultiHopRedirectsAndHeatWindowSelection(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	card, err := client.Model.Create().
		SetDeveloper("anthropic").
		SetModelID("claude-sonnet-4-6").
		SetType(model.TypeChat).
		SetName("Claude Sonnet 4.6").
		SetIcon("Claude").
		SetGroup("anthropic").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	endAligned := time.Now().UTC().Truncate(5 * time.Minute)
	latestTs := endAligned.Unix()
	twelveHoursAgoTs := endAligned.Add(-12 * time.Hour).Unix()

	// Seed card probe + multi-hop redirected alias chain (hop-a -> hop-b -> claude-sonnet-4-6).
	_, err = client.ModelProbe.Create().
		SetProbeKey(modelCardProbeKey(card.ID)).
		SetTotalRequestCount(10).
		SetSuccessRequestCount(10).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:hop-a").
		SetTotalRequestCount(3).
		SetSuccessRequestCount(2).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)

	// Seed auto models for 24h heat Top-K selection across 1h vs 24h display views.
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:hot-older-model").
		SetTotalRequestCount(30).
		SetSuccessRequestCount(30).
		SetTimestamp(twelveHoursAgoTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:warm-recent-model").
		SetTotalRequestCount(12).
		SetSuccessRequestCount(12).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:below-threshold-model").
		SetTotalRequestCount(4).
		SetSuccessRequestCount(4).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)

	// 1. Even with auto discovery DISABLED, multi-hop redirects targeting a public card MUST still be included.
	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:     false,
		MaxModels:   1,
		MinRequests: 5,
		AliasRedirects: []PublicStatusAliasRedirect{
			{From: "hop-a", To: "hop-b"},
			{From: "hop-b", To: "claude-sonnet-4-6"},
		},
	}))

	respDisabled, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, respDisabled.Models, 1)
	assert.Equal(t, "claude-sonnet-4-6", respDisabled.Models[0].ModelID)
	assert.Equal(t, 13, respDisabled.Models[0].Points[11].TotalRequestCount)
	assert.Equal(t, 12, respDisabled.Models[0].Points[11].SuccessRequestCount)

	// 2. Enable auto with MaxModels=1, MinRequests=5:
	// hot-older-model (30 reqs 12h ago) beats warm-recent-model (12 reqs) and below-threshold-model (4 reqs),
	// so it stays selected even when visitor switches display range to 1h (preventing row flicker across ranges).
	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:     true,
		MaxModels:   1,
		MinRequests: 5,
		AliasRedirects: []PublicStatusAliasRedirect{
			{From: "hop-a", To: "hop-b"},
			{From: "hop-b", To: "claude-sonnet-4-6"},
		},
	}))

	resp1h, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, resp1h.Models, 2)
	assert.Equal(t, "claude-sonnet-4-6", resp1h.Models[0].ModelID)
	assert.Equal(t, "hot-older-model", resp1h.Models[1].ModelID)
	assert.Equal(t, 0, resp1h.Models[1].Points[11].TotalRequestCount)

	resp24h, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange24Hours)
	require.NoError(t, err)
	require.Len(t, resp24h.Models, 2)
	assert.Equal(t, "hot-older-model", resp24h.Models[1].ModelID)
	total24h := 0
	for _, pt := range resp24h.Models[1].Points {
		total24h += pt.TotalRequestCount
	}
	assert.Equal(t, 30, total24h)
}

func TestSelectProbeKeysForUpsert_CapsAutoKeysAndPreservesCardsAndRedirectSources(t *testing.T) {
	accumulators := map[string]*modelProbeAccumulator{
		"card:1":                  {total: 1},
		"card:2":                  {total: 1},
		"auto:redirect-low-count": {total: 1},
	}
	for i := 1; i <= 120; i++ {
		key := fmt.Sprintf("auto:model-%03d", i)
		accumulators[key] = &modelProbeAccumulator{total: i + 5}
	}

	selected := selectProbeKeysForUpsert(accumulators, []PublicStatusAliasRedirect{
		{From: "redirect-low-count", To: "model-120"},
	})

	// 2 cards + 100 auto keys (1 priority redirect source + 99 highest-volume regular auto keys).
	require.Len(t, selected, 2+maxAutoProbeKeysPerWindow)
	assert.Contains(t, selected, "card:1")
	assert.Contains(t, selected, "card:2")
	assert.Contains(t, selected, "auto:redirect-low-count")
	assert.Contains(t, selected, "auto:model-120")
	assert.NotContains(t, selected, "auto:model-001")
}

func TestModelProbe_DebugDriverAndLateAliasAndDisambiguatedRedirect(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	debugClient := client.Debug()
	debugProbeSvc := NewModelProbeService(ModelProbeServiceParams{
		Ent:           debugClient,
		SystemService: sysSvc,
	})
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), debugClient))

	// Two prefixed public cards sharing normalized ID "gpt-4o", plus one card with a late-added alias.
	cardOpenAI, err := debugClient.Model.Create().
		SetDeveloper("openai").
		SetModelID("openai/gpt-4o").
		SetType(model.TypeChat).
		SetName("OpenAI GPT-4o").
		SetIcon("OpenAI").
		SetGroup("openai").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	cardAzure, err := debugClient.Model.Create().
		SetDeveloper("openai").
		SetModelID("azure/gpt-4o").
		SetType(model.TypeChat).
		SetName("Azure GPT-4o").
		SetIcon("OpenAI").
		SetGroup("openai").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(true),
			Aliases:                   []string{"gpt-4o-late-alias"},
		}).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:     true,
		MaxModels:   10,
		MinRequests: 2,
		AliasRedirects: []PublicStatusAliasRedirect{
			// Disambiguate bare auto "gpt-4o" specifically to "azure/gpt-4o".
			{From: "gpt-4o", To: "azure/gpt-4o"},
			// Redirect source that only had traffic 2 days ago (within 3d, outside 24h heat window).
			{From: "legacy-3d-alias", To: "hot-3d-auto"},
		},
	}))

	endAligned := time.Now().UTC().Truncate(5 * time.Minute)
	startTime := endAligned.Add(-5 * time.Minute)
	latestTs := endAligned.Unix()
	twoDaysAgoTs := endAligned.Add(-48 * time.Hour).Unix()

	// Verify collectWindow succeeds even when Ent client is wrapped with DebugDriver.
	_, err = debugClient.Request.Create().
		SetModelID("openai/gpt-4o").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetCreatedAt(startTime.Add(time.Minute)).
		SetUpdatedAt(startTime.Add(time.Minute)).
		Save(ctx)
	require.NoError(t, err)
	require.NoError(t, debugProbeSvc.collectWindow(ctx, startTime, endAligned))

	// Seed cardAzure direct probe + bare auto:gpt-4o (redirected to azure/gpt-4o) + late alias auto probe at SAME timestamp.
	_, err = debugClient.ModelProbe.Create().
		SetProbeKey(modelCardProbeKey(cardAzure.ID)).
		SetTotalRequestCount(10).
		SetSuccessRequestCount(10).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = debugClient.ModelProbe.Create().
		SetProbeKey("auto:gpt-4o").
		SetTotalRequestCount(3).
		SetSuccessRequestCount(3).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = debugClient.ModelProbe.Create().
		SetProbeKey("auto:gpt-4o-late-alias").
		SetTotalRequestCount(4).
		SetSuccessRequestCount(4).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)

	// Seed hot-3d-auto with 24h heat, plus legacy-3d-alias only 48h ago (outside 24h, inside 3d).
	_, err = debugClient.ModelProbe.Create().
		SetProbeKey("auto:hot-3d-auto").
		SetTotalRequestCount(5).
		SetSuccessRequestCount(5).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = debugClient.ModelProbe.Create().
		SetProbeKey("auto:legacy-3d-alias").
		SetTotalRequestCount(7).
		SetSuccessRequestCount(6).
		SetTimestamp(twoDaysAgoTs).
		Save(ctx)
	require.NoError(t, err)

	debugProbeSvc.InvalidatePublicCache()
	resp3d, err := debugProbeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange3Days)
	require.NoError(t, err)

	byID := make(map[string]*PublicModelAvailability, len(resp3d.Models))
	for _, m := range resp3d.Models {
		byID[m.ModelID] = m
	}

	require.Contains(t, byID, cardOpenAI.ModelID)
	require.Contains(t, byID, cardAzure.ModelID)
	require.Contains(t, byID, "hot-3d-auto")

	sumTotal := func(m *PublicModelAvailability) int {
		total := 0
		for _, p := range m.Points {
			total += p.TotalRequestCount
		}
		return total
	}

	// openai/gpt-4o only got its own 1 collected request (NOT bare auto:gpt-4o).
	assert.Equal(t, 1, sumTotal(byID[cardOpenAI.ModelID]))
	// azure/gpt-4o got direct (10) + disambiguated redirect auto:gpt-4o (3) + late-added alias auto:gpt-4o-late-alias (4) = 17.
	assert.Equal(t, 17, sumTotal(byID[cardAzure.ModelID]))
	// hot-3d-auto got recent (5) + 48h-old redirected source legacy-3d-alias (7) = 12.
	assert.Equal(t, 12, sumTotal(byID["hot-3d-auto"]))

	// Empty range and explicit default range share the exact same cache slot.
	probeSvc.InvalidatePublicCache()
	respDefault, err := probeSvc.GetPublicModelStatus(t.Context(), "")
	require.NoError(t, err)
	respExplicit, err := probeSvc.GetPublicModelStatus(t.Context(), respDefault.DefaultRange)
	require.NoError(t, err)
	assert.Same(t, respDefault, respExplicit)
}

func TestModelProbe_PrefixedRedirectTerminalAndHiddenCardIsolation(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	// Hidden prefixed card "openai/gpt-4o" + public prefixed card "azure/gpt-4o" sharing normalized suffix "gpt-4o".
	_, err := client.Model.Create().
		SetDeveloper("openai").
		SetModelID("openai/gpt-4o").
		SetType(model.TypeChat).
		SetName("Hidden OpenAI GPT-4o").
		SetIcon("OpenAI").
		SetGroup("openai").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(false)}).
		Save(ctx)
	require.NoError(t, err)

	cardAzure, err := client.Model.Create().
		SetDeveloper("openai").
		SetModelID("azure/gpt-4o").
		SetType(model.TypeChat).
		SetName("Public Azure GPT-4o").
		SetIcon("OpenAI").
		SetGroup("openai").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	// 1) legacy-4o -> openai/gpt-4o (hidden prefixed card) MUST NOT fall back to azure/gpt-4o.
	// 2) gpt-4o-2024 -> azure/gpt-4o MUST terminate at azure/gpt-4o and NOT follow gpt-4o -> openai/gpt-4o.
	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:     true,
		MaxModels:   10,
		MinRequests: 1,
		AliasRedirects: []PublicStatusAliasRedirect{
			{From: "legacy-4o", To: "openai/gpt-4o"},
			{From: "gpt-4o-2024", To: "azure/gpt-4o"},
			{From: "gpt-4o", To: "openai/gpt-4o"},
		},
	}))

	latestTs := time.Now().UTC().Truncate(5 * time.Minute).Unix()
	_, err = client.ModelProbe.Create().
		SetProbeKey(modelCardProbeKey(cardAzure.ID)).
		SetTotalRequestCount(10).
		SetSuccessRequestCount(10).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:legacy-4o").
		SetTotalRequestCount(5).
		SetSuccessRequestCount(5).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.ModelProbe.Create().
		SetProbeKey("auto:gpt-4o-2024").
		SetTotalRequestCount(3).
		SetSuccessRequestCount(3).
		SetTimestamp(latestTs).
		Save(ctx)
	require.NoError(t, err)

	probeSvc.InvalidatePublicCache()
	resp, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, resp.Models, 1)
	assert.Equal(t, "azure/gpt-4o", resp.Models[0].ModelID)

	total := 0
	for _, pt := range resp.Models[0].Points {
		total += pt.TotalRequestCount
	}
	// Only direct (10) + gpt-4o-2024 (3) = 13; legacy-4o (5 -> hidden openai/gpt-4o) MUST NOT leak in.
	assert.Equal(t, 13, total)
}

func TestModelProbe_WindowRecomputeClearsTransferredAutoAliasAndAggregatesCrossWindowTokens(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:     true,
		MaxModels:   10,
		MinRequests: 1,
	}))

	card, err := client.Model.Create().
		SetDeveloper("openai").
		SetModelID("gpt-5").
		SetType(model.TypeChat).
		SetName("GPT-5").
		SetIcon("OpenAI").
		SetGroup("openai").
		SetStatus(model.StatusEnabled).
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{PublicAvailabilityEnabled: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	endTime := time.Now().UTC().Truncate(5 * time.Minute)
	startTime := endTime.Add(-5 * time.Minute)
	reqAt := startTime.Add(2 * time.Minute)

	// Step 1: A request arrives under "gpt-5-fast-alias" BEFORE it is bound to the card.
	// Its usage_log is written AFTER endTime (simulating a slow stream finishing in the next window).
	reqRow, err := client.Request.Create().
		SetModelID("gpt-5-fast-alias").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetStream(true).
		SetMetricsFirstTokenLatencyMs(200).
		SetMetricsLatencyMs(2200).
		SetCreatedAt(reqAt).
		SetUpdatedAt(endTime.Add(15 * time.Second)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.UsageLog.Create().
		SetRequestID(reqRow.ID).
		SetModelID("gpt-5-fast-alias").
		SetCompletionTokens(100).
		SetTotalTokens(150).
		SetCreatedAt(endTime.Add(15 * time.Second)).
		SetUpdatedAt(endTime.Add(15 * time.Second)).
		Save(ctx)
	require.NoError(t, err)

	// First collection stores auto:gpt-5-fast-alias at endTime.
	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))
	storedBefore, err := client.ModelProbe.Query().Where(modelprobe.TimestampEQ(endTime.Unix())).All(ctx)
	require.NoError(t, err)
	require.Len(t, storedBefore, 1)
	assert.Equal(t, "auto:gpt-5-fast-alias", storedBefore[0].ProbeKey)

	// Step 2: Admin attaches "gpt-5-fast-alias" to card BEFORE the next tick recomputes prevWindow [startTime, endTime).
	_, err = client.Model.UpdateOneID(card.ID).
		SetSettings(&objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(true),
			Aliases:                   []string{"gpt-5-fast-alias"},
		}).
		Save(ctx)
	require.NoError(t, err)

	// Recomputing the same window must transfer ownership to card:<id> AND purge stale auto:gpt-5-fast-alias
	// at this timestamp so GetPublicModelStatus never double-counts the request.
	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))

	storedAfter, err := client.ModelProbe.Query().Where(modelprobe.TimestampEQ(endTime.Unix())).All(ctx)
	require.NoError(t, err)
	require.Len(t, storedAfter, 1)
	assert.Equal(t, modelCardProbeKey(card.ID), storedAfter[0].ProbeKey)
	require.NotNil(t, storedAfter[0].AvgTokensPerSecond)
	assert.InDelta(t, 50.0, *storedAfter[0].AvgTokensPerSecond, 0.01)

	resp, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, resp.Models, 1)
	assert.Equal(t, "gpt-5", resp.Models[0].ModelID)
	total := 0
	for _, pt := range resp.Models[0].Points {
		total += pt.TotalRequestCount
	}
	assert.Equal(t, 1, total)
}

