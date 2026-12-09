# Lessons

Post-mortems and empirical measurements worth preserving across sessions.

Root agent directives (`AGENTS.md` plus the thin `CLAUDE.md` and `GEMINI.md` adapters) stay concise and navigable. Route knowledge to the container that fits its lifecycle:

| Knowledge Kind | Where It Belongs |
|---|---|
| Must always hold, mechanically decidable | Blocking `PreToolUse` hook (`.sdlc/scripts/agent_guard.py`) or CI gate |
| Recurring judgment or domain invariant | Skill under `.agents/skills/` paired with a regression test |
| Historical post-mortems, failure forensics, and measured timings | This file (`docs/references/lessons.md`) |

Order entries newest first. Add new post-mortems at the top with date, root cause, reproduction, and the permanent guard/test added.

---

## 2026-12-09 — `client-go` `warnings.go:107` & `klog` Stderr Writes Corrupting Bubble Tea v2 Alt-Screen

**2026-12-09.** Running `:dash sre` against a live GKE cluster emitted raw `k8s.io/client-go/rest/warnings.go:107` deprecation warning lines directly onto `os.Stderr` while Bubble Tea v2 owned the alternate screen, desynchronizing cursor coordinates and making all TUI panes look crashed.

- **Root cause:** (1) `rest.Config.{WarningHandler,WarningHandlerWithContext}` was left `nil` in `kaiscore/pkg/k8s/client.go` and `kaiscore/pkg/remote/manager.go`, so `client-go` logged every Kubernetes API `Warning: 299` header through `klog/v2` to `os.Stderr`; (2) `klog/v2` (`-logtostderr=true` by default) and stdlib `log` were never silenced during TUI execution, exposing the alt-screen TTY to `warnings.go`, informer reflector errors, and `utilruntime.HandleError`; (3) `kaiscore/pkg/health/analyzers_accel.go` and `kaiscore/pkg/graph/builder.go` passed Kueue `v1beta1` ahead of `v1beta2` and omitted `autoscaling.x-k8s.io/v1` ahead of `v1beta1`, triggering deprecation headers on clusters serving newer versions.
- **Why tests missed it:** `internal/tui/*_test.go` exercised `Model.Update()`/`View()` in-memory with mocked dispatchers; `kaiscore/pkg/k8s/*_test.go` used `dynamic/fake` or `httptest` without `Warning: 299` headers and never asserted `0` bytes on `os.Stderr`; `cmd/kais-tui/root_test.go` substituted a fake `runProgram` instead of running `tea.NewProgram` with `os.Stderr` capture.
- **Permanent guard:** Set `rest.NoWarnings{}` on every `rest.Config` in `pkg/k8s` and `pkg/remote`; added `k8s.SilenceClientGoLogs()` (`klog.LogToStderr(false)` + `klog.SetOutput(io.Discard)` + `klog.SetSlogLogger(slog.New(slog.DiscardHandler))` + `rest.SetDefaultWarningHandler*`) and `silenceStdLog()` in `cmd/kais-tui/root.go`; added global `Ctrl+L` (`ActionRedraw` -> `tea.ClearScreen` + `tea.RequestWindowSize`) in `internal/tui`; reversed Kueue/ProvisioningRequest GVR candidate order to `v1 > v1beta2 > v1beta1`. Regression tests: `TestClientGoWarningHeadersEmitZeroStderr`, `TestSilenceClientGoLogsBlocksKlogAndUtilRuntimeStderr` (`kaiscore/pkg/k8s/stderr_isolation_test.go`), `TestRemoteManagerSuppressesClientGoWarningHeaders` (`kaiscore/pkg/remote/remote_test.go`), `TestAccelSchedulingQueuePrefersNonDeprecatedGVRs` (`kaiscore/pkg/health/analyzers_accel_test.go`), `TestBuildGraphPrefersNonDeprecatedAIAPIVersions` (`kaiscore/pkg/graph/accel_graph_test.go`), `TestCtrlLRedrawKeyMatrixAndModelClearScreen` (`internal/tui/keymap_test.go`), and end-to-end `TestTUILiveDashSREZeroStderrCorruptionAndNonDeprecatedGVRs` (`cmd/kais-tui/tui_stderr_regression_test.go`).

---

## 2026-12-03 — Milestone 005 Spec/Plan Validation Did Not Converge (8 Rounds)

**2026-12-03.** Milestone 005 (HITL remediation, `kais undo`, MCP connectors) went through 8 rounds of `spec-validator`/`plan-validator` without reaching the "0 confirmed Blockers/Importants" gate. Confirmed spec findings went 23 (R6) → 18 (R7) → 19 (R8, 12 Blockers).

- **Root cause:** (1) one Spec covered three loosely related subsystems (~450 dense lines); (2) the Spec pinned internals (lock orders, field names, token lists, line numbers), so each fix added 5–10 new falsifiable claims; (3) the same rule was restated across Scenarios, §3, the sequence diagram, and the Plan, and copies drifted (`sc.mu` lock order, "90 tokens" listing 89); (4) fixes were written without re-reading code (e.g. nonexistent `m.canvasScroll`; real field is `scrollOffset` in `internal/tui/model.go`); (5) the gate also blocked on Importants, which a 3-skeptic default-to-reject panel always produces on a dense spec.
- **Why it wasn't caught earlier:** documents can't be compiled or tested, so the only feedback was the next validation round.
- **Permanent guard:** `docs/REVIEW.md` → *Pre-Implementation Validation Gate*: promotion on zero confirmed Blockers, confirmed Importants become named tests in the Plan's `Validation Carry-Over` table, max 3 rounds then split/cut scope, behavior-only specs, one source per rule, `file:line` citations verified in-session. Milestone 005 split into 005a (audit & undo), 005b (read-only MCP), 005c (HITL apply, in-process confirmation, single `Ctrl-C`).

---

## 2026-12-01 — ADK-Go v2.8.0 Runtime Semantics That Shaped Milestone 002b

**2026-12-01.** Two rounds of plan/spec validation against `google.golang.org/adk/v2@v2.8.0` source found four behaviors the first draft assumed incorrectly.

- **Root cause:** (1) `functiontool` `RequireConfirmation: true` returns `tool.ErrConfirmationRequired` before the handler runs, so a confirmation-gated dry-run tool can never execute in a headless turn; (2) `BeforeToolCallback` errors are converted into `{"error": ...}` function responses fed back to the model, so `runner.Run` never yields the `*policy.DeniedError`; (3) exceeding `RunConfig.MaxLLMCalls` yields an iterator error wrapping `agent.ErrLLMCallsLimitExceeded`; (4) multiple function calls in one model response run concurrently via `platform.RunTasks`. Separately, `json.Marshal` HTML-escapes `<REDACTED>` to `\u003cREDACTED\u003e`, which made a JSON-level secret re-scan a false-positive risk.
- **Why tests missed it:** Phase 1 mock providers emitted only single text or single tool-call turns and never exercised denial, step limits, or parallel calls.
- **Permanent guard:** `propose_resource_patch` is a read-only dry-run with `RequireConfirmation: false` and is never registered for observe-started sessions; `AfterToolCallback` records `tool-denied`/`tool-error` with `Approved: false`; `Runtime.Analyze` traps `ErrLLMCallsLimitExceeded`; tools serialize on a per-runtime mutex with atomic `ContextManager.Current()`; `BeforeModelCallback` encodes with `SetEscapeHTML(false)` and re-scans string leaves. Regression tests: `TestContextSwitchRebindsPolicyAndBlocksPatchInObserve`, `TestMaxLLMCallsExhaustionReturnsCapturedViewOrNotice`, `TestParallelToolCallsAreSerializedAndRaceFree`, `TestToolArgsResponsesAndPayloadAreRedactedEndToEnd` in `kaiscore/pkg/agent/agent_test.go`.

---

## 2026-12-01 — Premature Go Edits Without an Active SDLC Plan (Hard Pause Bypass)

**2026-12-01.** After Milestone 002 shipped (`7b541a8`), 5 Go files were edited on `feat/002-phase1-kaiscore-engine-cli` directly from chat architecture approval while every plan in `docs/plans/` stood at `status: shipped` (zero `approved`/`in-progress` plans).

- **Root cause:** Treated verbal chat sign-off (`"LGTM"`) as implementation permission without authoring `docs/intent/ -> docs/specs/ -> docs/plans/ (status: draft)`, while `.sdlc/scripts/agent_guard.py` was not invoked by the IDE PreToolUse hook runner and `.githooks/pre-commit` only counted total artifacts instead of checking active plan status.
- **Why tests missed it:** `.sdlc/scripts/check_docs_chain.py` validates existing YAML artifacts and did not fail because zero new plan file existed yet; pre-commit only ran at commit time and checked `count_artifacts > 0`.
- **Permanent guard:** Reverted all 5 premature Go edits, cut `feat/002b-llm-only-nl-local-kubectx` with the full dated YAML chain (`2026-12-01-llm-only-nl-local-kubectx-*`), and added an active-plan check to `.githooks/pre-commit` (zero `draft` plans and `>= 1` `approved`/`in-progress` plan whenever code under `kaiscore/`, `cmd/`, `internal/`, `pkg/`, `scripts/`, `README.md`, or `AGENTS.md` is staged), verified by a hermetic temporary-repo test covering draft, shipped, in-progress, and approved states.

---

## 2026-12-01 — Eliminating 79 MB of Go Binary Bloat in `kais-cli` (105 MB -> 25.7 MB)

**2026-12-01.** First `make build-cli` compile of `kaiscore/cmd/kais-cli` produced a 105.3 MB binary, tripping the `<35 MB` budget by 3x.

- **Root cause:** Four transitive imports linked massive unused init trees: `k8s.io/client-go/kubernetes` + `discovery` + `dynamicinformer` pulled `kubernetes/scheme` and `kube-openapi`/`gnostic-models` (~35–40 MB), while ADK's `anthropicmodel` and `openaimodel` wrappers pulled `anthropic-sdk-go` + `aws-sdk-go-v2` + `azure-sdk-go` (+19 MB) and `openai-go` (+27 MB).
- **Why tests missed it:** Unit tests ran per-package without measuring final linked executable size.
- **Permanent guard:** Replaced umbrella `kubernetes`/`discovery`/`dynamicinformer` imports in `kaiscore/pkg/k8s` with `dynamic` + `tools/cache` + `rest.HTTPClientFor` JSON calls, implemented slim pure-Go `model.LLM` adapters for Anthropic and OpenAI-compat alongside ADK `model/gemini`, and enforced `CLI_MAX_MB ?= 35` directly inside `Makefile`'s `build-cli` target (`26,929,858` bytes / `25.7 MB`).

---

## Template Entry

**YYYY-MM-DD.** One-sentence summary of what failed and why it escaped earlier checks.

- **Root cause:** Concrete mechanism (library default, race condition, env mismatch).
- **Why tests missed it:** Explain the gap between test doubles and real behavior.
- **Permanent guard:** Link to the regression test, hook rule, or CI gate that prevents recurrence.
