// 职责: 验证 publicStatusSettings 与 updatePublicStatusSettings GraphQL 查询/变更的权限校验、局部更新、规范化持久化与事务提交后缓存失效。
// 关联文件:
//   internal/server/gql/model.resolvers.go
//   internal/server/gql/model.graphql
//   internal/server/biz/system.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
//   .agents/rules/go-general.md
package gql

import (
	"context"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestPublicStatusSettings_AuthorizationAndPersistence(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	systemService := biz.NewSystemService(biz.SystemServiceParams{Ent: client})
	resolver := &Resolver{
		client:        client,
		systemService: systemService,
	}
	query := &queryResolver{resolver}
	mutation := &mutationResolver{resolver}

	baseCtx := ent.NewContext(context.Background(), client)

	// 1. Anonymous context must be denied for both query and mutation.
	_, err := query.PublicStatusSettings(baseCtx)
	require.Error(t, err)
	_, err = mutation.UpdatePublicStatusSettings(baseCtx, biz.UpdatePublicStatusSettingsInput{
		ModelOrder: []string{"m1"},
	})
	require.Error(t, err)

	// 2. User with only read_channels must be denied both reading admin settings and mutating them.
	readerCtx := contexts.WithUser(baseCtx, &ent.User{
		ID:      1,
		IsOwner: false,
		Scopes:  []string{string(scopes.ScopeReadChannels)},
	})
	_, err = query.PublicStatusSettings(readerCtx)
	require.Error(t, err)

	_, err = mutation.UpdatePublicStatusSettings(readerCtx, biz.UpdatePublicStatusSettingsInput{
		DefaultRange: lo.ToPtr(biz.PublicStatusRange12Hours),
	})
	require.Error(t, err)

	// 3. Non-owner user with system write_channels can read defaults and save order, default range, and auto config.
	editorCtx := contexts.WithUser(baseCtx, &ent.User{
		ID:      2,
		IsOwner: false,
		Scopes:  []string{string(scopes.ScopeWriteChannels)},
	})
	defaults, err := query.PublicStatusSettings(editorCtx)
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange6Hours, defaults.DefaultRange)
	require.Empty(t, defaults.ModelOrder)
	require.False(t, defaults.Auto.Enabled)
	require.Equal(t, biz.DefaultPublicStatusAutoMaxModels, defaults.Auto.MaxModels)
	require.Equal(t, biz.DefaultPublicStatusAutoMinRequests, defaults.Auto.MinRequests)
	updated, err := mutation.UpdatePublicStatusSettings(editorCtx, biz.UpdatePublicStatusSettingsInput{
		DefaultRange: lo.ToPtr(biz.PublicStatusRange12Hours),
		ModelOrder:   []string{" gpt-b ", "gpt-a", "gpt-b", ""},
		Auto: &biz.PublicStatusAutoConfig{
			Enabled:        true,
			MaxModels:      biz.MaxPublicStatusAutoMaxModels,
			MinRequests:    5,
			ExcludedModels: []string{"OpenAI/GPT-5.6-Sol", "gpt-5.6-sol", " "},
			AliasRedirects: []biz.PublicStatusAliasRedirect{
				{From: "anthropic/sonnet-4.6", To: "claude-sonnet-4-6"},
				{From: "self", To: "openai/self"},
				{From: "a", To: "b"},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange12Hours, updated.DefaultRange)
	require.Equal(t, []string{"gpt-b", "gpt-a"}, updated.ModelOrder)
	require.True(t, updated.Auto.Enabled)
	require.Equal(t, biz.MaxPublicStatusAutoMaxModels, updated.Auto.MaxModels)
	require.Equal(t, 5, updated.Auto.MinRequests)
	require.Equal(t, []string{"gpt-5.6-sol"}, updated.Auto.ExcludedModels)
	require.Equal(t, []biz.PublicStatusAliasRedirect{
		{From: "a", To: "b"},
		{From: "self", To: "openai/self"},
		{From: "sonnet-4.6", To: "claude-sonnet-4-6"},
	}, updated.Auto.AliasRedirects)

	// 3b. Out-of-range limits, true self-redirects, cycles, and excessive modelOrder MUST fail explicitly.
	_, err = mutation.UpdatePublicStatusSettings(editorCtx, biz.UpdatePublicStatusSettingsInput{
		Auto: &biz.PublicStatusAutoConfig{
			Enabled:     true,
			MaxModels:   999,
			MinRequests: 5,
		},
	})
	require.Error(t, err)

	_, err = mutation.UpdatePublicStatusSettings(editorCtx, biz.UpdatePublicStatusSettingsInput{
		Auto: &biz.PublicStatusAutoConfig{
			Enabled:     true,
			MaxModels:   10,
			MinRequests: 0,
		},
	})
	require.Error(t, err)

	_, err = mutation.UpdatePublicStatusSettings(editorCtx, biz.UpdatePublicStatusSettingsInput{
		Auto: &biz.PublicStatusAutoConfig{
			Enabled:     true,
			MaxModels:   10,
			MinRequests: 5,
			AliasRedirects: []biz.PublicStatusAliasRedirect{
				{From: "self", To: "self"},
			},
		},
	})
	require.Error(t, err)

	_, err = mutation.UpdatePublicStatusSettings(editorCtx, biz.UpdatePublicStatusSettingsInput{
		Auto: &biz.PublicStatusAutoConfig{
			Enabled:     true,
			MaxModels:   10,
			MinRequests: 5,
			AliasRedirects: []biz.PublicStatusAliasRedirect{
				{From: "a", To: "b"},
				{From: "b", To: "a"},
			},
		},
	})
	require.Error(t, err)

	tooManyOrder := make([]string, biz.MaxPublicStatusModelOrder+1)
	for i := range tooManyOrder {
		tooManyOrder[i] = "m-" + string(rune('a'+i%26)) + "-" + lo.RandomString(6, lo.LowerCaseLettersCharset)
	}
	_, err = mutation.UpdatePublicStatusSettings(editorCtx, biz.UpdatePublicStatusSettingsInput{
		ModelOrder: tooManyOrder,
	})
	require.Error(t, err)

	// 4. Partial update (only defaultRange) must NOT overwrite existing modelOrder or auto config.
	ownerCtx := contexts.WithUser(baseCtx, &ent.User{
		ID:      3,
		IsOwner: true,
	})
	partial, err := mutation.UpdatePublicStatusSettings(ownerCtx, biz.UpdatePublicStatusSettingsInput{
		DefaultRange: lo.ToPtr(biz.PublicStatusRange3Days),
	})
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange3Days, partial.DefaultRange)
	require.Equal(t, []string{"gpt-b", "gpt-a"}, partial.ModelOrder)
	require.True(t, partial.Auto.Enabled)

	// 5. Explicit empty ModelOrder resets custom order while leaving range & auto untouched.
	resetOrder, err := mutation.UpdatePublicStatusSettings(ownerCtx, biz.UpdatePublicStatusSettingsInput{
		ModelOrder: []string{},
	})
	require.NoError(t, err)
	require.Empty(t, resetOrder.ModelOrder)
	require.Equal(t, biz.PublicStatusRange3Days, resetOrder.DefaultRange)
	require.True(t, resetOrder.Auto.Enabled)
}

func TestUpdatePublicStatusSettings_InvalidatesSystemCacheAfterTxCommit(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	systemService := biz.NewSystemService(biz.SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	mutation := &mutationResolver{&Resolver{
		client:        client,
		systemService: systemService,
	}}

	bypassCtx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	// Warm SystemService caches before transaction begins (range, order, and auto config).
	require.NoError(t, systemService.SetPublicStatusDefaultRange(bypassCtx, biz.PublicStatusRange6Hours))
	require.NoError(t, systemService.SetPublicStatusModelOrder(bypassCtx, []string{"m-old"}))
	require.NoError(t, systemService.SetPublicStatusAutoConfig(bypassCtx, biz.PublicStatusAutoConfig{Enabled: false, MaxModels: 10, MinRequests: 10}))
	_, err := systemService.PublicStatusSettings(bypassCtx)
	require.NoError(t, err)

	// Run GraphQL mutation inside an explicit transaction (mirroring entgql.Transactioner).
	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	txCtx := ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx)
	txCtx = contexts.WithUser(txCtx, &ent.User{
		ID:      10,
		IsOwner: false,
		Scopes:  []string{string(scopes.ScopeWriteChannels)},
	})

	_, err = mutation.UpdatePublicStatusSettings(txCtx, biz.UpdatePublicStatusSettingsInput{
		DefaultRange: lo.ToPtr(biz.PublicStatusRange24Hours),
		ModelOrder:   []string{"m-new"},
		Auto: &biz.PublicStatusAutoConfig{
			Enabled:     true,
			MaxModels:   8,
			MinRequests: 3,
		},
	})
	require.NoError(t, err)

	// Simulate a concurrent reader outside the tx re-populating SystemService cache with pre-commit values
	// right before the transaction commits (without opening a second SQLite connection while tx holds the lock).
	require.NoError(t, systemService.Cache.Set(bypassCtx, "system:"+biz.SystemKeyPublicStatusDefaultRange, ent.System{
		Key:   biz.SystemKeyPublicStatusDefaultRange,
		Value: string(biz.PublicStatusRange6Hours),
	}))
	require.NoError(t, systemService.Cache.Set(bypassCtx, "system:"+biz.SystemKeyPublicStatusModelOrder, ent.System{
		Key:   biz.SystemKeyPublicStatusModelOrder,
		Value: `["m-old"]`,
	}))
	require.NoError(t, systemService.Cache.Set(bypassCtx, "system:"+biz.SystemKeyPublicStatusAutoConfig, ent.System{
		Key:   biz.SystemKeyPublicStatusAutoConfig,
		Value: `{"enabled":false,"maxModels":10,"minRequests":10}`,
	}))

	// Commit must fire the after-commit hooks registered on txCtx and evict all stale cached values.
	require.NoError(t, tx.Commit())

	afterCommit, err := systemService.PublicStatusSettings(bypassCtx)
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange24Hours, afterCommit.DefaultRange)
	require.Equal(t, []string{"m-new"}, afterCommit.ModelOrder)
	require.True(t, afterCommit.Auto.Enabled)
	require.Equal(t, 8, afterCommit.Auto.MaxModels)
	require.Equal(t, 3, afterCommit.Auto.MinRequests)
}

func TestUpdatePublicStatusSettings_RollbackDoesNotPoisonSystemCache(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	systemService := biz.NewSystemService(biz.SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	mutation := &mutationResolver{&Resolver{
		client:        client,
		systemService: systemService,
	}}

	bypassCtx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	require.NoError(t, systemService.SetPublicStatusDefaultRange(bypassCtx, biz.PublicStatusRange6Hours))
	require.NoError(t, systemService.SetPublicStatusAutoConfig(bypassCtx, biz.PublicStatusAutoConfig{
		Enabled:     false,
		MaxModels:   10,
		MinRequests: 10,
	}))
	// Warm global cache with committed values.
	initial, err := systemService.PublicStatusSettings(bypassCtx)
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange6Hours, initial.DefaultRange)
	require.False(t, initial.Auto.Enabled)

	// Mutate inside a transaction that later rolls back.
	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	txCtx := ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx)
	txCtx = contexts.WithUser(txCtx, &ent.User{
		ID:      11,
		IsOwner: false,
		Scopes:  []string{string(scopes.ScopeWriteChannels)},
	})

	returned, err := mutation.UpdatePublicStatusSettings(txCtx, biz.UpdatePublicStatusSettingsInput{
		DefaultRange: lo.ToPtr(biz.PublicStatusRange3Days),
		Auto: &biz.PublicStatusAutoConfig{
			Enabled:     true,
			MaxModels:   25,
			MinRequests: 2,
		},
	})
	require.NoError(t, err)
	// Caller inside tx sees its own uncommitted writes.
	require.Equal(t, biz.PublicStatusRange3Days, returned.DefaultRange)
	require.True(t, returned.Auto.Enabled)

	// Global cache MUST NOT be populated with uncommitted values before commit.
	_, cacheErr := systemService.Cache.Get(bypassCtx, "system:"+biz.SystemKeyPublicStatusDefaultRange)
	require.Error(t, cacheErr)
	_, autoCacheErr := systemService.Cache.Get(bypassCtx, "system:"+biz.SystemKeyPublicStatusAutoConfig)
	require.Error(t, autoCacheErr)

	// Rolling back the transaction leaves committed values intact with zero cache poisoning.
	require.NoError(t, tx.Rollback())

	afterRollback, err := systemService.PublicStatusSettings(bypassCtx)
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange6Hours, afterRollback.DefaultRange)
	require.False(t, afterRollback.Auto.Enabled)
	require.Equal(t, 10, afterRollback.Auto.MaxModels)
}
