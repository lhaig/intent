#!/usr/bin/env bash
# The compiler executes on the target it is reproducing.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
INTENTC="$ROOT/intentc"
COMPILER="$ROOT/selfhost/compiler/compile_main.intent"
case "${1:-}" in
  js) flags=(--target js); ext=js; label=JavaScript ;;
  wasi) flags=(--target wasm --wasi); ext=wasm; label=WebAssembly ;;
  *) echo "Usage: $0 js|wasi" >&2; exit 2 ;;
esac
WORK=$(mktemp -d "${TMPDIR:-/tmp}/intent-bootstrap-$ext.XXXXXX")
trap 'rm -rf "$WORK"' EXIT

run_tool() {
  if [ "$ext" = js ]; then
    node "$@"
  else
    node --no-warnings "$ROOT/selfhost/compiler/run-wasi.cjs" "$@"
  fi
}

mkdir -p "$WORK/stage2" "$WORK/stage3" "$WORK/check"
for stage in stage2 stage3; do
  cp "$ROOT/selfhost/compiler/run-wasi.cjs" "$WORK/$stage/"
  cat > "$WORK/$stage/run" <<'SH'
#!/bin/sh
dir=$(dirname "$0")
if [ -f "$dir/compile_main.wasm" ]; then
  exec node --no-warnings "$dir/run-wasi.cjs" "$dir/compile_main.wasm" "$@"
fi
exec node "$dir/compile_main.js" "$@"
SH
  chmod +x "$WORK/$stage/run"
done

echo "Building the Go-produced $label stage2 compiler..."
( cd "$WORK/stage2" && "$INTENTC" build "${flags[@]}" "$COMPILER" )
echo "Compiling the $label stage3 compiler with stage2..."
( cd "$WORK/stage3" && INTENT_STAGE2_COMPILE="$WORK/stage2/run" \
    "$INTENTC" build "${flags[@]}" --self-hosted "$COMPILER" )
cmp "$WORK/stage2/compile_main.$ext" "$WORK/stage3/compile_main.$ext"

entries=(
  selfhost/compiler/compile_main.intent
  selfhost/checker/check_main.intent
  selfhost/formatter/main.intent
  selfhost/linter/lint_main.intent
)
for entry in "${entries[@]}"; do
  base=$(basename "$entry" .intent)
  if [ "$base" != compile_main ]; then
    ( cd "$WORK/stage2" && "$INTENTC" build "${flags[@]}" "$ROOT/$entry" ) >/dev/null
  fi
  ( cd "$WORK/check" && INTENT_STAGE2_COMPILE="$WORK/stage3/run" \
      "$INTENTC" build "${flags[@]}" --self-hosted "$ROOT/$entry" ) >/dev/null
  cmp "$WORK/stage2/$base.$ext" "$WORK/check/$base.$ext"
  if [ "$ext" = js ]; then
    node --check "$WORK/check/$base.js"
  fi
  echo "  $entry EQUAL"
done

fixture="$ROOT/examples/hello.intent"
run_tool "$WORK/check/check_main.$ext" "$fixture" > "$WORK/checker.out"
"$INTENTC" check "$fixture" > "$WORK/checker.expected"
cmp "$WORK/checker.out" "$WORK/checker.expected"
run_tool "$WORK/check/main.$ext" "$fixture" > "$WORK/formatter.out"
cp "$fixture" "$WORK/fixture.intent"
"$INTENTC" fmt "$WORK/fixture.intent"
{ cat "$WORK/fixture.intent"; printf '\n'; } > "$WORK/formatter.expected"
cmp "$WORK/formatter.out" "$WORK/formatter.expected"
run_tool "$WORK/check/lint_main.$ext" "$fixture" > "$WORK/linter.out"
"$INTENTC" lint "$fixture" > "$WORK/linter.expected"
cmp "$WORK/linter.out" "$WORK/linter.expected"

fixture="$ROOT/selfhost/compiler/emit-fixtures/wasm_exports.intent"
run_tool "$WORK/check/main.$ext" "$fixture" > "$WORK/wide-integer.out"
grep -q 'return 9223372036854775807;' "$WORK/wide-integer.out"
(
  cd "$WORK/check"
  "$INTENTC" build --target wasm "$fixture" >/dev/null
  mv wasm_exports.wasm expected.wasm
  INTENT_STAGE2_COMPILE="$WORK/stage3/run" \
    "$INTENTC" build --target wasm --self-hosted "$fixture" >/dev/null
  cmp expected.wasm wasm_exports.wasm
  node "$ROOT/selfhost/compiler/check-wasm-exports.cjs" wasm_exports.wasm
  "$INTENTC" build --emit "$fixture" >/dev/null
  mv wasm_exports.rs expected.rs
  INTENT_STAGE2_COMPILE="$WORK/stage3/run" \
    "$INTENTC" build --emit --self-hosted "$fixture" >/dev/null
  cmp expected.rs wasm_exports.rs
)

echo "Summary: ${#entries[@]}/${#entries[@]} — $label stage3 reproduces the toolchain and its tools execute."
