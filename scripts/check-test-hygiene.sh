#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

MAX_GO_TEST_LOC=6500
fail=0

go_pkg_limit() {
  case "$1" in
    internal/workflow|internal/httpapi|internal/runtime) echo 3 ;;
    *) echo 2 ;;
  esac
}

echo "Checking Go test file limits (default <=2, core <=3) and total LOC (<=${MAX_GO_TEST_LOC})..."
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

total_go_loc=$(find cmd internal -name '*_test.go' -print0 2>/dev/null | xargs -0 wc -l 2>/dev/null | tail -n 1 | awk '{print $1+0}')
if [ "$total_go_loc" -gt "$MAX_GO_TEST_LOC" ]; then
  printf "  FAIL  %-32s %d lines (limit %d)\n" "ALL Go *_test.go LOC" "$total_go_loc" "$MAX_GO_TEST_LOC"
  fail=1
else
  printf "  ok    %-32s %d / %d lines\n" "ALL Go *_test.go LOC" "$total_go_loc" "$MAX_GO_TEST_LOC"
fi

echo "Checking web test file limit (<=3)..."
web_count=$(find web/tests -maxdepth 1 -name '*.test.mjs' 2>/dev/null | wc -l | tr -d ' ')
if [ "$web_count" -gt 3 ]; then
  printf "  FAIL  %-32s %2d test files (limit 3)\n" "web/tests" "$web_count"
  fail=1
else
  printf "  ok    %-32s %2d / 3\n" "web/tests" "$web_count"
fi

if [ "$fail" -ne 0 ]; then
  echo "Test hygiene check FAILED: enforce Scheme B limits in AGENTS.md section 4." >&2
  exit 1
fi

echo "Test hygiene check PASSED."
