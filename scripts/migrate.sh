#!/usr/bin/env bash
set -euo pipefail

# 幂等数据库迁移脚本：通过 schema_migrations 表记录已执行的 SQL 文件，单文件与版本登记在同一事务内原子提交。
DSN="${FORGEFLOW_DB_DSN:-postgres://postgres:postgres@127.0.0.1:5433/forgeflow?sslmode=disable}"
MIGRATIONS_DIR="$(cd "$(dirname "$0")/.." && pwd)/dal/migrations"

if ! command -v psql >/dev/null 2>&1; then
  echo "error: psql is required to run migrations" >&2
  exit 1
fi

psql "$DSN" -v ON_ERROR_STOP=1 <<'SQL'
CREATE TABLE IF NOT EXISTS schema_migrations (
    version TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
SQL

for file in "$MIGRATIONS_DIR"/*.sql; do
  [ -e "$file" ] || continue
  version="$(basename "$file")"
  if grep -qiE '^\s*--\s*\+goose\s+down\b' "$file"; then
    echo "error: migration $version must not contain '-- +goose Down' (forward-only migrations)" >&2
    exit 1
  fi
  applied="$(psql "$DSN" -tAc "SELECT 1 FROM schema_migrations WHERE version = '$version'")"
  if [ "$applied" = "1" ]; then
    echo "skip: $version (already applied)"
    continue
  fi
  # R46: 应用 0010 原地互斥唯一索引前扫描历史冲突记录并列出具体 Run ID，由运维显式决定保留或取消，避免静默删历史或半途回滚。
  if [ "$version" = "0010_p0_hardening.sql" ]; then
    conflicts="$(psql "$DSN" -tA -F '|' -c "
      SELECT worker_id, workspace_dir, string_agg(id::text, ',' ORDER BY id) AS run_ids, COUNT(*)
      FROM workflow_runs
      WHERE worker_id IS NOT NULL
        AND workspace_mode = 'in_place'
        AND workspace_dir <> ''
        AND status IN (1, 2, 3, 7)
      GROUP BY worker_id, workspace_dir
      HAVING COUNT(*) > 1;
    ")"
    if [ -n "$conflicts" ]; then
      echo "error: cannot apply $version because duplicate active in_place workflow_runs exist:" >&2
      echo "  worker_id | workspace_dir | conflicting_run_ids | count" >&2
      echo "$conflicts" | sed 's/^/  /' >&2
      echo "action required: cancel or finish duplicate active runs via POST /api/v1/runs/:id/cancel (or mark obsolete runs status=6 cancelled) so at most one active in_place run remains per (worker_id, workspace_dir), then re-run scripts/migrate.sh." >&2
      exit 1
    fi
  fi
  echo "apply: $version"
  {
    cat "$file"
    printf "\nINSERT INTO schema_migrations (version) VALUES ('%s');\n" "$version"
  } | psql "$DSN" -v ON_ERROR_STOP=1 --single-transaction
done

echo "migrations complete."
