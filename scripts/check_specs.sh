#!/usr/bin/env bash
set -euo pipefail

# 校验 docs/specs/ 与 conformance/ 的一一对应关系、Spec 结构完整性、
# 基于 Go AST 的 B*/E* 双向引用覆盖以及 README.md 索引一致性。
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

tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT
tmp_readme="$tmp_dir/README.md"
ast_bin="$tmp_dir/check_specs_ast"

# 编译零依赖 Go AST 校验器（仅依赖 Go 标准库，彻底排除注释、字符串与空赋值绕过）
(cd "$ROOT_DIR" && go build -o "$ast_bin" ./scripts/check_specs_ast)

cat >"$tmp_readme" <<'EOF'
# Specs Index

> 由 `scripts/check_specs.sh --fix` 自动生成，请勿手改状态列。

| 编号 | 标题 | 状态 |
|---|---|---|
EOF

# 1. 遍历所有 spec 文件：校验必填结构、生成索引行、校验映射与 AST 双向编号覆盖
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

  # 1a. 校验 Spec 模板必备章节与 Errors 静态/运行时分段
  for heading in "## Status" "## Scope" "## Goal" "## Behavior" "## Errors" "## Examples" "## Conformance"; do
    if ! grep -qx "$heading" "$spec_file"; then
      echo "ERROR: $base.md missing required section '$heading'" >&2
      errors=$((errors + 1))
    fi
  done
  if ! grep -q '^### 校验与入参错误' "$spec_file" || ! grep -q '^### 运行时' "$spec_file"; then
    echo "ERROR: $base.md ## Errors must separate '### 校验与入参错误' and '### 运行时...' subsections" >&2
    errors=$((errors + 1))
  fi

  if [ "$status" = "Not implemented" ]; then
    if ! printf '%s\n' "$conf_section" | grep -q 'none yet'; then
      echo "ERROR: $base.md has Status 'Not implemented' but ## Conformance does not say 'none yet'" >&2
      errors=$((errors + 1))
    fi
    continue
  fi

  # 1b. 非 Not implemented：校验 conformance 目录或显式路径存在，并校验显式引用的路径均有效
  target_conf=""
  if [ -d "$expected_conf_dir" ]; then
    target_conf="$expected_conf_dir"
  fi
  explicit_paths="$(printf '%s\n' "$conf_section" | grep -oE 'conformance/[^)`" ]+' || true)"
  for rel in $explicit_paths; do
    if [ ! -e "$ROOT_DIR/$rel" ]; then
      echo "ERROR: $base.md references missing conformance path: $rel" >&2
      errors=$((errors + 1))
    elif [ -z "$target_conf" ]; then
      target_conf="$ROOT_DIR/$rel"
    fi
  done
  if [ -z "$target_conf" ]; then
    echo "ERROR: $base.md missing conformance directory $conf_slug/ and no valid explicit path in ## Conformance" >&2
    errors=$((errors + 1))
    continue
  fi

  # 1c. 通过 Go AST 提取真实执行的 TestSpecNNN_ 函数名与表驱动 spec: "ID"
  if ! ref_ids="$("$ast_bin" -num "$num" -target "$target_conf")"; then
    errors=$((errors + 1))
    continue
  fi

  ids="$(grep -oE '\*\*[BE][0-9]+\*\*' "$spec_file" | tr -d '*' | sort -u || true)"
  for id in $ids; do
    if ! printf '%s\n' "$ref_ids" | grep -qx "$id"; then
      echo "ERROR: $base.md defines $id but no conformance test in $target_conf references it (AST check)" >&2
      errors=$((errors + 1))
    fi
  done

  for rid in $ref_ids; do
    if ! printf '%s\n' "$ids" | grep -qx "$rid"; then
      echo "ERROR: $target_conf references unknown spec ID $rid not defined in $base.md (AST check)" >&2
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
