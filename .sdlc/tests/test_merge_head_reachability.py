"""Merge-in-progress reachability for the docs-chain and feature-map gates.

Builds a throwaway git repository with diverged branches, starts a conflicting merge, and checks
that shipped/stamp SHAs reachable only from MERGE_HEAD are accepted while unrelated SHAs still fail.
Run: python3 -m unittest discover -s .sdlc/tests -v
"""

from __future__ import annotations

import importlib.util
import pathlib
import subprocess
import sys
import tempfile
import unittest

SCRIPTS = pathlib.Path(__file__).resolve().parents[1] / "scripts"


def _load(name: str):
    spec = importlib.util.spec_from_file_location(name, SCRIPTS / f"{name}.py")
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    sys.modules[name] = mod
    spec.loader.exec_module(mod)
    return mod


docs_chain = _load("check_docs_chain")
feature_map = _load("check_feature_map")


def _git(repo: pathlib.Path, *args: str, check: bool = True) -> str:
    res = subprocess.run(["git", *args], cwd=repo, capture_output=True, text=True)
    if check and res.returncode != 0:
        raise AssertionError(f"git {' '.join(args)} failed: {res.stderr}")
    return res.stdout.strip()


class MergeHeadReachabilityTest(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.repo = pathlib.Path(self._tmp.name)
        r = self.repo
        _git(r, "init", "-q", "-b", "main")
        _git(r, "config", "user.email", "t@example.com")
        _git(r, "config", "user.name", "t")
        _git(r, "config", "commit.gpgsign", "false")
        (r / "map.md").write_text("Verified against `0000000` (2026-01-01).\n", encoding="utf-8")
        _git(r, "add", ".")
        _git(r, "commit", "-q", "-m", "base")
        _git(r, "checkout", "-q", "-b", "feat")
        (r / "map.md").write_text("Verified against `1111111` (2026-01-02).\n", encoding="utf-8")
        _git(r, "commit", "-q", "-am", "feat stamp")
        self.feat_sha = _git(r, "rev-parse", "HEAD")
        _git(r, "checkout", "-q", "main")
        (r / "map.md").write_text("Verified against `2222222` (2026-01-03).\n", encoding="utf-8")
        _git(r, "commit", "-q", "-am", "main stamp")
        self.main_sha = _git(r, "rev-parse", "HEAD")
        _git(r, "checkout", "-q", "-b", "orphan-side", "HEAD~1")
        (r / "other.txt").write_text("x\n", encoding="utf-8")
        _git(r, "add", ".")
        _git(r, "commit", "-q", "-m", "unrelated")
        self.unrelated_sha = _git(r, "rev-parse", "HEAD")
        _git(r, "checkout", "-q", "feat")

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def _start_conflicting_merge(self) -> None:
        _git(self.repo, "merge", "--no-edit", "main", check=False)
        self.assertTrue(_git(self.repo, "rev-parse", "-q", "--verify", "MERGE_HEAD", check=False))

    def _shipped(self, sha: str) -> list[str]:
        art = docs_chain.Artifact(rel="docs/plans/p.md", name="p.md", kind="plan", slug="s",
                                  status="shipped", parent=None, shipped=sha)
        problems: list[str] = []
        docs_chain.check_shipped_commits([art], self.repo, problems)
        return problems

    def _stamp(self, sha: str) -> tuple[str, list[str]]:
        (self.repo / "map.md").write_text(f"Verified against `{sha}` (2026-01-04).\n", encoding="utf-8")
        problems: list[str] = []
        summary = feature_map.check_stamp(self.repo, "map.md", problems)
        return summary, problems

    def test_without_merge_only_head_ancestors_pass(self) -> None:
        self.assertEqual(self._shipped(self.feat_sha), [])
        self.assertTrue(any("not reachable from HEAD" in p for p in self._shipped(self.main_sha)))
        _, problems = self._stamp(self.main_sha)
        self.assertTrue(any("not reachable from HEAD" in p for p in problems))

    def test_merge_head_ancestors_pass_during_merge(self) -> None:
        self._start_conflicting_merge()
        self.assertEqual(self._shipped(self.main_sha), [])
        self.assertEqual(self._shipped(self.feat_sha), [])
        summary, problems = self._stamp(self.main_sha)
        self.assertEqual(problems, [])
        self.assertIn("reachable via in-progress merge", summary)

    def test_unrelated_sha_still_fails_during_merge(self) -> None:
        self._start_conflicting_merge()
        self.assertTrue(any("not reachable from HEAD" in p for p in self._shipped(self.unrelated_sha)))
        _, problems = self._stamp(self.unrelated_sha)
        self.assertTrue(any("not reachable from HEAD" in p for p in problems))


if __name__ == "__main__":
    unittest.main()
