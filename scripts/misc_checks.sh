#!/usr/bin/env bash
# misc_checks.sh — Single source of truth for miscellaneous CI checks.
# Called by .github/workflows/misc.yml and runnable locally on Linux/macOS.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
cd "$REPO_ROOT"

# CI detection: emit GitHub Actions annotations when running in CI.
if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
    CI_MODE=1
else
    CI_MODE=0
fi

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

FAILURES=0
GROUP_OPEN=0

end_group() {
    if [[ "$CI_MODE" -eq 1 && "$GROUP_OPEN" -eq 1 ]]; then
        echo "::endgroup::"
        GROUP_OPEN=0
    fi
}

trap end_group EXIT

pass() {
    if [[ "$CI_MODE" -eq 1 ]]; then
        echo "PASS: $1"
        end_group
    else
        echo -e "${GREEN}PASS${NC}: $1"
    fi
}

fail() {
    FAILURES=$((FAILURES + 1))
    if [[ "$CI_MODE" -eq 1 ]]; then
        echo "::error::$1"
        end_group
    else
        echo -e "${RED}FAIL${NC}: $1"
    fi
}

info() {
    if [[ "$CI_MODE" -eq 1 ]]; then
        end_group
        echo "::group::$1"
        GROUP_OPEN=1
    else
        echo -e "${YELLOW}----${NC} $1"
    fi
}

# ---------------------------------------------------------------------------
# 1. Coding guidelines that cmd/repocheck checks
# ---------------------------------------------------------------------------
info "Check source, comments and documentation with cmd/repocheck"
if go run ./cmd/repocheck; then
    pass "cmd/repocheck found nothing to change"
else
    fail "cmd/repocheck failed: make the changes it lists, which docs/CODING_GUIDELINES.md explains"
fi

# ---------------------------------------------------------------------------
# 2. JSON config format (sorted exchanges)
# ---------------------------------------------------------------------------
info "Check configs JSON format"
if ! command -v jq &>/dev/null; then
    fail "jq is not installed - install via: brew install jq (macOS) or apt install jq (Linux)"
else
    check_failed=0
    # jq --stream gives the path of a repeated key once for each copy, and the shortest such path is the outermost key's
    for file in config_example.json testdata/configtest.json; do
        if ! formatted=$(jq '.exchanges |= sort_by(.name)' --indent 1 "$file"); then
            echo "$file could not be read"
        elif diff "$file" - <<< "$formatted"; then
            echo "No differences found in $file 🌞"
            continue
        elif repeated=$(jq -cen --stream '[inputs | if length == 2 then .[0] else .[0][:-1] end] | group_by(.) | map(select(length > 1)[0]) | min_by(length)' "$file"); then
            echo "$file repeats the key $repeated. Remove one of its copies, as 'make lint_configs' would keep only the last"
        else
            echo "jq differences found in $file! Please run 'make lint_configs'"
        fi
        check_failed=1
    done

    if [[ "$check_failed" -eq 1 ]]; then
        fail "JSON config files need the changes above"
    else
        pass "JSON config files are properly formatted"
    fi
fi

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------
echo ""
if [ "$FAILURES" -eq 0 ]; then
    if [[ "$CI_MODE" -eq 0 ]]; then
        echo -e "${GREEN}All miscellaneous checks passed!${NC}"
    else
        echo "::notice::All miscellaneous checks passed."
    fi
    exit 0
else
    if [[ "$CI_MODE" -eq 0 ]]; then
        echo -e "${RED}${FAILURES} check(s) failed.${NC}"
    else
        echo "${FAILURES} check(s) failed."
    fi
    exit 1
fi
