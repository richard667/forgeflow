#!/usr/bin/env bash
set -euo pipefail

# 校验 docs/specs/ 与 conformance/ 的一一对应关系、条目编号引用以及 README.md 索引一致性。
# 用法：
#   ./scripts/check_specs.sh        # 只读校验（CI 使用）
#   ./scripts/check_specs.sh --fix  # 重新生成 docs/specs/README.md 并校验

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
SPECS_DIR="$ROOT_DIR/docs/specs"
CONF_DIR="$ROOT_DIR/conformance"
README_FILE="$SPECS_DIR/README.md"
FIX_MODE=0

if [ "${1:-}" = "--fix" ]; then
  FIX_MODE=1
fi

errors=0

tmp_readme="$(mktemp)"
trap 'rm -f "$tmp_readme"' EXIT

cat >"$tmp_readme" <<'EOF'
# Specs Index

> 由 `scripts/check_specs.sh --fix` 自动生成，请勿手改状态列。

| 编号 | 标题 | 状态 |
|---|---|---|
EOF

# 1. 遍历所有 spec 文件：生成索引行 + 校验映射与编号引用
for spec_file in "$SPECS_DIR"/[0-9][0-9][0-9]-*.md; do
  [ -e "$spec_file" ] || continue
  base="$(basename "$spec_file" .md)"
  num="${base%%-*}"
  slug="${base#*-}"
  conf_slug="spec${num}_${slug//-/_}"
  expected_conf_dir="$CONF_DIR/$conf_slug"

  title="$(awk 'NR==1{sub(/^# Spec: */, ""); print; exit}' "$spec_file")"
  status="$(awk '/^## Status/{getline; print; exit}' "$spec_file")"
  conf_section="$(awk '/^## Conformance/{flag=1; next} /^## /{flag=0} flag{print}' "$spec_file")"

  printf '| [%s](%s.md) | %s | %s |\n' "$num" "$base" "$title" "$status" >>"$tmp_readme"

  if [ "$status" = "Not implemented" ]; then
    if ! printf '%s\n' "$conf_section" | grep -q 'none yet'; then
      echo "ERROR: $base.md has Status 'Not implemented' but ## Conformance does not say 'none yet'" >&2
      errors=$((errors + 1))
    fi
    continue
  fi

  # 非 Not implemented：校验 conformance 目录或显式路径存在
  target_conf=""
  if [ -d "$expected_conf_dir" ]; then
    target_conf="$expected_conf_dir"
  else
    explicit_rel="$(printf '%s\n' "$conf_section" | grep -oE 'conformance/[^)`" ]+' | head -n 1 || true)"
    if [ -n "$explicit_rel" ] && [ -e "$ROOT_DIR/$explicit_rel" ]; then
      target_conf="$ROOT_DIR/$explicit_rel"
    else
      echo "ERROR: $base.md missing conformance directory $conf_slug/ and no valid explicit path in ## Conformance" >&2
      errors=$((errors + 1))
      continue
    fi
  fi

  # 校验每条 B*/E* 编号在 conformance 测试中至少被引用一次
  ids="$(grep -oE '\*\*[BE][0-9]+\*\*' "$spec_file" | tr -d '*' | sort -u || true)"
  for id in $ids; do
    if ! grep -rqE "(TestSpec${num}_${id}_|spec:[[:space:]]*\"${id}\")" "$target_conf"; then
      echo "ERROR: $base.md defines $id but no conformance test in $target_conf references it" >&2
      errors=$((errors + 1))
    fi
  done
done

# 2. 反向校验：每个 conformance/specNNN_* 必须有对应 spec
for cdir in "$CONF_DIR"/spec[0-9][0-9][0-9]_*; do
  [ -d "$cdir" ] || continue
  cbase="$(basename "$cdir")"
  rest="${cbase#spec}"
  cnum="${rest%%_*}"
  cslug="${rest#*_}"
  expected_spec="$SPECS_DIR/${cnum}-${cslug//_/-}.md"
  if [ ! -f "$expected_spec" ]; then
    echo "ERROR: conformance/$cbase has no matching spec $expected_spec" >&2
    errors=$((errors + 1))
  fi
done

# 3. 校验或更新 docs/specs/README.md
if [ "$FIX_MODE" -eq 1 ]; then
  cp "$tmp_readme" "$README_FILE"
  echo "updated: docs/specs/README.md"
else
  if ! diff -u "$README_FILE" "$tmp_readme" >/dev/null 2>&1; then
    echo "ERROR: docs/specs/README.md is out of date; run './scripts/check_specs.sh --fix'" >&2
    diff -u "$README_FILE" "$tmp_readme" >&2 || true
    errors=$((errors + 1))
  fi
fi

if [ "$errors" -gt 0 ]; then
  exit 1
fi

echo "specs check passed."
