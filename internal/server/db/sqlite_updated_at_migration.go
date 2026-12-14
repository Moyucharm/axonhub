// 职责: 启动时将 SQLite 乐观锁表中的非规范 updated_at 文本统一重写为驱动可往返匹配的 UTC 规范格式。
// 关联文件:
//   internal/server/db/ent.go
//   internal/server/biz/channel.go
//   internal/server/biz/system.go
//   internal/server/backup/restore.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   SQLite 以 TEXT 存储 DATETIME，modernc.org/sqlite 读时容忍补零小数（如 .000000000）、
//   单调时钟后缀（m=+...）、CURRENT_TIMESTAMP 等历史格式，但绑定 WHERE updated_at = ? 时
//   按 time.Time.String() 序列化并去掉末尾零，导致文本字面不等而永久触发并发更新冲突。
//   本迁移必须在读取行全部关闭后再开启写事务，避免单连接 SQLite 死锁。

package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/looplj/axonhub/internal/log"
)

// sqliteOptimisticLockTables lists tables whose rows are guarded by
// WHERE updated_at = ? compare-and-set predicates.
var sqliteOptimisticLockTables = []string{"channels", "systems"}

type pendingSQLiteUpdatedAt struct {
	id        int64
	raw       string
	canonical time.Time
}

// normalizeSQLiteUpdatedAt rewrites non-canonical updated_at strings on SQLite
// tables that use optimistic locking (WHERE updated_at = ?). On Postgres and
// MySQL/TiDB updated_at is a typed timestamp column, so this is a no-op.
func normalizeSQLiteUpdatedAt(ctx context.Context, dbDialect string, db *sql.DB) error {
	if dialectFamily(dbDialect) != "sqlite" {
		return nil
	}

	// Probe whether this SQLite connection uses the default time.Time.String()
	// serialization. When it does, rows already matching canonical.String() can
	// be skipped in memory without opening a write transaction.
	ref := time.Date(2000, 1, 2, 3, 4, 5, 123456789, time.UTC)
	var probe string
	useDefaultUTCString := db.QueryRowContext(ctx, "SELECT CAST(? AS TEXT)", ref).Scan(&probe) == nil && probe == ref.String()

	for _, table := range sqliteOptimisticLockTables {
		if err := normalizeSQLiteTableUpdatedAt(ctx, dbDialect, db, table, useDefaultUTCString); err != nil {
			return err
		}
	}

	return nil
}

func normalizeSQLiteTableUpdatedAt(
	ctx context.Context,
	dbDialect string,
	db *sql.DB,
	table string,
	useDefaultUTCString bool,
) error {
	exists, err := tableExists(ctx, dbDialect, db, table)
	if err != nil {
		return fmt.Errorf("check %s table before SQLite updated_at normalization: %w", table, err)
	}
	if !exists {
		return nil
	}

	rows, err := db.QueryContext(ctx, "SELECT id, CAST(updated_at AS TEXT), updated_at FROM "+table+" WHERE updated_at IS NOT NULL")
	if err != nil {
		return fmt.Errorf("query %s updated_at for SQLite normalization: %w", table, err)
	}

	var pending []pendingSQLiteUpdatedAt
	for rows.Next() {
		var (
			id        int64
			raw       string
			parsedVal any
		)
		if err := rows.Scan(&id, &raw, &parsedVal); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan %s updated_at for SQLite normalization: %w", table, err)
		}

		parsed, ok := parsedVal.(time.Time)
		if !ok {
			continue
		}

		canonical := parsed.UTC()
		if useDefaultUTCString && raw == canonical.String() {
			continue
		}

		pending = append(pending, pendingSQLiteUpdatedAt{
			id:        id,
			raw:       raw,
			canonical: canonical,
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate %s updated_at for SQLite normalization: %w", table, err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close %s updated_at rows before SQLite normalization: %w", table, err)
	}

	if len(pending) == 0 {
		return nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin %s SQLite updated_at normalization tx: %w", table, err)
	}
	defer func() { _ = tx.Rollback() }()

	// Pass canonical as time.Time so the active SQLite driver serializes it with
	// the exact format it will later bind in WHERE updated_at = ? predicates.
	// Guard with CAST(updated_at AS TEXT) = ? and updated_at != ? so concurrent
	// writes are never clobbered and already-matching custom formats do 0 writes.
	stmt := "UPDATE " + table + " SET updated_at = ? WHERE id = ? AND CAST(updated_at AS TEXT) = ? AND updated_at != ?"
	var rewritten int64
	for _, row := range pending {
		res, err := tx.ExecContext(ctx, stmt, row.canonical, row.id, row.raw, row.canonical)
		if err != nil {
			return fmt.Errorf("normalize %s.%d updated_at: %w", table, row.id, err)
		}
		if n, err := res.RowsAffected(); err == nil {
			rewritten += n
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s SQLite updated_at normalization: %w", table, err)
	}

	if rewritten > 0 {
		log.Info(ctx, "Normalized non-canonical SQLite updated_at values",
			log.String("table", table),
			log.Int64("affected", rewritten),
		)
	}

	return nil
}
