#!/usr/bin/env bash
# ==============================================================================
# check-artifacts.sh - Verify kais SDLC Artifact Chain Integrity & Index Lock
# ==============================================================================

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ "$(basename "${SCRIPT_DIR}")" = "scripts" ] && [ "$(basename "$(dirname "${SCRIPT_DIR}")")" = ".sdlc" ]; then
    ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
else
    ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
fi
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
    ".agents/agents"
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
if [ -f "${SCRIPT_DIR}/check_docs_chain.py" ]; then
    echo "  - Running strict YAML docs-chain verification..."
    python3 "${SCRIPT_DIR}/check_docs_chain.py"
fi

# Check generated artifact index lockfile when present
if [ -f "${SCRIPT_DIR}/generate_docs_index.py" ] && [ -f "docs/INDEX.md" ]; then
    echo "  - Verifying docs/INDEX.md matches front matter..."
    python3 "${SCRIPT_DIR}/generate_docs_index.py" --check
fi

if [ -d ".codegraph" ]; then
    echo "  ✓ CodeGraph knowledge index active (.codegraph/ detected)."
fi

echo "  ✓ Artifact chain structure verified."
