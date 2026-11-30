#!/usr/bin/env python3
"""
Continuous AI Evaluation Runner for kais (zero external dependencies).
Validates SDLC templates, architectural directives, milestone artifact chain
traceability (Gherkin + TDD), and documentation hygiene.
"""

import json
import re
import sys
from pathlib import Path

DEPRECATED_MODEL_RE = re.compile(
    r"(?i)\b(gemini-[12]\.[05]|palm-?2|claude-(?:1|2|3(?:\.[057])?|opus-4|sonnet-4|haiku-4)|argon-[abc]|argon-sum)\b"
)
LEAK_PATTERNS = (
    ("raw /Users/ path", re.compile(r"/Users/")),
    ("raw file:// URI", re.compile(r"file://")),
    ("raw .gemini/ brain path", re.compile(r"\.gemini/antigravity/brain")),
)


def eval_template(case: dict, root: Path) -> tuple[bool, list[str]]:
    errors: list[str] = []
    target = root / case["target"]
    if not target.exists():
        return False, [f"Missing target file: {case['target']}"]
    content = target.read_text(encoding="utf-8")
    low = content.lower()
    for sec in case.get("required_sections", []):
        if sec.lower() not in low:
            errors.append(f"Missing required section '{sec}' in {case['target']}")
    for token in case.get("must_contain", []):
        if token.lower() not in low:
            errors.append(f"Missing required token '{token}' in {case['target']}")
    return not errors, errors


def eval_directive(case: dict, root: Path) -> tuple[bool, list[str]]:
    errors: list[str] = []
    for rel in case.get("targets", []):
        p = root / rel
        if not p.exists():
            errors.append(f"Missing directive file: {rel}")
            continue
        text = p.read_text(encoding="utf-8")
        low = text.lower()
        for token in case.get("must_contain", []):
            if token.lower() not in low:
                errors.append(f"Directive {rel} missing invariant '{token}'")
        if DEPRECATED_MODEL_RE.search(text):
            errors.append(f"Directive {rel} contains deprecated model slug")
    return not errors, errors


def eval_chain(root: Path) -> tuple[bool, list[str]]:
    errors: list[str] = []
    specs = sorted((root / "docs" / "specs").glob("[0-9][0-9][0-9]-*.md"))
    plans = sorted((root / "docs" / "plans").glob("[0-9][0-9][0-9]-*.md"))
    intents = sorted((root / "docs" / "intent").glob("[0-9][0-9][0-9]-*.md"))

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
        ctype = case.get("type", "template")
        name = case.get("name", case.get("id"))
        if ctype == "template":
            ok, errs = eval_template(case, root)
        elif ctype == "directive":
            ok, errs = eval_directive(case, root)
        elif ctype == "chain":
            ok, errs = eval_chain(root)
        elif ctype == "hygiene":
            ok, errs = eval_hygiene(root)
        else:
            ok, errs = False, [f"Unknown eval type: {ctype}"]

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
    return 0 if failed == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
