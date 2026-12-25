// 职责: 验证旧版含历史数据的 model_probes(model_id) 表可无 panic 升级至新版 probe_key 结构且二次启动幂等保留数据。
// 关联文件:
//   internal/server/db/legacy_model_probe_migration.go
//   internal/server/db/ent.go
//   internal/ent/schema/model_probe.go
// 遵循的 Rules:
//   .agents/rules/database-indexes.md
//   .agents/rules/go-general.md
package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/modelprobe"
)

func TestMigrateLegacyModelProbes_UpgradesPopulatedLegacyTableAndIsIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-model-probes.db")

	rawDB, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)

	// Seed legacy model_probes schema with multiple rows sharing the same timestamp (would collide on empty probe_key).
	_, err = rawDB.ExecContext(context.Background(), `
CREATE TABLE model_probes (
    id integer NOT NULL PRIMARY KEY AUTOINCREMENT,
    model_id integer NOT NULL,
    total_request_count integer NOT NULL,
    success_request_count integer NOT NULL,
    avg_tokens_per_second real NULL,
    avg_time_to_first_token_ms real NULL,
    timestamp integer NOT NULL
);
CREATE UNIQUE INDEX model_probes_by_model_id_timestamp ON model_probes (model_id, timestamp);
INSERT INTO model_probes (model_id, total_request_count, success_request_count, timestamp) VALUES (1, 10, 9, 1798170900);
INSERT INTO model_probes (model_id, total_request_count, success_request_count, timestamp) VALUES (2, 5, 5, 1798170900);
`)
	require.NoError(t, err)
	require.NoError(t, rawDB.Close())

	// First startup migrates legacy model_probes and recreates with probe_key without panicking.
	client := NewEntClient(Config{
		Dialect: "sqlite3",
		DSN:     dbPath,
	})

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	created, err := client.ModelProbe.Create().
		SetProbeKey("card:1").
		SetTotalRequestCount(8).
		SetSuccessRequestCount(8).
		SetTimestamp(1798171200).
		Save(ctx)
	require.NoError(t, err)
	require.Equal(t, "card:1", created.ProbeKey)
	require.NoError(t, client.Close())

	// Second startup must be idempotent and preserve existing probe_key rows.
	client2 := NewEntClient(Config{
		Dialect: "sqlite3",
		DSN:     dbPath,
	})
	defer func() { _ = client2.Close() }()

	ctx2 := authz.WithTestBypass(ent.NewContext(context.Background(), client2))
	rows, err := client2.ModelProbe.Query().Where(modelprobe.ProbeKeyEQ("card:1")).All(ctx2)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, 8, rows[0].TotalRequestCount)

	// Direct column check confirms model_id is gone and probe_key is present.
	verifyDB, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	defer func() { _ = verifyDB.Close() }()
	hasModelID, err := tableColumnExists(context.Background(), dialect.SQLite, verifyDB, "model_probes", "model_id")
	require.NoError(t, err)
	hasProbeKey, err := tableColumnExists(context.Background(), dialect.SQLite, verifyDB, "model_probes", "probe_key")
	require.NoError(t, err)
	require.False(t, hasModelID)
	require.True(t, hasProbeKey)
}
