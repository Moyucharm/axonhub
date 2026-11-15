// 职责: 在隔离 SQLite 中验证 rc.4 schema 升级保留自用 CPA、密钥池和渠道冷却。
// 关联文件:
//
//	internal/ent/schema/trace.go
//	internal/ent/schema/plugin.go
//	internal/ent/schema/plugin_storage.go
//	internal/ent/schema/cpa_instance.go
//
// 注意事项: 旧表结构只在测试副本中裁剪，不访问开发或生产数据库。
package ent_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/migrate"
	_ "github.com/looplj/axonhub/internal/ent/runtime"
	"github.com/looplj/axonhub/internal/objects"
	_ "github.com/looplj/axonhub/internal/pkg/sqlite"
)

func TestRC4SchemaUpgradePreservesSelfHostedState(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "rc4-upgrade.db")+"?_fk=0")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	legacy, err := schema.CopyTables(migrate.Tables)
	require.NoError(t, err)
	legacy = slices.DeleteFunc(legacy, func(table *schema.Table) bool {
		return table.Name == "plugins" || table.Name == "plugin_storages"
	})
	for _, table := range legacy {
		if table.Name == "traces" {
			isNewColumn := func(column *schema.Column) bool { return column.Name == "last_request_at" }
			table.Columns = slices.DeleteFunc(table.Columns, isNewColumn)
			table.Indexes = slices.DeleteFunc(table.Indexes, func(index *schema.Index) bool {
				return slices.ContainsFunc(index.Columns, isNewColumn)
			})
		}
		if table.Name == "provider_quota_status" {
			for _, column := range table.Columns {
				if column.Name == "provider_type" {
					column.Enums = slices.DeleteFunc(column.Enums, func(value string) bool { return value == "deepseek" })
				}
			}
		}
	}
	require.NoError(t, migrate.Create(ctx, client.Schema, legacy, migrate.WithForeignKeys(false)))

	instance, err := client.CPAInstance.Create().SetName("existing CPA").SetBaseURL("https://cpa.invalid").
		SetEncryptedSecret("encrypted-test-fixture").SetAutoManageEnabled(true).SetAutoResetEnabled(true).Save(ctx)
	require.NoError(t, err)
	retryCount := 3
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	credentials := objects.ChannelCredentials{
		Mode: objects.APIKeyModePool, APIKeys: []string{"fixture-key-a", "fixture-key-b"},
		APIKeyStates: []objects.ChannelAPIKeyState{{Key: "fixture-key-a", FailureCount: 2}},
	}
	settings := &objects.ChannelSettings{APIKeyPool: &objects.APIKeyPoolSettings{RetryCount: &retryCount}}
	ch, err := client.Channel.Create().SetName("existing pool").SetType(channel.TypeOpenai).
		SetBaseURL("https://provider.invalid").SetCredentials(credentials).SetSupportedModels([]string{"model"}).
		SetDefaultTestModel("model").SetSettings(settings).SetCooldownUntil(until).Save(ctx)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO traces (id, trace_id, project_id) VALUES (1, 'legacy-trace', 1)`)
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, client.Schema.Create(ctx, migrate.WithForeignKeys(false), migrate.WithDropColumn(true), migrate.WithDropIndex(true)))
		gotInstance, err := client.CPAInstance.Get(ctx, instance.ID)
		require.NoError(t, err)
		require.Equal(t, "encrypted-test-fixture", gotInstance.EncryptedSecret)
		require.True(t, gotInstance.AutoManageEnabled)
		require.True(t, gotInstance.AutoResetEnabled)
		gotChannel, err := client.Channel.Get(ctx, ch.ID)
		require.NoError(t, err)
		require.Equal(t, credentials, gotChannel.Credentials)
		require.Equal(t, settings, gotChannel.Settings)
		require.NotNil(t, gotChannel.CooldownUntil)
		require.True(t, until.Equal(*gotChannel.CooldownUntil))
		trace, err := client.Trace.Get(ctx, 1)
		require.NoError(t, err)
		require.Equal(t, "legacy-trace", trace.TraceID)
		require.True(t, time.Date(1970, 1, 2, 0, 0, 0, 0, time.UTC).Equal(trace.LastRequestAt))
		for _, name := range []string{"plugins", "plugin_storages", "traces_by_project_id_last_request_at"} {
			var count int
			require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE name = ?", name).Scan(&count))
			require.Equal(t, 1, count, name)
		}
	}
}
