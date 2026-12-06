// 职责: 在隔离 SQLite 中验证 rc.5 schema 升级保留自用 CPA、密钥池、渠道冷却与新增表结构。
// 关联文件:
//   internal/ent/schema/channel.go
//   internal/ent/schema/plugin_schedule.go
//   internal/ent/schema/plugin_table_storage.go
//   internal/ent/schema/request_body_chunk.go
//   internal/ent/schema/cpa_instance.go
// 注意事项:
//   旧表结构只在临时测试库中裁剪模拟 rc.4，严禁访问开发或生产数据库。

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

func TestRC5SchemaUpgradePreservesSelfHostedState(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "rc5-upgrade.db")+"?_fk=0")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	rc5NewTables := map[string]bool{
		"plugin_schedules":        true,
		"plugin_schedule_runs":    true,
		"plugin_table_operations": true,
		"plugin_table_storages":   true,
		"request_body_chunks":     true,
		"request_body_chunk_refs": true,
	}

	legacy, err := schema.CopyTables(migrate.Tables)
	require.NoError(t, err)
	legacy = slices.DeleteFunc(legacy, func(table *schema.Table) bool {
		return rc5NewTables[table.Name]
	})
	for _, table := range legacy {
		if table.Name == "channels" {
			table.Columns = slices.DeleteFunc(table.Columns, func(col *schema.Column) bool {
				return col.Name == "auto_disable_expires_at"
			})
		}
	}
	require.NoError(t, migrate.Create(ctx, client.Schema, legacy, migrate.WithForeignKeys(false)))

	instance, err := client.CPAInstance.Create().
		SetName("rc4 CPA").
		SetBaseURL("https://cpa.invalid").
		SetEncryptedSecret("encrypted-rc4-fixture").
		SetAutoManageEnabled(true).
		SetAutoResetEnabled(true).
		Save(ctx)
	require.NoError(t, err)

	retryCount := 4
	cooldown := time.Now().UTC().Add(30 * time.Minute).Truncate(time.Second)
	credentials := objects.ChannelCredentials{
		Mode:         objects.APIKeyModePool,
		APIKeys:      []string{"pool-key-1", "pool-key-2"},
		APIKeyStates: []objects.ChannelAPIKeyState{{Key: "pool-key-1", FailureCount: 2, LastErrorCode: 429}},
	}
	settings := &objects.ChannelSettings{
		APIKeyPool:      &objects.APIKeyPoolSettings{RetryCount: &retryCount},
		CodexSimulation: &objects.CodexSimulationSettings{Enabled: true},
	}

	var chID int
	err = db.QueryRowContext(
		ctx,
		`INSERT INTO channels (type, base_url, name, status, cooldown_until, auto_disable_state, credentials, disabled_api_keys, supported_models, default_test_model, policies, settings, ordering_weight, endpoints)
		 VALUES ('openai_responses', 'https://relay.invalid/v1', 'rc4 pool', 'enabled', ?, '{}', '{"mode":"pool","apiKeys":["pool-key-1","pool-key-2"],"apiKeyStates":[{"key":"pool-key-1","failureCount":2,"lastErrorCode":429}]}', '[]', '["gpt-test"]', 'gpt-test', '{"stream":"unlimited"}', '{"apiKeyPool":{"retryCount":4},"codexSimulation":{"enabled":true}}', 0, '[]')
		 RETURNING id`,
		cooldown,
	).Scan(&chID)
	require.NoError(t, err)

	scheduledExpiry := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	for i := range 2 {
		require.NoError(t, client.Schema.Create(ctx, migrate.WithForeignKeys(false), migrate.WithDropColumn(true), migrate.WithDropIndex(true)))

		gotInstance, err := client.CPAInstance.Get(ctx, instance.ID)
		require.NoError(t, err)
		require.Equal(t, "encrypted-rc4-fixture", gotInstance.EncryptedSecret)
		require.True(t, gotInstance.AutoManageEnabled)
		require.True(t, gotInstance.AutoResetEnabled)

		gotChannel, err := client.Channel.Get(ctx, chID)
		require.NoError(t, err)
		require.Equal(t, channel.TypeOpenaiResponses, gotChannel.Type)
		require.Equal(t, credentials, gotChannel.Credentials)
		require.Equal(t, settings.APIKeyPool, gotChannel.Settings.APIKeyPool)
		require.Equal(t, settings.CodexSimulation, gotChannel.Settings.CodexSimulation)
		require.NotNil(t, gotChannel.CooldownUntil)
		require.True(t, cooldown.Equal(*gotChannel.CooldownUntil))

		if i == 0 {
			gotChannel, err = client.Channel.UpdateOneID(chID).
				SetAutoDisableExpiresAt(scheduledExpiry).
				SetPolicies(objects.ChannelPolicies{
					Stream:           objects.CapabilityPolicyUnlimited,
					ScheduledDisable: &objects.ChannelScheduledDisable{DisableCron: "0 2 * * *", ReenableMode: "opposite"},
				}).
				Save(ctx)
			require.NoError(t, err)
		}
		require.NotNil(t, gotChannel.AutoDisableExpiresAt)
		require.True(t, scheduledExpiry.Equal(*gotChannel.AutoDisableExpiresAt))
		require.NotNil(t, gotChannel.Policies.ScheduledDisable)

		for tableName := range rc5NewTables {
			var count int
			require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", tableName).Scan(&count))
			require.Equal(t, 1, count, tableName)
		}
	}
}
