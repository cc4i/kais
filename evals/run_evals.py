#!/usr/bin/env python3
"""
Continuous AI Evaluation Runner for kais (zero external dependencies).
Validates SDLC templates, architectural directives, milestone artifact chain
traceability (Gherkin + TDD), documentation hygiene, and Tier 3 dataset
integrity + planted-fault mutant grader validation.
"""

from __future__ import annotations

import json
import re
import subprocess
import sys
from pathlib import Path
from typing import Any

DEPRECATED_MODEL_RE = re.compile(
    r"(?i)\b(gemini-[12]\.[05]|palm-?2|claude-(?:1|2|3(?:\.[057])?|opus-4|sonnet-4|haiku-4)|argon-[abc]|argon-sum)\b"
)
LEAK_PATTERNS = (
    ("raw /Users/ path", re.compile(r"/Users/")),
    ("raw file:// URI", re.compile(r"file://")),
    ("raw .gemini/ brain path", re.compile(r"\.gemini/antigravity/brain")),
)
_ARTIFACT_RE = re.compile(r"^(?:\d{3}-|\d{4}-\d{2}-\d{2}-).+\.md$")


def eval_template(case: dict[str, Any], root: Path) -> tuple[bool, list[str]]:
    errors: list[str] = []
    target_rel = case.get("target")
    if not target_rel:
        eval_id = str(case.get("id") or "")
        if "intent" in eval_id:
            target_rel = "docs/templates/intent.template.md"
        elif "spec" in eval_id:
            target_rel = "docs/templates/spec.template.md"
        elif "plan" in eval_id:
            target_rel = "docs/templates/plan.template.md"
        else:
            target_rel = "GEMINI.md"
    target = root / str(target_rel)
    if not target.exists():
        return False, [f"Missing target file: {target_rel}"]
    content = target.read_text(encoding="utf-8")
    low = content.lower()
    for sec in case.get("required_sections", []):
        if sec.lower() not in low:
            errors.append(f"Missing required section '{sec}' in {target_rel}")
    for token in case.get("must_contain", []):
        if token.lower() not in low:
            errors.append(f"Missing required token '{token}' in {target_rel}")
    return not errors, errors


def _directive_files(root: Path, rel: str) -> list[tuple[str, Path]]:
    """Expand a directive target: files map to themselves, directories to non-test *.go files."""
    p = root / rel
    if p.is_dir():
        return [
            (str(f.relative_to(root)), f)
            for f in sorted(p.glob("*.go"))
            if not f.name.endswith("_test.go")
        ]
    return [(rel, p)]


def eval_directive(case: dict[str, Any], root: Path) -> tuple[bool, list[str]]:
    errors: list[str] = []
    for target in case.get("targets", []):
        if not (root / target).exists():
            errors.append(f"Missing directive file: {target}")
            continue
        files = _directive_files(root, target)
        if not files:
            errors.append(f"Directive directory {target} contains no non-test .go files")
            continue
        combined = ""
        for rel, p in files:
            text = p.read_text(encoding="utf-8")
            combined += text + "\n"
            for token in case.get("must_not_contain", []):
                if token in text:
                    errors.append(f"Directive {rel} contains forbidden token '{token}'")
            if DEPRECATED_MODEL_RE.search(text):
                errors.append(f"Directive {rel} contains deprecated model slug")
        low = combined.lower()
        for token in case.get("must_contain", []):
            if token.lower() not in low:
                errors.append(f"Directive {target} missing invariant '{token}'")
    return not errors, errors


def _list_artifacts(folder: Path) -> list[Path]:
    if not folder.is_dir():
        return []
    return sorted(
        p for p in folder.glob("*.md") if p.name not in ("README.md", "00-ROADMAP.md") and _ARTIFACT_RE.match(p.name)
    )


def eval_chain(root: Path) -> tuple[bool, list[str]]:
    errors: list[str] = []
    intents = _list_artifacts(root / "docs" / "intent")
    specs = _list_artifacts(root / "docs" / "specs")
    plans = _list_artifacts(root / "docs" / "plans")

    if not intents or not specs or not plans:
        errors.append(
            f"Incomplete milestone chain counts: intents={len(intents)}, specs={len(specs)}, plans={len(plans)}"
        )
        return False, errors

    for spec in specs:
        txt = spec.read_text(encoding="utf-8")
        if "linked intent" not in txt.lower():
            errors.append(f"{spec.name} missing 'Linked Intent'")
        for kw in ("Given ", "When ", "Then "):
            if kw not in txt:
                errors.append(f"{spec.name} missing Gherkin keyword '{kw.strip()}'")

    for plan in plans:
        txt = plan.read_text(encoding="utf-8")
        if "linked spec" not in txt.lower():
            errors.append(f"{plan.name} missing 'Linked Spec'")
        for kw in ("Red", "Green", "Refactor", "make verify"):
            if kw.lower() not in txt.lower():
                errors.append(f"{plan.name} missing TDD keyword '{kw}'")

    return not errors, errors


def eval_hygiene(root: Path) -> tuple[bool, list[str]]:
    errors: list[str] = []
    docs_dir = root / "docs"
    for path in sorted(docs_dir.rglob("*.md")):
        txt = path.read_text(encoding="utf-8")
        rel = path.relative_to(root)
        for label, pat in LEAK_PATTERNS:
            if pat.search(txt):
                errors.append(f"{rel}: detected {label}")
        if DEPRECATED_MODEL_RE.search(txt):
            errors.append(f"{rel}: detected deprecated model slug")
    return not errors, errors


def run_eval_case(case: dict[str, Any], root: Path) -> tuple[bool, list[str]]:
    ctype = str(case.get("type", "template"))
    if ctype in ("template", "static"):
        return eval_template(case, root)
    if ctype == "directive":
        return eval_directive(case, root)
    if ctype == "chain":
        return eval_chain(root)
    if ctype == "hygiene":
        return eval_hygiene(root)
    return False, [f"Unknown eval type: {ctype}"]


def main() -> int:
    root = Path(__file__).resolve().parent.parent
    cfg_path = root / "evals" / "eval-config.json"
    if not cfg_path.exists():
        print(f"❌ Error: {cfg_path} not found.")
        return 1

    cfg = json.loads(cfg_path.read_text(encoding="utf-8"))
    cases = cfg.get("evals", [])

    print("==================================================")
    print("🤖 [kais AI Evals] Running Regression Suite...")
    print("==================================================")

    passed = 0
    failed = 0
    for idx, case in enumerate(cases, 1):
        name = case.get("name", case.get("id"))
        ok, errs = run_eval_case(case, root)
        if ok:
            print(f"  [{idx}/{len(cases)}] PASS: {name}")
            passed += 1
        else:
            print(f"  [{idx}/{len(cases)}] FAIL: {name}")
            for err in errs:
                print(f"       - {err}")
            failed += 1

    print("==================================================")
    print(f"📊 Summary: {passed} Passed, {failed} Failed.")
    print("==================================================")

    if failed > 0:
        return 1

    manifest_file = root / "evals" / "manifest.json"
    if manifest_file.is_file() and "--skip-integrity" not in sys.argv:
        for script_name in (
            "audit_eval_integrity.py",
            "validate_eval_graders.py",
        ):
            script_path = root / ".sdlc" / "scripts" / script_name
            if not script_path.is_file():
                script_path = root / "scripts" / script_name
            if script_path.is_file():
                res = subprocess.run(
                    [sys.executable, str(script_path), "--repo", str(root)],
                    cwd=root,
                    capture_output=True,
                    text=True,
                )
                if res.stdout.strip():
                    print(res.stdout.strip())
                if res.returncode != 0:
                    if res.stderr.strip():
                        print(res.stderr.strip(), file=sys.stderr)
                    return res.returncode

    print("✅ All kais AI regression evaluations and integrity gates passed.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
