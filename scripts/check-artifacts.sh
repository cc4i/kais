#!/usr/bin/env bash
# ==============================================================================
# check-artifacts.sh - Verify kais SDLC Artifact Chain Integrity & Index Lock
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
    "docs/references"
    "evals"
    ".agents/skills"
    ".gemini/skills"
    ".gemini/agents"
    ".claude/agents"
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

# Strict YAML front-matter, state-machine, SHA reachability & citation checks
if [ -f "./scripts/check_docs_chain.py" ]; then
    echo "  - Running strict YAML docs-chain verification..."
    python3 ./scripts/check_docs_chain.py
fi

# Check generated artifact index lockfile when present
if [ -f "./scripts/generate_docs_index.py" ] && [ -f "docs/INDEX.md" ]; then
    echo "  - Verifying docs/INDEX.md matches front matter..."
    python3 ./scripts/generate_docs_index.py --check
fi

if [ -d ".codegraph" ]; then
    echo "  ✓ CodeGraph knowledge index active (.codegraph/ detected)."
fi

echo "  ✓ Artifact chain structure verified."
