// 职责: 验证模型卡入口别名在编排层选渠（DefaultSelector）中共享同一路由规则，且 API Key 白名单保持入口级精确放行。
// 关联文件:
//   internal/server/orchestrator/candidates.go
//   internal/server/orchestrator/model_access.go
//   internal/server/biz/model.go
//   internal/server/biz/model_cache.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
package orchestrator

import (
	"errors"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

func TestDefaultSelector_RoutesModelCardEntryAliasesThroughSharedAssociations(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	sysSvc := biz.NewSystemService(biz.SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	modelCache := biz.NewModelCacheService(biz.ModelCacheServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	defer modelCache.Stop()

	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("upstream-ds").
		SetBaseURL("https://api.openai.com/v1").
		SetStatus(channel.StatusEnabled).
		SetSupportedModels([]string{"upstream-deepseek-flash-v4"}).
		SetDefaultTestModel("upstream-deepseek-flash-v4").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		Save(ctx)
	require.NoError(t, err)

	channelSvc := biz.NewChannelServiceForTest(client)
	channelSvc.SetEnabledChannelsForTest([]*biz.Channel{{Channel: ch}})
	modelSvc := biz.NewModelService(biz.ModelServiceParams{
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
			LoadBalancerStrategy: "failover",
			Aliases:              []string{"deepseek-v4.1-flash"},
			Associations: []*objects.ModelAssociation{
				{
					Type: "channel_model",
					ChannelModel: &objects.ChannelModelAssociation{
						ChannelID: ch.ID,
						ModelID:   "upstream-deepseek-flash-v4",
					},
				},
			},
		},
	})
	require.NoError(t, err)
	_, err = modelSvc.UpdateModelStatus(ctx, card.ID, model.StatusEnabled)
	require.NoError(t, err)

	selector := NewDefaultSelector(channelSvc, modelSvc, sysSvc)

	// Both primary entry and alias resolve to the same upstream channel model and routing policy.
	for _, entryModel := range []string{"deepseek-flash", "deepseek-v4.1-flash"} {
		candidates, err := selector.Select(ctx, &llm.Request{Model: entryModel})
		require.NoError(t, err, "entry=%s", entryModel)
		require.Len(t, candidates, 1)
		assert.Equal(t, ch.ID, candidates[0].Channel.ID)
		require.Len(t, candidates[0].Models, 1)
		assert.Equal(t, "upstream-deepseek-flash-v4", candidates[0].Models[0].ActualModel)
		require.NotNil(t, candidates[0].ModelRoutingPolicy)
		assert.Equal(t, "failover", candidates[0].ModelRoutingPolicy.LoadBalancerStrategy)
	}
}

func TestCheckApiKeyModelAccess_EntryLevelExactWhitelist(t *testing.T) {
	ctx := t.Context()

	primaryOnlyKey := &ent.APIKey{
		Name: "primary-only-key",
		Profiles: &objects.APIKeyProfiles{
			ActiveProfile: "default",
			Profiles: []objects.APIKeyProfile{
				{
					Name:     "default",
					ModelIDs: []string{"deepseek-flash"},
				},
			},
		},
	}
	aliasOnlyKey := &ent.APIKey{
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
	}

	tests := []struct {
		name        string
		apiKey      *ent.APIKey
		model       string
		expectError bool
	}{
		{
			name:        "primary-only key allows primary entry",
			apiKey:      primaryOnlyKey,
			model:       "deepseek-flash",
			expectError: false,
		},
		{
			name:        "primary-only key denies sibling alias entry",
			apiKey:      primaryOnlyKey,
			model:       "deepseek-v4.1-flash",
			expectError: true,
		},
		{
			name:        "alias-only key allows listed alias entry",
			apiKey:      aliasOnlyKey,
			model:       "deepseek-v4.1-flash",
			expectError: false,
		},
		{
			name:        "alias-only key denies unlisted primary entry",
			apiKey:      aliasOnlyKey,
			model:       "deepseek-flash",
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			middleware := checkApiKeyModelAccess(&PersistentInboundTransformer{
				state: &PersistenceState{APIKey: tt.apiKey},
			})

			res, err := middleware.OnInboundLlmRequest(ctx, &llm.Request{Model: tt.model})
			if tt.expectError {
				require.Error(t, err)
				assert.Nil(t, res)
				assert.True(t, errors.Is(err, biz.ErrInvalidModel))
			} else {
				require.NoError(t, err)
				require.NotNil(t, res)
				assert.Equal(t, tt.model, res.Model)
			}
		})
	}
}
