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
}
