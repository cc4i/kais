# Plan Adversarial Review (Round 3) — Generative Bubble Tea v2 TUI Shell (`cmd/kais-tui`, Path D) + `k9s` Keymap (v3.1)

> `plan-validator` · Round 3 · 3 independent skeptics, no shared scratchpad · default-to-reject · skeptics READ the codebase · 2-of-3 majority gate

| Field | Value |
|---|---|
| Milestone | `phase2-generative-bubbletea-tui` |
| Artifact | `docs/plans/2026-12-02-phase2-generative-bubbletea-tui-phase-1.md` |
| Parent Spec | `docs/specs/2026-12-02-phase2-generative-bubbletea-tui-design.md` |
| Prior Review | `docs/reviews/2026-12-02-phase2-generative-bubbletea-tui-plan-validation-r2.md` |
| Date | 2026-12-02 |
| Gate | 2-of-3 |
| Result | **2 confirmed · 4 unconfirmed** — highest confirmed severity **medium** (1 🔴 high FYI) |
| 🁢 First domino | `step1-redact-doc-labels-type-mismatch` — In Step 1.1–1.2 (`kaiscore/pkg/redact/project.go`), `ResourceDoc.Labels` is `map[string]string` (`kaiscore/pkg/engine/contracts.go:84`), whereas `(*Scrubber).scrubValue` (`project.go:319-344`) only handles `string`, `map[string]any`, and `[]any` and hits `default: return v`; calling `s.scrubValue("labels", doc.Labels)` is a silent no-op that leaves `doc.Labels` unredacted and fails Step 1.1's `redact_test.go` test |

## Verdict
**REJECT (narrow targeted v4 patch required before Step 1.0 activation).** All 6 confirmed and 5 FYI Round-2 findings (including `views.go` `-n <ns>` chips, `handleDiagnose`/`perf` target preservation, `PushView` skip on `CapturedView == nil`, `depguard` v2 full prefixes, concrete `bubbles/v2` subpackage `go get`, `-require kaiscore@v0.0.0`, unpinned `glamour/v2`, and the `orchestrator_test.go:598` update) were verified as resolved against the live repository. However, all 3 skeptics unanimously pinpointed `step1-redact-doc-labels-type-mismatch` in Step 1.2 (`kaiscore/pkg/redact/project.go`) as the first domino, and 2 of 3 skeptics confirmed `step1-before-model-callback-ctx-race` in `kaiscore/pkg/agent/{callbacks.go,runtime.go}` where an unwinding cancelled Turn 1 can overwrite `CallbackGuard.lastOutboundPayload` after `ResetOutboundPayload()` runs. Two critical 1-vote FYI defects (`step1-defer-wipes-lastpayload-and-omits-diagnose-deep` in File Change Map row 7, and `step2-glamour-v2-osc8-violates-sgr-only` from `glamour/v2`'s default `HyperlinkModeAuto` OSC 8 links) should also be folded alongside Round-3 spec fixes into `v4` before Step 1.0 activation.

## Round-2 Finding Resolution Scorecard

| Round-2 ID | Round-2 Status | Round-3 Verdict | Notes |
|---|---|---|---|
| `step1-diagnose-perf-corrupts-active-resource-and-chip-target` | Confirmed (2/3) | **Resolved** | `kaiscore/pkg/engine/views.go` `-n <ns>` chips, `handleDiagnose` `perfRep.Target` + `targetRef` preservation, and `describe`/`yaml`/`logs`-only `"namespace required"` cleanly folded (align `perf` alongside `diagnose` per R3 Spec). |
| `step1-narrative-only-nl-desyncs-viewstack` | Confirmed (2/3) | **Resolved** | `handleNaturalLanguage` passes `nil` view to `updateWorkspace` when `CapturedView == nil` while keeping the synthetic CLI view return. |
| `step1-ctrlc-ctx-switch-cross-cluster-payload-bleed` | Confirmed (2/3) | **Mostly Resolved** | `inFlightTurnID` + `startedCtx` + `ResetOutboundPayload()` + `orchestrator_test.go:598` update folded; `BeforeModelCallback` unwinding write race remains in `step1-before-model-callback-ctx-race` (plus File Change Map row 7 wording in FYI). |
| `step1-depguard-short-prefix-and-root-lint-blindspot` | Confirmed (3/3) | **Resolved** | Exact full module prefixes `github.com/cc4i/kais/kaiscore/pkg/{k8s,agent}` scoped strictly to root `.golangci.yml` + 14-linter audit across `internal/tui/` & `cmd/kais-tui/` in Step 5.3. |
| `step2-1-bubbles-root-get-missing-subpkg-checksums` | Confirmed (2/3) | **Resolved** | Step 2.1 runs explicit `go get` on `charm.land/bubbles/v2/{key,textarea,textinput,viewport}@v2.2.2`. |
| `step2-3-heading-tidy-contradicts-deferral` | Confirmed (3/3) | **Resolved** | Step 2.3 renamed to `(Green & Refactor)`; `go mod tidy` strictly deferred to Step 5.2. |
| _R2 FYIs 1–5_ | FYI (1/3) | **Resolved** | `-require github.com/cc4i/kais/kaiscore@v0.0.0`, `glamour/v2` unpinned + `go list -m -versions`, `ignore_glob_patterns=["reference/**"]`, `LogAnomalyView` `TierLocalFast` gate, `textarea` `CharLimit`/`MaxHeight` + deep chips, and full-frame `Model.View()` responsive/`< 100 ms` tests all folded. |

## Confirmed Findings (≥ 2 votes)

### 🟠 `step1-redact-doc-labels-type-mismatch` — `Scrubber.scrubValue` ignores `map[string]string`, making `doc.Labels` scrub a silent no-op · `false-assumption` · 3/3 · confidence `high`
- **Step:** File Change Map row 4 & Step 1.1–1.2 (`kaiscore/pkg/redact/project.go`)
- **Failure:** File Change Map row 4 directs scrubbing `doc.Labels` via `s.scrubValue("labels", doc.Labels)` when `doc.Raw` lacks `metadata.labels`. However, `ResourceDoc.Labels` has Go type `map[string]string` (`kaiscore/pkg/engine/contracts.go:84`), while `(*Scrubber).scrubValue` (`kaiscore/pkg/redact/project.go:319-344`) switches only on `string`, `map[string]any`, and `[]any`, hitting `default: return v`. Calling `s.scrubValue("labels", doc.Labels)` emits `doc.Labels` completely unredacted and fails Step 1.1's `redact_test.go` regression test. _(Severity calibration: 2 skeptics rated `medium`, 1 rated `high` -> mode `medium`; unanimously identified `3/3` as `first_domino`.)_
- **Evidence:** `docs/plans/2026-12-02-phase2-generative-bubbletea-tui-phase-1.md:33`; `kaiscore/pkg/engine/contracts.go:84`; `kaiscore/pkg/redact/project.go:115-119,319-344`
- **Fix:** In Step 1.2 (`kaiscore/pkg/redact/project.go:319-344`), add a `case map[string]string:` branch to `(*Scrubber).scrubValue` (copying entries, masking sensitive keys with `redactedToken` via `IsSensitiveKey`, and calling `s.ScrubText` on values — matching `doc.Annotations` at `project.go:130-147`) and assert both sensitive-key and token-value redaction in `kaiscore/pkg/redact/redact_test.go`.

### 🟠 `step1-before-model-callback-ctx-race` — `BeforeModelCallback` ignores `ctx.Err()` and lacks turn-generation guard against unwinding cancelled Turn 1 · `hidden-coupling` · 2/3 · confidence `high`
- **Step:** Step 1.1–1.2 (`kaiscore/pkg/agent/{callbacks.go,runtime.go}`) & Step 4.2
- **Failure:** `Runtime.Analyze` (`kaiscore/pkg/agent/runtime.go:188-194`) holds `r.runMu` across the ADK turn before calling `ResetTurn()`, while `(*Runtime).ResetOutboundPayload()` updates `CallbackGuard` without waiting on `r.runMu`, and `CallbackGuard.BeforeModelCallback` (`kaiscore/pkg/agent/callbacks.go:74-100`) ignores `agent.Context` (`_`) without checking `ctx.Err()`. After `Ctrl-C` -> `:ctx <other>` (`syncContext()` -> `ResetOutboundPayload()`), an unwinding Turn 1 still inside `r.runner.Run` can enter `BeforeModelCallback` and overwrite `g.lastOutboundPayload` while Turn 2 waits on `r.runMu` — causing Turn 2 `Workspace()` to serve Turn 1's cross-cluster payload in Step 1.1's pre-`ResetTurn()` `-race` test. _(Severity calibration: 2 skeptics `medium`, confidence `high` & `medium` -> mode `medium`.)_
- **Evidence:** `docs/plans/2026-12-02-phase2-generative-bubbletea-tui-phase-1.md:34,57`; `kaiscore/pkg/agent/callbacks.go:74-100`; `kaiscore/pkg/agent/runtime.go:188-194`
- **Fix:** In Step 1.2 (`kaiscore/pkg/agent/{callbacks.go,runtime.go}`), check `agentCtx.Err()` in `BeforeModelCallback` (aborting before writing `g.lastOutboundPayload`) and add a monotonic `turnGen` counter to `CallbackGuard` incremented in both `ResetTurn()` and `ResetOutboundPayload()`, gating `lastOutboundPayload` writes on `capturedGen == g.turnGen` under `guard.mu`.

## Unconfirmed (FYI · 1 vote)
| `id` | severity | step | note |
|---|---|---|---|
| `step1-defer-wipes-lastpayload-and-omits-diagnose-deep` | 🔴 high | File Change Map (`plan:36`) & Step 1.2 | `plan:36` writes `clearing LastPayload + inFlightTurnID via defer on exit when == myTurnID` and omits `handleDiagnose(Deep: true)`; literally clearing `LastPayload` inside `defer` wipes post-turn `Ctrl-V` payloads and breaks `orchestrator_test.go:620,687`. Clear `LastPayload = ""` at turn start (matching Spec §3.3) and reset ONLY `inFlightTurnID = 0` & `inFlightCtx = ""` inside `defer`. |
| `step2-glamour-v2-osc8-violates-sgr-only` | 🟠 medium | Step 2.3, Step 3.1 & Step 4.1 (`internal/tui/markdown.go`) | `charm.land/glamour/v2@v2.1.0` (`ansi/link.go:27-30,108-127`, `ansi/renderer.go:19-28`) defaults to `HyperlinkModeAuto` (no disable option) and emits non-SGR OSC 8 hyperlinks (`\x1b]8;id=...;URL\x1b\\`) on URLs/links, breaking the zero non-SGR escape assertion in `tea.View`. Strip non-SGR escapes (incl. OSC 8) from cached Glamour v2 output and test `https://` links in `keymap_test.go`/`model_test.go`. |
| `step1-2-workspace-midturn-s1-payload-cross-ctx` | 🟡 low | Step 1.2 (`kaiscore/pkg/orchestrator/orchestrator.go`) | If System 2 invokes `switch_kube_context` mid-turn and `Ctrl-V` calls `Workspace()` before `Analyze` returns and runs `syncContext()`, `liveCtx != o.workspace.ClusterContext` withholds S2 payload but leaves S1's old-cluster `cp.LastPayload` intact; clear `cp.LastPayload = ""` in `Workspace()` whenever `o.deps.ContextManager != nil && liveCtx != cp.ClusterContext`. |
| `step2-2-firewall-trailing-slash-prefix` | 🟡 low | Step 2.2 (`internal/tui/firewall_test.go`) | `plan:70` says `rejects k8s.io/`; passing trailing-slash `"k8s.io/"` to `hasImportPrefix` (`kaiscore/pkg/engine/firewall_test.go:93-95`, `strings.HasPrefix(imp, prefix+"/")`) evaluates `"k8s.io//"` and matches zero imports. Specify slashless `"k8s.io"` in Step 2.2. |

## Checks That Passed
- Step 2.1 Go 1.26.11 module initialization and dependency resolution hold: `go mod edit -require github.com/cc4i/kais/kaiscore@v0.0.0 -replace github.com/cc4i/kais/kaiscore=./kaiscore` + concrete `go get` on `charm.land/bubbletea/v2@v2.2.0`, `lipgloss/v2@v2.1.1`, `bubbles/v2/{key,textarea,textinput,viewport}@v2.2.2`, unpinned `charm.land/glamour/v2` (`v2.1.0` published), `cobra@v1.10.2`, and `yaml.v3@v3.0.1` align with `go.work:1-3`, `kaiscore/go.mod:1-14`, `cmd/go` `ForceUseModules`, and `scan_vulnerable_dependencies` schema (`ignore_glob_patterns=["reference/**"]`) — `go.work:1-3`, `kaiscore/go.mod:1-14`.
- Bubble Tea v2 / Bubbles v2 / Glamour v2 API surface matches plan assumptions (`tea.View.AltScreen`, `tea.PasteMsg.Content`, `tea.KeyPressMsg`, `textarea.CharLimit` / `MaxHeight` / `InsertNewline` / `Paste`, `glamour.WithStandardStyle("dark")` / `WithWordWrap`, `lipgloss.Width`) — `charm.land` v2 module contracts.
- Group 1 `DecisionRouter.Route` entry reset, `SetEscapeHTML(false)`, internal `outboundReader`/`payloadResetter` interfaces, `agent.ErrMissingAPIKey` preserving `"API key"` substrings, and `signals/collector.go:210` `p.Ref.Namespace` + `firstContainerName` match live `kaiscore` without breaking `stubDecisionRouter` or existing tests — `kaiscore/pkg/agent/decision.go:104-192`, `kaiscore/pkg/agent/models.go:31-70`, `kaiscore/pkg/agent/agent_test.go:850`, `kaiscore/pkg/orchestrator/orchestrator_test.go:187-198`.
- `orchestrator_test.go:598` update (`ws.LastPayload == ""` AND `ws.SessionID == ""`) and `handleDiagnose` preserving `"Diagnosis:"` in `view.Title` align with `TestNaturalLanguageCapturedViewChipsAndContextSync` and `cli_test.go:305` — `kaiscore/pkg/orchestrator/orchestrator_test.go:528-601`, `kaiscore/cmd/kais-cli/cli_test.go:305`.
- Root `.golangci.yml` `cmd_boundary` and `cmd/kais-tui` wiring (`cfg.Fallback.SkinsDir -> Options.K9sSkinsDir`, `ErrNoLocalContexts` fallback condition) align with existing `kaiscore` packages — `kaiscore/pkg/config/config.go:61,76`, `kaiscore/pkg/k8s/context.go:19,53-55`, `kaiscore/cmd/kais-cli/root.go:74-94`.
- Step 5.2–5.4 verification, `scripts/verify.sh` `TODO:`/`FIXME:` gate (0 current hits), dual-module `Makefile` `cover` / `GOWORK=off` `build-cli`, leaf-directory `evals/eval-config.json` targets, and 2-commit ship sequence satisfy SDLC hooks and CI — `.githooks/pre-commit:40-131`, `scripts/check_docs_chain.py:210-317`, `scripts/check_feature_map.py:172-196`, `evals/run_evals.py:56-144`, `Makefile:71-123`.

## Actions Taken
- [ ] Fix `step1-redact-doc-labels-type-mismatch` in Step 1.2 (`case map[string]string:` in `(*Scrubber).scrubValue` at `kaiscore/pkg/redact/project.go:319-344`)
- [ ] Fix `step1-before-model-callback-ctx-race` in Step 1.2 (`agentCtx.Err()` + monotonic `turnGen` in `CallbackGuard` at `kaiscore/pkg/agent/callbacks.go:74-100` & `runtime.go`)
- [ ] Fold high-impact FYIs (`step1-defer-wipes-lastpayload-and-omits-diagnose-deep` at `plan:36`, `step2-glamour-v2-osc8-violates-sgr-only` non-SGR strip in `internal/tui/markdown.go`, `step1-2-workspace-midturn-s1-payload-cross-ctx`, and slashless `"k8s.io"` in Step 2.2) plus Round-3 Spec fixes into `v4` plan before Step 1.0 activation
- [ ] Re-run `plan-validator` or promote per human gate decision
