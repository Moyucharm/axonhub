// 职责: 验证 updatePublicStatusModelOrder GraphQL 变更的权限校验与排序持久化。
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

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestUpdatePublicStatusModelOrder_AuthorizationAndPersistence(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	systemService := biz.NewSystemService(biz.SystemServiceParams{Ent: client})
	mutation := &mutationResolver{&Resolver{
		client:        client,
		systemService: systemService,
	}}

	baseCtx := ent.NewContext(context.Background(), client)

	// 1. Anonymous context must be denied.
	ok, err := mutation.UpdatePublicStatusModelOrder(baseCtx, []string{"m1"})
	require.Error(t, err)
	require.False(t, ok)

	// 2. User with only read_channels must be denied.
	readerCtx := contexts.WithUser(baseCtx, &ent.User{
		ID:      1,
		IsOwner: false,
		Scopes:  []string{string(scopes.ScopeReadChannels)},
	})
	ok, err = mutation.UpdatePublicStatusModelOrder(readerCtx, []string{"m1"})
	require.Error(t, err)
	require.False(t, ok)

	// 3. Non-owner user with system write_channels (even without write_settings) can save order.
	editorCtx := contexts.WithUser(baseCtx, &ent.User{
		ID:      2,
		IsOwner: false,
		Scopes:  []string{string(scopes.ScopeWriteChannels)},
	})
	ok, err = mutation.UpdatePublicStatusModelOrder(editorCtx, []string{" gpt-b ", "gpt-a", "gpt-b", ""})
	require.NoError(t, err)
	require.True(t, ok)

	saved, err := systemService.PublicStatusModelOrder(authz.WithTestBypass(baseCtx))
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-b", "gpt-a"}, saved)

	// 4. Owner can reset order to empty slice.
	ownerCtx := contexts.WithUser(baseCtx, &ent.User{
		ID:      3,
		IsOwner: true,
	})
	ok, err = mutation.UpdatePublicStatusModelOrder(ownerCtx, []string{})
	require.NoError(t, err)
	require.True(t, ok)

	savedAfterReset, err := systemService.PublicStatusModelOrder(authz.WithTestBypass(baseCtx))
	require.NoError(t, err)
	require.Empty(t, savedAfterReset)

	// 5. Default range mutation enforces the same system write_channels scope.
	ok, err = mutation.UpdatePublicStatusDefaultRange(baseCtx, biz.PublicStatusRange6Hours)
	require.Error(t, err)
	require.False(t, ok)

	ok, err = mutation.UpdatePublicStatusDefaultRange(readerCtx, biz.PublicStatusRange6Hours)
	require.Error(t, err)
	require.False(t, ok)

	ok, err = mutation.UpdatePublicStatusDefaultRange(editorCtx, biz.PublicStatusRange6Hours)
	require.NoError(t, err)
	require.True(t, ok)
	savedRange, err := systemService.PublicStatusDefaultRange(authz.WithTestBypass(baseCtx))
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange6Hours, savedRange)

	ok, err = mutation.UpdatePublicStatusDefaultRange(ownerCtx, biz.PublicStatusRange3Days)
	require.NoError(t, err)
	require.True(t, ok)
	savedRange, err = systemService.PublicStatusDefaultRange(authz.WithTestBypass(baseCtx))
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange3Days, savedRange)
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

	// Warm SystemService caches before transaction begins (both order and default range).
	require.NoError(t, systemService.SetPublicStatusDefaultRange(bypassCtx, biz.PublicStatusRange6Hours))
	require.NoError(t, systemService.SetPublicStatusModelOrder(bypassCtx, []string{"m-old"}))
	gotRange, err := systemService.PublicStatusDefaultRange(bypassCtx)
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange6Hours, gotRange)
	gotOrder, err := systemService.PublicStatusModelOrder(bypassCtx)
	require.NoError(t, err)
	require.Equal(t, []string{"m-old"}, gotOrder)

	// Run GraphQL mutations inside an explicit transaction (mirroring entgql.Transactioner).
	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	txCtx := ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx)
	txCtx = contexts.WithUser(txCtx, &ent.User{
		ID:      10,
		IsOwner: false,
		Scopes:  []string{string(scopes.ScopeWriteChannels)},
	})

	ok, err := mutation.UpdatePublicStatusDefaultRange(txCtx, biz.PublicStatusRange24Hours)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = mutation.UpdatePublicStatusModelOrder(txCtx, []string{"m-new"})
	require.NoError(t, err)
	require.True(t, ok)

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

	cachedBeforeCommitRange, err := systemService.Cache.Get(bypassCtx, "system:"+biz.SystemKeyPublicStatusDefaultRange)
	require.NoError(t, err)
	require.Equal(t, string(biz.PublicStatusRange6Hours), cachedBeforeCommitRange.Value)

	// Commit must fire the after-commit hooks registered on txCtx and evict the stale cached values.
	require.NoError(t, tx.Commit())

	afterCommitRange, err := systemService.PublicStatusDefaultRange(bypassCtx)
	require.NoError(t, err)
	require.Equal(t, biz.PublicStatusRange24Hours, afterCommitRange)

	afterCommitOrder, err := systemService.PublicStatusModelOrder(bypassCtx)
	require.NoError(t, err)
	require.Equal(t, []string{"m-new"}, afterCommitOrder)
}
