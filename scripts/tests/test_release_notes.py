"""Unit tests for scripts/release_notes.py (stdlib unittest; run from repo root).

python3 -m unittest discover -s scripts/tests -v
"""

from __future__ import annotations

import importlib.util
import json
import pathlib
import sys
import unittest

_SCRIPT = pathlib.Path(__file__).resolve().parents[1] / "release_notes.py"
_spec = importlib.util.spec_from_file_location("release_notes", _SCRIPT)
assert _spec and _spec.loader
rn = importlib.util.module_from_spec(_spec)
sys.modules["release_notes"] = rn
_spec.loader.exec_module(rn)
rn._sleep = lambda _s: None


def c(sha: str, subject: str, files: list[str], body: str = "") -> "rn.Commit":
    return rn.Commit(sha=sha * 5, subject=subject, body=body, files=files)


COMMITS = [
    c("aaaaaaaa", "feat(tui): restore session state across launches", ["internal/tui/model.go", "cmd/kais-tui/root.go"]),
    c("bbbbbbbb", "feat(m020): local CLI execution and default GCP managed MCP 4-pack",
      ["kaiscore/pkg/agent/local_exec.go", "kaiscore/pkg/agent/gcp_mcp.go", "kaiscore/pkg/agent/mcp.go"]),
    c("cccccccc", "fix(m020): harden MCP schema scrub", ["kaiscore/pkg/agent/mcp.go", "kaiscore/pkg/redact/scrub.go"]),
    c("dddddddd", "feat(s4)!: unified GPU and TPU accelerator signals", ["kaiscore/pkg/signals/accel.go", "kaiscore/pkg/engine/accel.go"]),
    c("eeeeeeee", "perf(k8s): informer-backed tables", ["kaiscore/pkg/k8s/informer.go"]),
    c("ffffffff", "fix(policy): redact bearer tokens in audit log", ["kaiscore/pkg/policy/gate.go"],
      body="Prevents secret leakage.\n"),
    c("11111111", "docs(m020): stamp plan shipped", ["docs/plans/x.md"]),
    c("22222222", "chore(main): release 0.7.0", ["CHANGELOG.md"]),
    c("33333333", "fix(sdlc): accept MERGE_HEAD SHAs", [".sdlc/scripts/check_docs_chain.py"]),
    c("44444444", "feat(cli): new accel subcommand", ["kaiscore/cmd/kais-cli/accel.go"],
      body="Details.\n\nBREAKING CHANGE: --old flag removed\n"),
    c("55555555", "Merge pull request #26 from cc4i/feat", []),
]


class ParseAndClassifyTest(unittest.TestCase):
    def test_parse_conventional(self) -> None:
        p = rn.parse_conventional("feat(s4)!: unified signals", "")
        self.assertEqual((p.type, p.scope, p.breaking, p.description), ("feat", "s4", True, "unified signals"))
        p = rn.parse_conventional("fix: thing", "x\n\nBREAKING CHANGE: gone")
        self.assertTrue(p.breaking)
        self.assertIsNone(rn.parse_conventional("Merge pull request #26", ""))

    def test_sections_and_exclusions(self) -> None:
        got = {x.short: rn.classify(x) for x in COMMITS}
        self.assertEqual(got["aaaaaaa"], "features")
        self.assertEqual(got["ccccccc"], "fixes")
        self.assertEqual(got["eeeeeee"], "improvements")
        self.assertEqual(got["fffffff"], "security")
        self.assertEqual(got["ddddddd"], "features")
        for excluded in ("1111111", "2222222", "3333333", "5555555"):
            self.assertIsNone(got[excluded], excluded)

    def test_breaking_detection(self) -> None:
        breaking = {x.short for x in COMMITS if rn.is_breaking(x)}
        self.assertEqual(breaking, {"ddddddd", "4444444"})

    def test_component_tags(self) -> None:
        got = {x.short: rn.component_tag(x) for x in COMMITS}
        self.assertEqual(got["aaaaaaa"], "TUI")
        self.assertEqual(got["bbbbbbb"], "MCP")
        self.assertEqual(got["ddddddd"], "Accelerators")
        self.assertEqual(got["eeeeeee"], "K8s")
        self.assertEqual(got["fffffff"], "Policy/HITL")
        self.assertEqual(got["4444444"], "CLI")
        self.assertIn(got["ccccccc"], rn.TAGS)


class FallbackAndRenderTest(unittest.TestCase):
    def render(self, notes: "rn.Notes") -> str:
        full = {x.short: x.sha for x in COMMITS}
        return rn.render(notes, repo="cc4i/kais", prev="v0.6.1", tag="v0.7.0", version="0.7.0", model_label="fallback",
                         full_shas=full)

    def test_fallback_render_layout(self) -> None:
        md = self.render(rn.fallback_notes(COMMITS))
        lines = [ln for ln in md.strip().splitlines() if ln.strip()]
        self.assertEqual(lines[-1], "**Full Changelog**: https://github.com/cc4i/kais/compare/v0.6.1...v0.7.0")
        order = [md.index(h) for h in ("## Highlights", "## Breaking Changes", "## New Features", "## Bug Fixes",
                                       "## Improvements & Performance", "## Security", "<details>")]
        self.assertEqual(order, sorted(order))
        self.assertIn("- **[TUI]** Restore session state across launches ([aaaaaaa](https://github.com/cc4i/kais/commit/" + "a" * 40 + ")", md)
        self.assertNotIn("stamp plan shipped", md)
        self.assertNotIn("MERGE_HEAD", md)
        self.assertNotIn("release 0.7.0", md)
        self.assertIn("brew upgrade --cask cc4i/tap/kais", md)
        self.assertIn("gh attestation verify kais_0.7.0_darwin_arm64.tar.gz", md)
        self.assertIn("<!-- kais-release-notes: model=fallback -->", md)

    def test_empty_sections_omitted(self) -> None:
        md = self.render(rn.fallback_notes([COMMITS[0]]))
        self.assertIn("## New Features", md)
        for absent in ("## Bug Fixes", "## Breaking Changes", "## Security", "## Improvements & Performance"):
            self.assertNotIn(absent, md)


class GeminiTest(unittest.TestCase):
    def doc(self, **over):
        base = {
            "highlights": [{"tag": "TUI", "text": "Relaunch restores your session.", "commits": ["aaaaaaa"]}],
            "breaking_changes": [], "features": [], "fixes": [], "improvements": [], "security": [],
        }
        base.update(over)
        return base

    def response(self, doc) -> bytes:
        return json.dumps({"steps": [{"type": "model_output", "content": [{"type": "text", "text": json.dumps(doc)}]}]}).encode()

    def test_valid_response_used(self) -> None:
        notes = rn.gemini_notes(COMMITS, model="gemini-4-hydrogen", api_key="k", post=lambda url, body, headers: self.response(self.doc()))
        self.assertIsNotNone(notes)
        self.assertEqual(notes.sections["highlights"][0].text, "Relaunch restores your session.")

    def test_request_shape(self) -> None:
        seen = {}

        def post(url, body, headers):
            seen.update(url=url, body=json.loads(body), headers=headers)
            return self.response(self.doc())

        rn.gemini_notes(COMMITS, model="gemini-4-hydrogen", api_key="secret-key", post=post)
        self.assertTrue(seen["url"].endswith("/v1beta/interactions"))
        self.assertEqual(seen["headers"]["x-goog-api-key"], "secret-key")
        self.assertEqual(seen["body"]["model"], "gemini-4-hydrogen")
        rf = seen["body"]["response_format"]
        self.assertEqual((rf["type"], rf["mime_type"]), ("text", "application/json"))
        self.assertNotIn("stamp plan shipped", seen["body"]["input"])

    def test_invalid_tags_and_unknown_shas_dropped(self) -> None:
        doc = self.doc(features=[
            {"tag": "Marketing", "text": "Bad tag.", "commits": ["bbbbbbb"]},
            {"tag": "MCP", "text": "Invented.", "commits": ["9999999"]},
            {"tag": "MCP", "text": "Real.", "commits": ["bbbbbbb", "9999999"]},
        ])
        notes = rn.gemini_notes(COMMITS, model="m", api_key="k", post=lambda *a: self.response(doc))
        texts = [i.text for i in notes.sections["features"]]
        self.assertEqual(texts, ["Real."])
        self.assertEqual(notes.sections["features"][0].shas, ["bbbbbbb"])

    def test_failures_return_none(self) -> None:
        def boom(*_a):
            raise OSError("network down")

        self.assertIsNone(rn.gemini_notes(COMMITS, model="m", api_key="k", post=boom))
        self.assertIsNone(rn.gemini_notes(COMMITS, model="m", api_key="k", post=lambda *a: b"not json"))
        self.assertIsNone(rn.gemini_notes(COMMITS, model="m", api_key="k",
                                          post=lambda *a: self.response({"highlights": []})))
        self.assertIsNone(rn.gemini_notes(COMMITS, model="m", api_key="", post=lambda *a: self.response(self.doc())))

    def test_build_notes_falls_back(self) -> None:
        notes, label = rn.build_notes(COMMITS, model="gemini-4-hydrogen", api_key="", post=None)
        self.assertEqual(label, "fallback")
        self.assertTrue(notes.sections["features"])


if __name__ == "__main__":
    unittest.main()
