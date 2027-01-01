// 职责: 验证模型卡多入口别名（settings.aliases）的规范化、全局唯一校验、缓存 O(1) 解析、/v1/models 白名单暴露与公开状态页合并归因。
// 关联文件:
//   internal/objects/model.go
//   internal/server/biz/model.go
//   internal/server/biz/model_cache.go
//   internal/server/biz/model_probe.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
package biz

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func TestModelAliases_ValidationUniquenessPreservationAndCache(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	sysSvc := NewSystemService(SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	modelCache := NewModelCacheService(ModelCacheServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	defer modelCache.Stop()

	modelSvc := NewModelService(ModelServiceParams{
		Ent:           client,
		SystemService: sysSvc,
		ModelCache:    modelCache,
	})

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	// 1. Create card with aliases: normalizes trim/dedup/self-match and keeps outbound associations decoupled.
	card, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "deepseek-flash",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "DeepSeek Flash",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{
			Aliases: []string{" deepseek-v4.1-flash ", "deepseek-flash", "deepseek-v4.1-flash", ""},
		},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"deepseek-v4.1-flash"}, card.Settings.Aliases)
	// Default outbound rule only binds primary ModelID (no implicit extra alias rules).
	require.Len(t, card.Settings.Associations, 1)
	require.Equal(t, "deepseek-flash", card.Settings.Associations[0].ModelID.ModelID)

	_, err = modelSvc.UpdateModelStatus(ctx, card.ID, model.StatusEnabled)
	require.NoError(t, err)

	// 2. Cache resolves both primary ID and alias to the exact same card.
	byPrimary, err := modelSvc.GetModelByModelID(ctx, "deepseek-flash", model.StatusEnabled)
	require.NoError(t, err)
	require.Equal(t, card.ID, byPrimary.ID)

	byAlias, err := modelSvc.GetModelByModelID(ctx, "deepseek-v4.1-flash", model.StatusEnabled)
	require.NoError(t, err)
	require.Equal(t, card.ID, byAlias.ID)

	// 3. Global uniqueness rejects creating another card whose ModelID or alias collides.
	_, err = modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "deepseek-v4.1-flash",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "Conflict Primary",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings:  &objects.ModelSettings{},
	})
	require.Error(t, err)

	_, err = modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "deepseek-other",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "Conflict Alias",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{
			Aliases: []string{"deepseek-flash"},
		},
	})
	require.Error(t, err)

	_, err = modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "deepseek-other-2",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "Conflict Alias 2",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{
			Aliases: []string{"deepseek-v4.1-flash"},
		},
	})
	require.Error(t, err)

	// 4. Updating settings with Aliases omitted (nil) MUST preserve existing aliases.
	preserved, err := modelSvc.UpdateModel(ctx, card.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			LoadBalancerStrategy: "failover",
			Associations:         card.Settings.Associations,
		},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"deepseek-v4.1-flash"}, preserved.Settings.Aliases)

	// 5. Updating with explicit empty slice clears aliases and immediately invalidates alias lookup.
	cleared, err := modelSvc.UpdateModel(ctx, card.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			LoadBalancerStrategy: "failover",
			Associations:         card.Settings.Associations,
			Aliases:              []string{},
		},
	})
	require.NoError(t, err)
	require.Empty(t, cleared.Settings.Aliases)

	_, err = modelSvc.GetModelByModelID(ctx, "deepseek-v4.1-flash", model.StatusEnabled)
	require.Error(t, err)
	require.True(t, ent.IsNotFound(err))

	// 6. Transaction-local alias write is readable immediately inside the same transaction.
	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
	_, err = modelSvc.UpdateModel(txCtx, card.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			Associations: card.Settings.Associations,
			Aliases:      []string{"deepseek-tx-alias"},
		},
	})
	require.NoError(t, err)
	inTx, err := modelSvc.GetModelByModelID(txCtx, "deepseek-tx-alias", model.StatusEnabled)
	require.NoError(t, err)
	require.Equal(t, card.ID, inTx.ID)
}

func TestModelAliases_ListModelsFacadesWhitelistAndPublicStatus(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	modelCache := NewModelCacheService(ModelCacheServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	defer modelCache.Stop()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("ds-ch").
		SetBaseURL("https://api.openai.com/v1").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"deepseek-flash", "deepseek-v4.1-flash"}).
		SetDefaultTestModel("deepseek-flash").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		Save(ctx)
	require.NoError(t, err)

	channelSvc := NewChannelServiceForTest(client)
	reloadEnabledChannels(t, ctx, client, channelSvc)
	modelSvc := NewModelService(ModelServiceParams{
		Ent:            client,
		SystemService:  sysSvc,
		ChannelService: channelSvc,
		ModelCache:     modelCache,
	})

	card, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "deepseek-flash",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "DeepSeek Flash",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(true),
			Aliases:                   []string{"deepseek-v4.1-flash"},
			Associations: []*objects.ModelAssociation{
				{Type: "model", ModelID: &objects.ModelIDAssociation{ModelID: "deepseek-flash"}},
			},
		},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModelStatus(ctx, card.ID, model.StatusEnabled)
	require.NoError(t, err)

	// 1. ListModels exposes both primary and alias entries.
	identities, err := modelSvc.ListModels(ctx, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"deepseek-flash", "deepseek-v4.1-flash"}, lo.Map(identities, func(item *ModelIdentityWithStatus, _ int) string {
		return item.ID
	}))

	// 2. /v1/models (ListEnabledModels) exposes both entries when unrestricted.
	facades, err := modelSvc.ListEnabledModels(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"deepseek-flash", "deepseek-v4.1-flash"}, lo.Map(facades, func(f ModelFacade, _ int) string {
		return f.ID
	}))

	// 3. Entry-level exact API key profile whitelist only exposes the explicitly allowed alias entry.
	apiKeyCtx := contexts.WithAPIKey(ctx, &ent.APIKey{
		Name: "alias-only-key",
		Profiles: &objects.APIKeyProfiles{
			ActiveProfile: "default",
			Profiles: []objects.APIKeyProfile{
				{
					Name:     "default",
					ModelIDs: []string{"deepseek-v4.1-flash"},
				},
			},
		},
	})
	restrictedFacades, err := modelSvc.ListEnabledModels(apiKeyCtx)
	require.NoError(t, err)
	assert.Equal(t, []string{"deepseek-v4.1-flash"}, lo.Map(restrictedFacades, func(f ModelFacade, _ int) string {
		return f.ID
	}))

	// 4. Public availability probe aggregates both primary and alias requests into one card without creating duplicate auto rows.
	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:     true,
		MaxModels:   10,
		MinRequests: 1,
	}))

	endTime := time.Now().UTC().Truncate(5 * time.Minute)
	startTime := endTime.Add(-5 * time.Minute)
	ts := startTime.Add(time.Minute)

	for _, reqModel := range []string{"deepseek-flash", "deepseek-v4.1-flash", "deepseek-v4.1-flash"} {
		_, err = client.Request.Create().
			SetModelID(reqModel).
			SetSource(request.SourceAPI).
			SetRequestBody(objects.JSONRawMessage(`{}`)).
			SetStatus(request.StatusCompleted).
			SetChannelID(ch.ID).
			SetCreatedAt(ts).
			SetUpdatedAt(ts).
			Save(ctx)
		require.NoError(t, err)
	}

	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))

	rows, err := client.ModelProbe.Query().Order(ent.Asc(modelprobe.FieldProbeKey)).All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, modelCardProbeKey(card.ID), rows[0].ProbeKey)
	assert.Equal(t, 3, rows[0].TotalRequestCount)
	assert.Equal(t, 3, rows[0].SuccessRequestCount)

	statusResp, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	require.Len(t, statusResp.Models, 1)
	assert.Equal(t, "deepseek-flash", statusResp.Models[0].ModelID)
	assert.Equal(t, PublicModelSourceCard, statusResp.Models[0].Source)
	assert.Equal(t, 3, statusResp.Models[0].Points[11].TotalRequestCount)
}

func TestModelAliases_CacheTTLExpirationAndMultiInstanceSync(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:model-aliases-sync?mode=memory&cache=shared&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	sysSvc := NewSystemService(SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	writerCache := NewModelCacheService(ModelCacheServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	defer writerCache.Stop()

	modelSvc := NewModelService(ModelServiceParams{
		Ent:           client,
		SystemService: sysSvc,
		ModelCache:    writerCache,
	})

	cardA, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "deepseek-flash",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "DeepSeek Flash",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{
			Aliases: []string{"deepseek-v4.1-flash"},
		},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModelStatus(ctx, cardA.ID, model.StatusEnabled)
	require.NoError(t, err)

	cardB, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "openai",
		ModelID:   "gpt-5",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "GPT-5",
		Icon:      "OpenAI",
		Group:     "openai",
		ModelCard: &objects.ModelCard{},
		Settings:  &objects.ModelSettings{},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModelStatus(ctx, cardB.ID, model.StatusEnabled)
	require.NoError(t, err)

	// 1. TTL expiration survival: expired primary cache entries must NEVER erase unchanged models' aliases.
	ttlReader := &ModelCacheService{db: client}
	ttlOpts := ttlReader.options(20 * time.Millisecond)
	ttlOpts.RefreshInterval = 20 * time.Millisecond
	ttlReader.initCache(ttlOpts)
	defer ttlReader.Stop()
	require.NoError(t, ttlReader.cache.Load(ctx))

	time.Sleep(60 * time.Millisecond)
	// Mutate an unrelated card so incremental loadSince processes a non-empty delta after cardA's TTL expired.
	_, err = modelSvc.UpdateModel(ctx, cardB.ID, &ent.UpdateModelInput{
		Name: lo.ToPtr("GPT-5 Updated"),
	})
	require.NoError(t, err)
	time.Sleep(60 * time.Millisecond)

	gotAfterTTL, err := ttlReader.get(ctx, client, "deepseek-v4.1-flash")
	require.NoError(t, err)
	require.Equal(t, cardA.ID, gotAfterTTL.ID)

	// 2. Multi-instance watcher sync: independent reader sharing notifier converges on alias add, move, and delete.
	remote := &ModelCacheService{db: client, notifier: writerCache.notifier}
	remoteOpts := remote.options(time.Minute)
	remoteOpts.DebounceDelay = 10 * time.Millisecond
	remote.initCache(remoteOpts)
	defer remote.Stop()
	require.NoError(t, remote.cache.Load(ctx))

	// 2a. Add a new alias on cardA -> remote converges via EventRefresh.
	_, err = modelSvc.UpdateModel(ctx, cardA.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			Associations: cardA.Settings.Associations,
			Aliases:      []string{"deepseek-v4.1-flash", "migrating-alias"},
		},
	})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		m, getErr := remote.get(ctx, client, "migrating-alias")
		return getErr == nil && m.ID == cardA.ID
	}, 2*time.Second, 10*time.Millisecond)

	// 2b. Synchronous stale-alias self-healing when an alias moves from cardA to cardB before debounce completes.
	staleReader := &ModelCacheService{db: client}
	staleOpts := staleReader.options(time.Minute)
	staleOpts.RefreshInterval = time.Hour
	staleReader.initCache(staleOpts)
	defer staleReader.Stop()
	require.NoError(t, staleReader.cache.Load(ctx))

	_, err = modelSvc.UpdateModel(ctx, cardA.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			Associations: cardA.Settings.Associations,
			Aliases:      []string{"deepseek-v4.1-flash"},
		},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModel(ctx, cardB.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			Associations: cardB.Settings.Associations,
			Aliases:      []string{"migrating-alias"},
		},
	})
	require.NoError(t, err)

	// Simulate EventInvalidateKeys arriving on staleReader before EventRefresh fires.
	staleReader.cache.Invalidate("deepseek-flash")
	staleReader.cache.Invalidate("gpt-5")
	healed, err := staleReader.get(ctx, client, "migrating-alias")
	require.NoError(t, err, "stale alias map must self-heal in a single call without 404")
	require.Equal(t, cardB.ID, healed.ID)

	// Remote watcher reader also converges to cardB.
	require.Eventually(t, func() bool {
		m, getErr := remote.get(ctx, client, "migrating-alias")
		return getErr == nil && m.ID == cardB.ID
	}, 2*time.Second, 10*time.Millisecond)

	// 2c. Soft-deleting cardB removes its alias on remote instance.
	require.NoError(t, modelSvc.DeleteModel(ctx, cardB.ID))
	require.Eventually(t, func() bool {
		_, getErr := remote.get(ctx, client, "migrating-alias")
		return ent.IsNotFound(getErr)
	}, 2*time.Second, 10*time.Millisecond)
}

func TestModelAliases_EdgeCasesBulkValidationAndHiddenAutoSuppression(t *testing.T) {
	client, sysSvc, probeSvc := newTestModelProbeFixture(t)
	modelCache := NewModelCacheService(ModelCacheServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	defer modelCache.Stop()

	modelSvc := NewModelService(ModelServiceParams{
		Ent:           client,
		SystemService: sysSvc,
		ModelCache:    modelCache,
	})
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	// 1. Create trims ModelID; exact whitespace mismatch returns NotFound in both cache and tx paths.
	trimmedCard, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "  ds-trim  ",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "Trimmed Card",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{
			Aliases: []string{"ds-trim-alias"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "ds-trim", trimmedCard.ModelID)
	_, err = modelSvc.UpdateModelStatus(ctx, trimmedCard.ID, model.StatusEnabled)
	require.NoError(t, err)

	_, err = modelSvc.GetModelByModelID(ctx, " ds-trim-alias ", model.StatusEnabled)
	require.True(t, ent.IsNotFound(err), "cache path must enforce exact match without trimming candidate")

	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
	_, err = modelSvc.GetModelByModelID(txCtx, " ds-trim-alias ", model.StatusEnabled)
	require.True(t, ent.IsNotFound(err), "tx direct path must enforce exact match without trimming candidate")
	require.NoError(t, tx.Rollback())

	// 2. BulkCreateModels: unauthorized empty slice fails; authorized empty slice succeeds; conflicts rejected; batch coalesces cleanly.
	_, err = modelSvc.BulkCreateModels(context.Background(), nil)
	require.Error(t, err, "unauthorized empty BulkCreateModels must be denied")

	emptyRes, err := modelSvc.BulkCreateModels(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, emptyRes)

	_, err = modelSvc.BulkCreateModels(ctx, []*ent.CreateModelInput{
		{
			Developer: "deepseek", ModelID: "batch-1", Type: lo.ToPtr(model.TypeChat), Name: "B1", Icon: "DeepSeek", Group: "deepseek",
			ModelCard: &objects.ModelCard{}, Settings: &objects.ModelSettings{Aliases: []string{"dup-alias"}},
		},
		{
			Developer: "deepseek", ModelID: "batch-2", Type: lo.ToPtr(model.TypeChat), Name: "B2", Icon: "DeepSeek", Group: "deepseek",
			ModelCard: &objects.ModelCard{}, Settings: &objects.ModelSettings{Aliases: []string{"dup-alias"}},
		},
	})
	require.Error(t, err, "intra-batch alias conflict must be rejected")

	_, err = modelSvc.BulkCreateModels(ctx, []*ent.CreateModelInput{
		{
			Developer: "deepseek", ModelID: "batch-conflict", Type: lo.ToPtr(model.TypeChat), Name: "BC", Icon: "DeepSeek", Group: "deepseek",
			ModelCard: &objects.ModelCard{}, Settings: &objects.ModelSettings{Aliases: []string{"ds-trim-alias"}},
		},
	})
	require.Error(t, err, "cross-DB alias conflict must be rejected")

	bulkInputs := make([]*ent.CreateModelInput, 0, 5)
	for i := range 5 {
		bulkInputs = append(bulkInputs, &ent.CreateModelInput{
			Developer: "deepseek",
			ModelID:   fmt.Sprintf("  bulk-primary-%d  ", i),
			Type:      lo.ToPtr(model.TypeChat),
			Name:      fmt.Sprintf("Bulk %d", i),
			Icon:      "DeepSeek",
			Group:     "deepseek",
			ModelCard: &objects.ModelCard{},
			Settings:  &objects.ModelSettings{Aliases: []string{fmt.Sprintf("bulk-alias-%d", i)}},
		})
	}
	bulkCreated, err := modelSvc.BulkCreateModels(ctx, bulkInputs)
	require.NoError(t, err)
	require.Len(t, bulkCreated, 5)
	for i, created := range bulkCreated {
		require.Equal(t, fmt.Sprintf("bulk-primary-%d", i), created.ModelID)
		gotByAlias, getErr := modelSvc.GetModelByModelID(ctx, fmt.Sprintf("bulk-alias-%d", i), model.StatusDisabled)
		require.NoError(t, getErr)
		require.Equal(t, created.ID, gotByAlias.ID)
	}

	// 3. ModelID swap with own alias succeeds and updates cache cleanly.
	swapped, err := modelSvc.UpdateModel(ctx, trimmedCard.ID, &ent.UpdateModelInput{
		ModelID: lo.ToPtr("ds-trim-alias"),
		Settings: &objects.ModelSettings{
			Associations: trimmedCard.Settings.Associations,
			Aliases:      []string{"ds-trim"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "ds-trim-alias", swapped.ModelID)
	require.Equal(t, []string{"ds-trim"}, swapped.Settings.Aliases)
	for _, entry := range []string{"ds-trim-alias", "ds-trim"} {
		resolved, getErr := modelSvc.GetModelByModelID(ctx, entry, model.StatusEnabled)
		require.NoError(t, getErr)
		require.Equal(t, trimmedCard.ID, resolved.ID)
	}

	// 4. Soft-delete frees both ModelID and aliases for reuse.
	require.NoError(t, modelSvc.DeleteModel(ctx, trimmedCard.ID))
	reused, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "ds-trim",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "Reused",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings:  &objects.ModelSettings{Aliases: []string{"ds-trim-alias"}},
	})
	require.NoError(t, err)
	require.Equal(t, "ds-trim", reused.ModelID)

	// 5. Validation limits: >50 aliases, >256 chars, control chars.
	tooMany := make([]string, objects.MaxModelAliases+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("cap-alias-%d", i)
	}
	_, err = modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek", ModelID: "cap-primary", Type: lo.ToPtr(model.TypeChat), Name: "Cap", Icon: "DeepSeek", Group: "deepseek",
		ModelCard: &objects.ModelCard{}, Settings: &objects.ModelSettings{Aliases: tooMany},
	})
	require.Error(t, err)

	_, err = modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek", ModelID: "len-primary", Type: lo.ToPtr(model.TypeChat), Name: "Len", Icon: "DeepSeek", Group: "deepseek",
		ModelCard: &objects.ModelCard{}, Settings: &objects.ModelSettings{Aliases: []string{strings.Repeat("a", objects.MaxModelAliasLength+1)}},
	})
	require.Error(t, err)

	_, err = modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek", ModelID: "ctrl-primary", Type: lo.ToPtr(model.TypeChat), Name: "Ctrl", Icon: "DeepSeek", Group: "deepseek",
		ModelCard: &objects.ModelCard{}, Settings: &objects.ModelSettings{Aliases: []string{"bad\nalias"}},
	})
	require.Error(t, err)

	// 6. Hidden card alias is NOT resurrected by public status auto-discovery.
	hiddenCard, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "secret-card",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "Secret Card",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{
			PublicAvailabilityEnabled: lo.ToPtr(false),
			Aliases:                   []string{"secret-alias"},
		},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModelStatus(ctx, hiddenCard.ID, model.StatusEnabled)
	require.NoError(t, err)

	require.NoError(t, sysSvc.SetPublicStatusAutoConfig(ctx, PublicStatusAutoConfig{
		Enabled:     true,
		MaxModels:   10,
		MinRequests: 1,
	}))
	endTime := time.Now().UTC().Truncate(5 * time.Minute)
	startTime := endTime.Add(-5 * time.Minute)
	ts := startTime.Add(time.Minute)
	_, err = client.Request.Create().
		SetModelID("secret-alias").
		SetSource(request.SourceAPI).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetCreatedAt(ts).
		SetUpdatedAt(ts).
		Save(ctx)
	require.NoError(t, err)

	require.NoError(t, probeSvc.collectWindow(ctx, startTime, endTime))
	statusResp, err := probeSvc.GetPublicModelStatus(t.Context(), PublicStatusRange1Hour)
	require.NoError(t, err)
	for _, entry := range statusResp.Models {
		assert.NotEqual(t, "secret-alias", entry.ModelID)
		assert.NotEqual(t, "secret-card", entry.ModelID)
	}
}

func TestModelAliases_CatalogConflictAndChannelPriceTemplates(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:model-aliases-catalog?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	sysSvc := NewSystemService(SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	modelCache := NewModelCacheService(ModelCacheServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	defer modelCache.Stop()

	channelSvc := NewChannelServiceForTest(client)
	modelSvc := NewModelService(ModelServiceParams{
		Ent:            client,
		SystemService:  sysSvc,
		ChannelService: channelSvc,
		ModelCache:     modelCache,
	})

	card, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "deepseek",
		ModelID:   "deepseek-flash",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "DeepSeek Flash",
		Icon:      "DeepSeek",
		Group:     "deepseek",
		ModelCard: &objects.ModelCard{
			Cost: objects.ModelCardCost{Input: 1.5, Output: 6.0},
		},
		Settings: &objects.ModelSettings{
			Aliases: []string{"deepseek-v4.1-flash"},
		},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModelStatus(ctx, card.ID, model.StatusEnabled)
	require.NoError(t, err)

	_, err = client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("catalog-ch").
		SetBaseURL("https://api.openai.com/v1").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"deepseek-v4.1-flash", "brand-new-model"}).
		SetDefaultTestModel("deepseek-v4.1-flash").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		Save(ctx)
	require.NoError(t, err)

	// 1. claimCatalogModelIDs rejects catalog IDs already occupied as settings.aliases.
	err = claimCatalogModelIDs(ctx, client, []string{"deepseek-v4.1-flash"})
	require.ErrorIs(t, err, errCatalogConflict)
	require.NoError(t, claimCatalogModelIDs(ctx, client, []string{"brand-new-model"}))

	// 2. catalogPreviewFromSnapshot treats settings.aliases as already imported under their owning model card.
	catalogJSON := `{
		"providers": {
			"deepseek": {
				"models": [
					{"id": "deepseek-v4.1-flash", "display_name": "DeepSeek V4.1 Flash", "canonical_model_id": "deepseek/deepseek-v4.1-flash", "type": "chat"},
					{"id": "brand-new-model", "display_name": "Brand New", "canonical_model_id": "deepseek/brand-new-model", "type": "chat"}
				]
			}
		}
	}`
	preview, err := modelSvc.catalogPreviewFromSnapshot(ctx, CatalogImportScope{Channels: true}, CatalogSnapshot{
		Data:        objects.JSONRawMessage(catalogJSON),
		Source:      catalogSourceUpstream,
		contentHash: "test-rev",
	})
	require.NoError(t, err)
	rowIDs := lo.Map(preview.Rows, func(r *CatalogImportRow, _ int) string { return r.ModelID })
	assert.Contains(t, rowIDs, "brand-new-model")
	assert.NotContains(t, rowIDs, "deepseek-v4.1-flash", "occupied alias must map to owning card instead of creating a conflicting new row")

	// 3. resolveChannelModelPriceTemplates resolves reference prices for entry aliases as well as primary IDs.
	templates, err := channelSvc.resolveChannelModelPriceTemplates(ctx, []string{"deepseek-v4.1-flash", "deepseek-flash"})
	require.NoError(t, err)
	require.Len(t, templates, 2)
	byModel := lo.SliceToMap(templates, func(tpl channelModelPriceTemplate) (string, channelModelPriceTemplate) {
		return tpl.ModelID, tpl
	})
	require.Contains(t, byModel, "deepseek-v4.1-flash")
	require.Contains(t, byModel, "deepseek-flash")
	assert.Equal(t, "1.5", byModel["deepseek-v4.1-flash"].Price.Items[0].Pricing.UsagePerUnit.String())
	assert.Equal(t, "6", byModel["deepseek-v4.1-flash"].Price.Items[1].Pricing.UsagePerUnit.String())
}

func TestModelAliases_BlankModelIDRejectedAndStalePrimaryCacheReloads(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	sysSvc := NewSystemService(SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	modelCache := NewModelCacheService(ModelCacheServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	defer modelCache.Stop()

	modelSvc := NewModelService(ModelServiceParams{
		Ent:           client,
		SystemService: sysSvc,
		ModelCache:    modelCache,
	})
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	// 1. Blank/whitespace model_id MUST be rejected on CreateModel, BulkCreateModels, and UpdateModel.
	_, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "openai",
		ModelID:   "   ",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "Blank Model",
		Icon:      "OpenAI",
		Group:     "openai",
		ModelCard: &objects.ModelCard{},
		Settings:  &objects.ModelSettings{},
	})
	require.Error(t, err)

	_, err = modelSvc.BulkCreateModels(ctx, []*ent.CreateModelInput{
		{
			Developer: "openai",
			ModelID:   "\t ",
			Type:      lo.ToPtr(model.TypeChat),
			Name:      "Blank Bulk Model",
			Icon:      "OpenAI",
			Group:     "openai",
			ModelCard: &objects.ModelCard{},
			Settings:  &objects.ModelSettings{},
		},
	})
	require.Error(t, err)

	card, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "openai",
		ModelID:   "gpt-5-core",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "GPT-5 Core",
		Icon:      "OpenAI",
		Group:     "openai",
		ModelCard: &objects.ModelCard{},
		Settings:  &objects.ModelSettings{},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModelStatus(ctx, card.ID, model.StatusEnabled)
	require.NoError(t, err)

	_, err = modelSvc.UpdateModel(ctx, card.ID, &ent.UpdateModelInput{
		ModelID: lo.ToPtr("   "),
	})
	require.Error(t, err)

	// 2. Stale cached primary card (without a newly added alias) MUST reload instead of returning false NotFound.
	staleCard, err := modelSvc.GetModelByModelID(ctx, "gpt-5-core", model.StatusEnabled)
	require.NoError(t, err)
	require.Empty(t, staleCard.Settings.Aliases)

	// Persist new alias directly in DB, then refresh alias index ONLY while keeping stale card in IndexedCache
	// (simulating a dropped/reordered invalidation event across instances).
	_, err = client.Model.UpdateOneID(card.ID).
		SetSettings(&objects.ModelSettings{
			Associations: card.Settings.Associations,
			Aliases:      []string{"gpt-5-fresh-alias"},
		}).
		Save(ctx)
	require.NoError(t, err)
	modelCache.cache.Set("gpt-5-core", staleCard)
	modelCache.refreshAliasIndex(ctx, true, 0)

	resolved, err := modelSvc.GetModelByModelID(ctx, "gpt-5-fresh-alias", model.StatusEnabled)
	require.NoError(t, err)
	require.Equal(t, card.ID, resolved.ID)
	require.Equal(t, []string{"gpt-5-fresh-alias"}, resolved.Settings.Aliases)
}

func TestListEnabledModels_SnapshotCacheInvalidationAndIsolation(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	sysSvc := NewSystemService(SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	modelCache := NewModelCacheService(ModelCacheServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	defer modelCache.Stop()

	chSvc := NewChannelServiceForTest(client)
	modelSvc := NewModelService(ModelServiceParams{
		Ent:            client,
		ModelCache:     modelCache,
		ChannelService: chSvc,
		SystemService:  sysSvc,
	})

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	chEntity, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("primary").
		SetBaseURL("https://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "k"}).
		SetSupportedModels([]string{"gpt-5-list", "raw-channel-model"}).
		SetDefaultTestModel("gpt-5-list").
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)
	builtCh, err := chSvc.buildChannelWithTransformer(chEntity)
	require.NoError(t, err)
	chSvc.SetEnabledChannelsForTest([]*Channel{builtCh})

	require.NoError(t, sysSvc.SetModelSettings(ctx, SystemModelSettings{
		QueryAllChannelModels: false,
	}))

	card, err := modelSvc.CreateModel(ctx, ent.CreateModelInput{
		Developer: "openai",
		ModelID:   "gpt-5-list",
		Type:      lo.ToPtr(model.TypeChat),
		Name:      "GPT-5 List",
		Icon:      "OpenAI",
		Group:     "openai",
		ModelCard: &objects.ModelCard{},
		Settings: &objects.ModelSettings{
			Aliases: []string{"gpt-5-alias-1"},
		},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModelStatus(ctx, card.ID, model.StatusEnabled)
	require.NoError(t, err)

	// 1. Initial call populates cache; mutating the returned slice must not corrupt cached entries.
	first, err := modelSvc.ListEnabledModels(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-5-list", "gpt-5-alias-1"}, lo.Map(first, func(m ModelFacade, _ int) string { return m.ID }))
	first[0].ID = "corrupted-by-caller"

	second, err := modelSvc.ListEnabledModels(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-5-list", "gpt-5-alias-1"}, lo.Map(second, func(m ModelFacade, _ int) string { return m.ID }))

	// 2. Updating model aliases bumps modelCache generation and refreshes list immediately.
	_, err = modelSvc.UpdateModel(ctx, card.ID, &ent.UpdateModelInput{
		Settings: &objects.ModelSettings{
			Associations: card.Settings.Associations,
			Aliases:      []string{"gpt-5-alias-1", "gpt-5-alias-2"},
		},
	})
	require.NoError(t, err)

	afterModelUpdate, err := modelSvc.ListEnabledModels(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-5-list", "gpt-5-alias-1", "gpt-5-alias-2"}, lo.Map(afterModelUpdate, func(m ModelFacade, _ int) string { return m.ID }))

	// 3. Updating system settings (QueryAllChannelModels=true) alters settings signature and refreshes immediately.
	require.NoError(t, sysSvc.SetModelSettings(ctx, SystemModelSettings{
		QueryAllChannelModels: true,
	}))
	afterSettingsUpdate, err := modelSvc.ListEnabledModels(ctx)
	require.NoError(t, err)
	require.Contains(t, lo.Map(afterSettingsUpdate, func(m ModelFacade, _ int) string { return m.ID }), "raw-channel-model")

	// 4. API key model whitelist filters cleanly over the shared snapshot.
	restrictedKey := &ent.APIKey{
		ID: 77,
		Profiles: &objects.APIKeyProfiles{
			ActiveProfile: "default",
			Profiles: []objects.APIKeyProfile{{
				Name:     "default",
				ModelIDs: []string{"gpt-5-alias-2"},
			}},
		},
	}
	restricted, err := modelSvc.ListEnabledModels(contexts.WithAPIKey(ctx, restrictedKey))
	require.NoError(t, err)
	require.Len(t, restricted, 1)
	require.Equal(t, "gpt-5-alias-2", restricted[0].ID)
	require.Equal(t, "configured", restricted[0].OwnedBy)
}

