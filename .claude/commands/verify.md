---
description: Run the single-command verification suite (make verify) and validate zero regressions
---

Run `make verify` in the terminal to execute the full `kais` Go & SDLC quality verification suite:
- Artifact chain integrity (`bash ./scripts/check-artifacts.sh`)
- Shell & Python harness syntax checks (`bash -n`, `py_compile`)
- Go formatting, vet, and 3-rule `depguard` firewall lint (`gofmt`, `go vet ./...`, `golangci-lint run`)
- Race-enabled Go tests (`go test -race ./...`)
- Anti-shortcut scan (zero `TODO:` / `FIXME:` stubs in production directories)

If any check fails, analyze the failure and fix the implementation code. Never alter failing test assertions to mask a bug. Report the final test count and verification status clearly.
