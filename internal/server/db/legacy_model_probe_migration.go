// 职责: 在 Ent Schema.Create 之前检测并清理旧版含 model_id 列的 model_probes 聚合缓存表，避免跨方言升级添加非空 probe_key 列时失败。
// 关联文件:
//   internal/server/db/ent.go
//   internal/ent/schema/model_probe.go
//   internal/server/db/legacy_channel_type_migration.go
// 遵循的 Rules:
//   .agents/rules/database-indexes.md
//   .agents/rules/go-general.md
// 注意事项:
//   model_probes 仅为 4 天被动聚合缓存表，检测到旧结构（存在 model_id 且无 probe_key）时直接删除由后续 Schema.Create 重建，保证 SQLite/PostgreSQL/MySQL 全方言幂等安全。
package db

import (
	"context"
	"database/sql"
	"fmt"

	"entgo.io/ent/dialect"
)

func migrateLegacyModelProbes(ctx context.Context, dbDialect string, sqlDB *sql.DB) error {
	exists, err := tableExists(ctx, dbDialect, sqlDB, "model_probes")
	if err != nil {
		return fmt.Errorf("check model_probes table before migration: %w", err)
	}
	if !exists {
		return nil
	}

	hasModelID, err := tableColumnExists(ctx, dbDialect, sqlDB, "model_probes", "model_id")
	if err != nil {
		return fmt.Errorf("check model_probes.model_id column: %w", err)
	}
	hasProbeKey, err := tableColumnExists(ctx, dbDialect, sqlDB, "model_probes", "probe_key")
	if err != nil {
		return fmt.Errorf("check model_probes.probe_key column: %w", err)
	}
	if !hasModelID || hasProbeKey {
		return nil
	}

	if _, err := sqlDB.ExecContext(ctx, "DROP TABLE model_probes"); err != nil {
		return fmt.Errorf("drop legacy model_probes table before schema upgrade: %w", err)
	}
	return nil
}

func tableColumnExists(ctx context.Context, dbDialect string, sqlDB *sql.DB, table, column string) (bool, error) {
	switch dialectFamily(dbDialect) {
	case "sqlite":
		rows, err := sqlDB.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
		if err != nil {
			return false, err
		}
		defer func() { _ = rows.Close() }()

		for rows.Next() {
			var (
				cid       int
				name      string
				colType   string
				notNull   int
				dfltValue sql.NullString
				pk        int
			)
			if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
				return false, err
			}
			if name == column {
				return true, nil
			}
		}
		return false, rows.Err()
	case dialect.MySQL:
		var count int
		err := sqlDB.QueryRowContext(
			ctx,
			"SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?",
			table,
			column,
		).Scan(&count)
		return count > 0, err
	case dialect.Postgres:
		var count int
		err := sqlDB.QueryRowContext(
			ctx,
			"SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = ANY(current_schemas(false)) AND table_name = $1 AND column_name = $2",
			table,
			column,
		).Scan(&count)
		return count > 0, err
	default:
		return false, fmt.Errorf("unsupported database dialect %q", dbDialect)
	}
}
