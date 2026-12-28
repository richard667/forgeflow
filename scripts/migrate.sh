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
  echo "apply: $version"
  {
    cat "$file"
    printf "\nINSERT INTO schema_migrations (version) VALUES ('%s');\n" "$version"
  } | psql "$DSN" -v ON_ERROR_STOP=1 --single-transaction
done

echo "migrations complete."
