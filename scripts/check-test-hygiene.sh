#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

fail=0

go_pkg_limit() {
  case "$1" in
    internal/workflow|internal/httpapi|internal/runtime) echo 6 ;;
    *) echo 4 ;;
  esac
}

echo "Checking Go test file limits (default <=4, core <=6)..."
while IFS= read -r dir; do
  count=$(find "$dir" -maxdepth 1 -name '*_test.go' | wc -l | tr -d ' ')
  [ "$count" -eq 0 ] && continue
  limit=$(go_pkg_limit "$dir")
  if [ "$count" -gt "$limit" ]; then
    printf "  FAIL  %-32s %2d test files (limit %d)\n" "$dir" "$count" "$limit"
    fail=1
  else
    printf "  ok    %-32s %2d / %d\n" "$dir" "$count" "$limit"
  fi
done < <(find cmd internal -type d 2>/dev/null | sort)

echo "Checking web test file limit (<=6)..."
web_count=$(find web/tests -maxdepth 1 -name '*.test.mjs' 2>/dev/null | wc -l | tr -d ' ')
if [ "$web_count" -gt 6 ]; then
  printf "  FAIL  %-32s %2d test files (limit 6)\n" "web/tests" "$web_count"
  fail=1
else
  printf "  ok    %-32s %2d / 6\n" "web/tests" "$web_count"
fi

if [ "$fail" -ne 0 ]; then
  echo "Test hygiene check FAILED: consolidate *_test.go / *.test.mjs files into topic suites (see AGENTS.md section 4)." >&2
  exit 1
fi

echo "Test hygiene check PASSED."
