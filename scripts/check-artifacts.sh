#!/usr/bin/env bash
# ==============================================================================
# check-artifacts.sh - Verify kais SDLC Artifact Chain Integrity & Traceability
# ==============================================================================

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

echo "  - Checking SDLC directory structure..."

REQUIRED_DIRS=(
    "docs/intent"
    "docs/specs"
    "docs/plans"
    "docs/reviews"
    "docs/templates"
    "docs/reference"
    "evals"
    ".agents/skills"
    ".gemini/skills"
    ".gemini/agents"
)

for dir in "${REQUIRED_DIRS[@]}"; do
    if [ ! -d "$dir" ]; then
        echo "  ❌ Missing required directory: $dir"
        exit 1
    fi
done

if [ ! -f "docs/plans/00-ROADMAP.md" ]; then
    echo "  ❌ Missing Master Product Roadmap: docs/plans/00-ROADMAP.md"
    exit 1
fi

# Check that every spec references a linked intent
echo "  - Verifying spec -> intent traceability..."
for spec in docs/specs/[0-9][0-9][0-9]-*.md; do
    if [ -f "$spec" ]; then
        if ! grep -qi "Linked Intent" "$spec"; then
            echo "  ❌ Spec $spec is missing a 'Linked Intent' reference."
            exit 1
        fi
    fi
done

# Check that every plan references a linked spec and completed plans track Shipped SHA
echo "  - Verifying plan -> spec traceability and shipped status..."
for plan in docs/plans/[0-9][0-9][0-9]-*.md; do
    if [ -f "$plan" ]; then
        if ! grep -qi "Linked Spec" "$plan"; then
            echo "  ❌ Plan $plan is missing a 'Linked Spec' reference."
            exit 1
        fi
        if grep -qiE "\*\*Status\*\*:.*Completed" "$plan"; then
            if ! grep -qi "Shipped:" "$plan"; then
                echo "  ❌ Completed plan $plan is missing 'Shipped: <SHA>' commit hash."
                exit 1
            fi
        fi
    fi
done

if [ -d ".codegraph" ]; then
    echo "  ✓ CodeGraph knowledge index active (.codegraph/ detected)."
fi

echo "  ✓ Artifact chain structure verified."
