#!/usr/bin/env bash
# ==============================================================================
# verify.sh - Single-Command Local Feedback Verification Harness (kais / Go)
# ==============================================================================

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ "$(basename "${SCRIPT_DIR}")" = "scripts" ] && [ "$(basename "$(dirname "${SCRIPT_DIR}")")" = ".sdlc" ]; then
    ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
else
    ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
fi
cd "${ROOT_DIR}"

echo "=================================================="
echo "🚀 [kais SDLC Verify] Running Verification Loop..."
echo "=================================================="

# 1. Artifact Chain Integrity, Index, Directives & Feature Map
echo "🔍 (1/5) Checking artifact chain, index, directives, and feature map..."
bash "${SCRIPT_DIR}/check-artifacts.sh"
if [ -f "${SCRIPT_DIR}/check_agents_md.py" ]; then
    python3 "${SCRIPT_DIR}/check_agents_md.py"
fi
if [ -f "${SCRIPT_DIR}/check_feature_map.py" ] && [ -f "./docs/FEATURE-MAP.md" ] && { [ -f "./.sdlc/surface.json" ] || [ -f "./sdlc-surface.json" ]; }; then
    python3 "${SCRIPT_DIR}/check_feature_map.py"
fi

# 2. Shell & Python Harness Syntax Checks
echo "🧹 (2/5) Validating shell scripts, git hooks, and Python harness..."
for script in "${SCRIPT_DIR}"/*.sh scripts/*.sh .githooks/pre-commit .githooks/pre-push; do
    if [ -f "$script" ]; then
        bash -n "$script"
    fi
done
python3 -m py_compile evals/run_evals.py "${SCRIPT_DIR}"/*.py
echo "  ✓ Shell scripts, hooks, and Python helpers syntax valid."

# 3. Go Formatting, Vet & Linter Checks (excludes reference/k9s/)
echo "🔧 (3/5) Running Go format, vet, and depguard lint checks..."
GO_MODULES=0
if [ -f "kaiscore/go.mod" ]; then
    GO_MODULES=$((GO_MODULES + 1))
    UNFMT=$(gofmt -l kaiscore)
    if [ -n "$UNFMT" ]; then
        echo "  ❌ Unformatted Go files in kaiscore/: $UNFMT"
        exit 1
    fi
    (cd kaiscore && go vet ./...)
    if command -v golangci-lint >/dev/null 2>&1; then
        (cd kaiscore && golangci-lint run)
    else
        echo "  ⚠️  golangci-lint not found on PATH; skipping local lint (enforced in CI)."
    fi
fi
if [ -f "go.mod" ]; then
    GO_MODULES=$((GO_MODULES + 1))
    for d in cmd internal pkg; do
        if [ -d "$d" ]; then
            UNFMT=$(gofmt -l "$d")
            if [ -n "$UNFMT" ]; then
                echo "  ❌ Unformatted Go files in $d/: $UNFMT"
                exit 1
            fi
        fi
    done
    go vet ./...
    if command -v golangci-lint >/dev/null 2>&1; then
        golangci-lint run
    fi
fi
if [ "$GO_MODULES" -eq 0 ]; then
    echo "  ℹ️  No Go modules initialized yet (Phase 0 pending)."
else
    echo "  ✓ Go vet/format checks passed across ${GO_MODULES} module(s)."
fi

# 4. Automated Go Test Suite
echo "🧪 (4/5) Executing automated Go test suite..."
if [ -f "kaiscore/go.mod" ]; then
    (cd kaiscore && go test -race ./...)
fi
if [ -f "go.mod" ]; then
    go test -race ./...
fi
if [ "$GO_MODULES" -eq 0 ]; then
    echo "  ℹ️  No Go tests yet (Phase 0 pending)."
else
    echo "  ✓ All Go tests green."
fi

# 5. Anti-Shortcut Scan & Codebase Scalability Check
echo "🛡️  (5/5) Scanning for unapproved shortcuts (TODO / FIXME stubs)..."
FOUND_TODOS=""
for dir in kaiscore cmd internal pkg; do
    if [ -d "$dir" ]; then
        HITS=$(grep -rnE "(TODO|FIXME):" "$dir" 2>/dev/null || true)
        if [ -n "$HITS" ]; then
            FOUND_TODOS="${FOUND_TODOS}${HITS}"$'\n'
        fi
    fi
done
if [ -n "$FOUND_TODOS" ]; then
    echo "  ❌ Active TODO/FIXME stubs detected in production directories:"
    printf "%s" "$FOUND_TODOS"
    exit 1
else
    echo "  ✓ Zero unapproved TODO/FIXME stubs in production directories."
fi

SRC_FILES=$(git ls-files 'kaiscore/*' 'cmd/*' 'internal/*' 'pkg/*' 'scripts/*' 2>/dev/null || true)
if [ -n "$SRC_FILES" ]; then
    SRC_FILE_COUNT=$(printf "%s\n" "$SRC_FILES" | wc -l | tr -d ' ')
    SRC_LOC=$(printf "%s\n" "$SRC_FILES" | xargs wc -l 2>/dev/null | tail -n 1 | awk '{print $1}' || echo "0")
    if [ "${SRC_FILE_COUNT:-0}" -gt 25 ] || [ "${SRC_LOC:-0}" -gt 2500 ]; then
        if [ ! -d ".codegraph" ]; then
            echo ""
            echo "💡 [SDLC Scalability Tip]: Codebase has grown to ${SRC_FILE_COUNT} files (${SRC_LOC} LOC)."
            echo "   Recommended: Run 'codegraph init' to enable instant symbol indexing & blast radius detection."
        fi
    fi
fi

echo "=================================================="
echo "✅ [kais SDLC Verify] ALL CHECKS PASSED."
echo "=================================================="
