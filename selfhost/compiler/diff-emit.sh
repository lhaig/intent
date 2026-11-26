#!/usr/bin/env bash
#
# selfhost/compiler/diff-emit.sh — Phase 55 / ADR 0059 byte-equal emit gate.
#
# The compiler counterpart to diff-checker / selfcheck-formatter: for each corpus
# file, verify the stage2 (Intent) compiler emits a byte-equal artifact with stage1:
#
#     intentc build --emit <f>                 (stage1, Go backend -> <base>.rs)
#     intentc build --emit --self-hosted <f>   (stage2, Intent -> <base>.rs)
#
# The stage2 emitter must be COMPLETE for every construct it claims (unlike the
# sound-but-incomplete checker), so the corpus only holds programs whose every
# construct is supported. It starts at 1/1 (hello.intent) and grows per slice as
# constructs land. A divergence fails the gate.
#
# Multi-file programs (e.g. examples/multi_file/main.intent) route through
# lower_all/generate_all: the Go harness (stage2CompilePaths) passes the import
# closure in topological order and the stage2 binary lowers+emits all modules.
#
# Both emits write into the current directory, so each file is emitted
# in its own temp dir (stage1 output moved aside before the stage2 run). The
# stage2 compiler binary is built once and passed via INTENT_STAGE2_COMPILE so
# the emits can run from a temp cwd (keeping the repo root clean).
#
# Usage:  ./selfhost/compiler/diff-emit.sh [rust|js|wasm] (from anywhere)
#         make diff-emit, make diff-emit-js, or make diff-emit-wasm
#
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
cd "$ROOT"
INTENTC="$ROOT/intentc"
TARGET=${1:-rust}
case "$TARGET" in
  rust) EXT=rs ;;
  js) EXT=js ;;
  wasm) EXT=wasm ;;
  *) echo "Invalid emit target: $TARGET" >&2; exit 2 ;;
esac

if [ ! -x "$INTENTC" ]; then
  echo "intentc not built; running make build..." >&2
  make build >/dev/null 2>&1 || { echo "make build failed" >&2; exit 2; }
fi

# Byte-equal emit corpus: programs whose every construct the stage2 emitter fully
# supports. GROW THIS LIST as each construct slice lands (mirror TESTED_EXAMPLES).
CORPUS=(
  "examples/hello.intent"
  "examples/divergence_demo.intent"
  "examples/fibonacci.intent"
  "examples/target_specific_demo.intent"
  "examples/array_sum.intent"
  "examples/verify_example.intent"
  "examples/sorted_check.intent"
  "examples/closure_demo.intent"
  "examples/result_option.intent"
  "examples/try_operator.intent"
  "examples/error_handling.intent"
  "examples/io_demo.intent"
  "examples/enum_basic.intent"
  "examples/shape_area.intent"
  "examples/bank_account.intent"
  "examples/js_demo.intent"
  "examples/map_demo.intent"
  "examples/async_demo.intent"
  "examples/task_queue.intent"
  "examples/handler_trait.intent"
  "examples/char_string_demo.intent"
  "examples/generic_stack.intent"
  "selfhost/compiler/emit-fixtures/generic_fn.intent"
  "examples/multi_file/main.intent"
  "selfhost/compiler/emit-fixtures/multimod_entity/main.intent"
  "selfhost/compiler/emit-fixtures/multimod_enum/main.intent"
  "selfhost/compiler/emit-fixtures/multimod_generic/main.intent"
  "selfhost/compiler/emit-fixtures/multimod_qualified/main.intent"
  "selfhost/compiler/emit-fixtures/multimod_unqualified/main.intent"
  "selfhost/compiler/emit-fixtures/let_locals.intent"
  "selfhost/compiler/emit-fixtures/binops.intent"
  "selfhost/compiler/emit-fixtures/control_flow.intent"
  "selfhost/compiler/emit-fixtures/functions.intent"
  "selfhost/compiler/emit-fixtures/strings.intent"
  "selfhost/compiler/emit-fixtures/arrays.intent"
  "selfhost/compiler/emit-fixtures/unary.intent"
  "selfhost/compiler/emit-fixtures/quantifiers.intent"
  "selfhost/compiler/emit-fixtures/postcondition_returns.intent"
  "selfhost/compiler/emit-fixtures/try_op.intent"
)
if [ "$TARGET" = js ]; then
  CORPUS+=("examples/packages/app_pkg/main.intent" "examples/attractor/llm.intent")
elif [ "$TARGET" = wasm ]; then
  CORPUS=(
    "examples/multi_file/main.intent"
    "examples/multi_file/math.intent"
    "selfhost/compiler/emit-fixtures/binops.intent"
    "selfhost/compiler/emit-fixtures/control_flow.intent"
    "selfhost/compiler/emit-fixtures/functions.intent"
    "selfhost/compiler/emit-fixtures/generic_fn.intent"
    "selfhost/compiler/emit-fixtures/let_locals.intent"
    "selfhost/compiler/emit-fixtures/strings.intent"
    "selfhost/compiler/emit-fixtures/unary.intent"
    "selfhost/compiler/emit-fixtures/wasm_exports.intent"
  )
fi

# Build the stage2 compiler binary once; reuse it across corpus files.
BUILD_DIR=$(mktemp -d "${TMPDIR:-/tmp}/intent-diff-emit.XXXXXX")
trap 'rm -rf "$BUILD_DIR"' EXIT
if ! ( cd "$BUILD_DIR" && "$INTENTC" build --target rust "$ROOT/selfhost/compiler/compile_main.intent" ) >"$BUILD_DIR/build.log" 2>&1; then
  echo "stage2 compiler build failed:" >&2
  tail -20 "$BUILD_DIR/build.log" >&2
  exit 2
fi
if [ ! -x "$BUILD_DIR/compile_main" ]; then
  echo "build succeeded but binary not found at $BUILD_DIR/compile_main" >&2
  exit 2
fi
export INTENT_STAGE2_COMPILE="$BUILD_DIR/compile_main"

fail=0
pass=0
for f in "${CORPUS[@]}"; do
  base=$(basename "$f" .intent)
  work=$(mktemp -d "${TMPDIR:-/tmp}/intent-emit-$base.XXXXXX")
  output="$work/$base.$EXT"
  if ! ( cd "$work" && "$INTENTC" build --target "$TARGET" --emit "$ROOT/$f" ) >/dev/null 2>&1 || [ ! -f "$output" ]; then
    printf '%-32s %s\n' "$f" "STAGE1-EMIT-ERR"
    fail=1
    rm -rf "$work"
    continue
  fi
  mv "$output" "$work/stage1.$EXT"
  if ! ( cd "$work" && "$INTENTC" build --target "$TARGET" --emit --self-hosted "$ROOT/$f" ) >/dev/null 2>&1 || [ ! -f "$output" ]; then
    printf '%-32s %s\n' "$f" "STAGE2-EMIT-ERR"
    fail=1
    rm -rf "$work"
    continue
  fi
  if cmp -s "$work/stage1.$EXT" "$output"; then
    if [ "$TARGET" = wasm ] && ! node -e 'new WebAssembly.Module(require("node:fs").readFileSync(process.argv[1]))' "$output"; then
      printf '%-32s %s\n' "$f" "INVALID-WASM"
      fail=1
    else
      printf '%-32s %s\n' "$f" "EQUAL"
      pass=$((pass + 1))
    fi
  else
    printf '%-32s %s\n' "$f" "DIVERGE"
    diff "$work/stage1.$EXT" "$output" | head -30
    fail=1
  fi
  rm -rf "$work"
done

echo ""
if [ "$fail" -ne 0 ]; then
  echo "Summary: byte-equal emit gate FAILED (stage2 emit diverges from stage1)" >&2
  exit 1
fi
echo "Summary: $pass/${#CORPUS[@]} EQUAL — stage2 emit matches stage1 byte-for-byte"
exit 0
