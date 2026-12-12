# Changelog

## 0.8.2 (2026-12-12)

<!-- Release notes generated using configuration in .github/release.yml at main -->

## What's Changed
### 🚀 Features
* feat(onboarding): zero-friction Kopilot onboarding, :connect, Vertex ADC, S1 router & 0600 credential store by @cc4i in https://github.com/cc4i/kais/pull/34


**Full Changelog**: https://github.com/cc4i/kais/compare/v0.8.1...v0.8.2

## 0.8.1 (2026-12-12)

<!-- Release notes generated using configuration in .github/release.yml at main -->

## What's Changed
### 🐛 Bug Fixes
* fix(release): declare explicit Homebrew cask zap.trash paths by @cc4i in https://github.com/cc4i/kais/pull/31
* fix(tui): enable live watch refresh for namespaces and resource tables by @cc4i in https://github.com/cc4i/kais/pull/33


**Full Changelog**: https://github.com/cc4i/kais/compare/v0.8.0...v0.8.1

## 0.8.0 (2026-12-10)

<!-- Release notes generated using configuration in .github/release.yml at main -->

## What's Changed
### 🚀 Features
* feat(ci): Gemini-written adk-python-style release notes by @cc4i in https://github.com/cc4i/kais/pull/28
### 🐛 Bug Fixes
* fix(ci): run release-notes regeneration from the default branch by @cc4i in https://github.com/cc4i/kais/pull/30


**Full Changelog**: https://github.com/cc4i/kais/compare/v0.7.0...v0.8.0

## 0.7.0 (2026-12-09)

<!-- Release notes generated using configuration in .github/release.yml at main -->

## What's Changed
### 🚀 Features
* feat: daily-driver P0-P1.6, M020 local CLI + GCP MCPs, session restore, and HITL UX by @cc4i in https://github.com/cc4i/kais/pull/26


**Full Changelog**: https://github.com/cc4i/kais/compare/v0.6.1...v0.7.0

## 0.6.1 (2026-12-09)

<!-- Release notes generated using configuration in .github/release.yml at main -->

## What's Changed
### 🔧 Other Changes
* docs(readme): overhaul README with v0.6.0 TUI showcase and issue templates by @cc4i in https://github.com/cc4i/kais/pull/23


**Full Changelog**: https://github.com/cc4i/kais/compare/v0.6.0...v0.6.1

## [0.6.0](https://github.com/cc4i/kais/compare/v0.5.1...v0.6.0) (2026-12-08)


### Features

* **kopilot,tui:** overhaul Kopilot precision/skills/sessions and add pane-scoped clipboard copy ([#21](https://github.com/cc4i/kais/pull/21)) ([16b9ac9](https://github.com/cc4i/kais/commit/16b9ac9d71d741f8b7cd5d55607f440541778d0b))

## [0.5.1](https://github.com/cc4i/kais/compare/v0.5.0...v0.5.1) (2026-12-07)


### Bug Fixes

* **tui:** accept palette hints on Enter, alias :hubble, and add all-namespaces picker/hotkey ([#19](https://github.com/cc4i/kais/pull/19)) ([72e3cb0](https://github.com/cc4i/kais/commit/72e3cb0999cabf6c1953200e8615c164f193279e))

## [0.5.0](https://github.com/cc4i/kais/compare/v0.4.1...v0.5.0) (2026-12-07)


### Features

* **dpv2:** GKE Dataplane V2 eBPF/Hubble observability and network telemetry ([#17](https://github.com/cc4i/kais/pull/17)) ([c8bcce3](https://github.com/cc4i/kais/commit/c8bcce3e701935a32ed7968aa2f7e8373ed98894))

## [0.4.1](https://github.com/cc4i/kais/compare/v0.4.0...v0.4.1) (2026-12-06)


### Features

* **tables:** prebaked Gateway API views and env-safe test isolation ([#15](https://github.com/cc4i/kais/pull/15)) ([163db8d](https://github.com/cc4i/kais/commit/163db8dba97dbcd8b63beb590c4cfc101a0bcfd5))

## [0.4.0](https://github.com/cc4i/kais/compare/v0.3.0...v0.4.0) (2026-12-06)


### Features

* **tables:** customizable resource table columns, prebaked views and views.yaml ([#13](https://github.com/cc4i/kais/pull/13)) ([6cc87a7](https://github.com/cc4i/kais/commit/6cc87a7072f8896700d3c52e549e0921c775e341))

## [0.3.0](https://github.com/cc4i/kais/compare/v0.2.1...v0.3.0) (2026-12-06)


### Features

* **agent:** embed conditional retrieving-developer-knowledge skill and fallback API key ([#12](https://github.com/cc4i/kais/pull/12)) ([ca7bb01](https://github.com/cc4i/kais/commit/ca7bb01f2f0a36295291b745882d23addcce4387))
* **tui:** add log/YAML line wrapping, default mouse controls, and clamped Kopilot scroll ([#10](https://github.com/cc4i/kais/pull/10)) ([5b37fd4](https://github.com/cc4i/kais/commit/5b37fd4a4b4ed3089ce9fd9f47c18669d609d40f))

## [0.2.1](https://github.com/cc4i/kais/compare/v0.2.0...v0.2.1) (2026-12-05)


### Bug Fixes

* **ci:** allow major action upgrades in release eval and test assertions ([#8](https://github.com/cc4i/kais/pull/8)) ([c79bbea](https://github.com/cc4i/kais/commit/c79bbea284bed239b792e12f17c62211d5be1795))

## [0.2.0](https://github.com/cc4i/kais/compare/v0.1.0...v0.2.0) (2026-12-04)


### Features

* **agent,tui:** clean right-only KAIS logo, add natural Kopilot + Google Search tool, and connect Developer Knowledge MCP ([516b153](https://github.com/cc4i/kais/commit/516b1537f6367670b949c559d79a1cd143603e5d))
* initialize kais with AI-Native SDLC layout and kick-off references ([f608495](https://github.com/cc4i/kais/commit/f608495323498c809f918d56e12e66b8591f423f))
* **phase0:** bootstrap standalone kaiscore module, 3-rule firewall, pkg/engine, and pkg/config ([78657f2](https://github.com/cc4i/kais/commit/78657f25df736f375af0f39470bd3a7443daefc5))
* **phase1.5:** LLM-only natural language pipeline and local-only kubectx switching ([3948d64](https://github.com/cc4i/kais/commit/3948d641e60e40c59f7293c47c7dc8d2906173a6))
* **phase1:** implement kaiscore engine, deep signals, S1/S2 orchestrator, ADK runtime, and kais-cli ([6999b74](https://github.com/cc4i/kais/commit/6999b744bad6f70ba8c7541c23b7e3858281afbc))
* **phase2b:** unblock Gemini 3 ThoughtSignature, stream live thinking, and overhaul TUI visuals ([4893c3b](https://github.com/cc4i/kais/commit/4893c3b4e19da4d9cd2f0f2f824b3ab16d3cf839))
* **phase2:** implement Bubble Tea v2 TUI shell (cmd/kais-tui, internal/tui) and kaiscore seams ([bee4425](https://github.com/cc4i/kais/commit/bee442505dea3bdc87fcdca2ef7bc2f7bfb63372))
* **phase3:** add async System-1 enrichment, 4 :dash SRE cockpits, live 2D graph, KAIS logo, and Kopilot branding ([557e3a5](https://github.com/cc4i/kais/commit/557e3a569ca57b747d873c9026b3d6337a9a8907))
* **phase4.1:** add structural audit sanitization, :audit, and safe RFC 7396 kais undo ([a6f13b5](https://github.com/cc4i/kais/commit/a6f13b544d0d864e6dc67d27e017436adc0a86de))
* **phase4.2:** add optional read-only ADK MCP connectors and pure-Go stdio transport ([cce86ed](https://github.com/cc4i/kais/commit/cce86edba979b86c7ee4d10f3549))
* **phase4.3:** add ADK HITL dry-run remediation, PDB guards, and 60s rollout watch ([6b7e876](https://github.com/cc4i/kais/commit/6b7e876ef0c4c4ced8ff5f9084b8b14b77fb48b1))
* **phase4b:** add dynamic TUI resize, tidy 3-row header, live model/policy switching, and : command palette ([872c1c0](https://github.com/cc4i/kais/commit/872c1c056368ee2568c501e46f845cf6410a0be2))
* **release:** add release-please, GoReleaser v2 Homebrew Cask, SLSA, version wiring, and docs audit ([5d2b42a](https://github.com/cc4i/kais/commit/5d2b42a39d6ee73d507a2abfaba1826593129552))
* **tui:** pin persistent 3-row KAIS header logo with version and by CC ([0f24e75](https://github.com/cc4i/kais/commit/0f24e759d034815e8731902136658ab670d1708e))


### Bug Fixes

* **ci:** resolve golangci-lint findings and track Milestone 009 intent ([62efc13](https://github.com/cc4i/kais/commit/62efc136ee572f7abfa62714dd26eca54f68d7ff))
* **lint:** resolve all golangci-lint v2 findings across kaiscore and root ([2de8794](https://github.com/cc4i/kais/commit/2de8794393466833cf7f19f0001e35eed3038ef1))
* **phase1:** wire ask --session, models --check, undo --yes, and remove dead latencies slice ([7b541a8](https://github.com/cc4i/kais/commit/7b541a887d9050a3943d86c1ec8d383719380eb0))
