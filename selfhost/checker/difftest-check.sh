#!/usr/bin/env bash
#
# selfhost/checker/difftest-check.sh — Phase 45.10 differential test.
#
# Compares the stage2 (Intent) checker against stage1 `intentc check` across:
#   - examples/*.intent  (22 files; the ADR 0052 baseline corpus)
#   - selfhost/checker/check-fixtures/*.intent  (single-file diagnostics)
#   - selfhost/checker/check-projects/*/main.intent  (module-qualified diagnostics)
#
# For each file:
#   1. Run stage1: ./intentc check <file>   (stdout+stderr combined via 2>&1)
#   2. Run stage2 through intentc check --self-hosted using the prebuilt checker.
#   3. PASS iff output and exit status match.
#   4. PARSE-ERR if stage2 exits with a parse-error message (stage2 parser does
#      not support the file's constructs — no such fixture expected currently).
#
# Usage:  ./selfhost/checker/difftest-check.sh            (from anywhere)
#         make diff-checker
#
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
INTENTC="$ROOT/intentc"
CHECKER_DIR="$ROOT/selfhost/checker"
FIXTURES_DIR="$CHECKER_DIR/check-fixtures"

if [ ! -x "$INTENTC" ]; then
  echo "intentc not built; running make build..." >&2
  make -C "$ROOT" build >/dev/null 2>&1 || { echo "make build failed" >&2; exit 2; }
fi

# Build the stage2 check binary once into a temp dir.
BUILD_DIR=$(mktemp -d "${TMPDIR:-/tmp}/intent-diffcheck.XXXXXX")
trap 'rm -rf "$BUILD_DIR"' EXIT

if ! ( cd "$BUILD_DIR" && "$INTENTC" build --target rust "$CHECKER_DIR/check_main.intent" ) >"$BUILD_DIR/build.log" 2>&1; then
  echo "stage2 check_main build failed:" >&2
  tail -20 "$BUILD_DIR/build.log" >&2
  exit 2
fi
CHECKBIN="$BUILD_DIR/check_main"
if [ ! -x "$CHECKBIN" ]; then
  echo "build succeeded but binary not found at $CHECKBIN" >&2
  exit 2
fi

# Collect files: examples then fixtures.
FILES=()
while IFS= read -r f; do FILES+=("$f"); done < <(find "$ROOT/examples" -maxdepth 1 -name '*.intent' | sort)
if [ -d "$FIXTURES_DIR" ]; then
  while IFS= read -r f; do FILES+=("$f"); done < <(find "$FIXTURES_DIR" -maxdepth 1 -name '*.intent' | sort)
fi
while IFS= read -r f; do FILES+=("$f"); done < <(find "$CHECKER_DIR/check-projects" -mindepth 2 -maxdepth 2 -name main.intent | sort)
if [ "${#FILES[@]}" -eq 0 ]; then
  echo "no intent files found to test" >&2
  exit 2
fi

# Compare stage1 vs stage2 per file.
pass=0; diverge=0; parseerr=0

printf '%-50s %s\n' "FILE" "RESULT"
printf '%-50s %s\n' "----" "------"

for f in "${FILES[@]}"; do
  label=$(basename "$(dirname "$f")")/$(basename "$f")

  s1_status=0
  s2_status=0
  s1=$("$INTENTC" check "$f" 2>&1) || s1_status=$?
  s2=$(INTENT_STAGE2_CHECK="$CHECKBIN" "$INTENTC" check --self-hosted "$f" 2>&1) || s2_status=$?

  # Detect stage2 parse error (check_main exits 1 and prints "parse error: ...")
  if [[ "$s2" == parse\ error:* ]]; then
    printf '%-50s %s\n' "$label" "PARSE-ERR"
    echo "  stage2: $s2"
    parseerr=$((parseerr + 1))
    continue
  fi

  if [ "$s1" = "$s2" ] && [ "$s1_status" -eq "$s2_status" ]; then
    printf '%-50s %s\n' "$label" "PASS"
    pass=$((pass + 1))
  else
    printf '%-50s %s\n' "$label" "DIVERGE"
    if [ "$s1_status" -ne "$s2_status" ]; then
      printf '  exit status: stage1 %s, stage2 %s\n' "$s1_status" "$s2_status"
    fi
    diff <(echo "$s1") <(echo "$s2") | head -20
    diverge=$((diverge + 1))
  fi
done

total=${#FILES[@]}
echo ""
echo "Summary: $pass/$total PASS, $diverge diverged, $parseerr parse-err"

if [ "$diverge" -gt 0 ] || [ "$parseerr" -gt 0 ]; then
  exit 1
fi
exit 0
