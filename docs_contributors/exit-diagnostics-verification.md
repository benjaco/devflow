# Exit diagnostic verification

DevFlow records observations at its existing TUI, bootstrap and daemon
boundaries. It uses stock tcell/tview for terminal input, decoding and lifecycle.
The existing `tui.log` and `daemon.log` remain the evidence sources:

```sh
devflow logs tui --tail 200 --json
devflow logs daemon --tail 200 --json
```

These commands bypass adapter compilation, but still select the project's CLI
version. If version selection itself fails, read the retained files directly at
`.devflow/logs/<instance-id>/tui.log` and `daemon.log`.

## Checks

Run `go test ./...`, `go test -race ./...` and `go vet ./...`. The existing
Windows CI job executes native child-process tests; cross-compilation alone
does not verify Windows exit status or console interruption.

Focused regressions should establish:

- Decoded Escape/Ctrl+C and the handler's decision are separate observations.
  Dashboard Escape is ignored, including repeated/modified events; modal Escape
  still cancels locally. Neither produces an application exit. Printable input
  and prompt answers are excluded; `q` is recorded only as an executed binding.
- The pinned tcell processor's real timer runs under virtual time. A delayed
  lone ESC prefix, complete/fragmented Win32 Escape reports and nested reports
  cannot stop the dashboard or call owned cleanup. Explicit quit still does.
- Backend identity comes from public tcell APIs. Application-loop return is
  recorded before owned cleanup, with no claim about user intent.
- The initiating failure survives later cleanup. Existing panic/runtime crash
  output remains available in the TUI log.
- Windows bootstrap retains the actual child status, including unsigned decimal
  and hex, and separately records parent cancellation/control/termination.
  Output ownership and native exit behavior remain unchanged.
- For a matching daemon, the TUI's stop request ID connects the caller record,
  cleanup outcome and shutdown. A replacement returns before cleanup admission.
  The old dashboard records `daemon_cleanup_skipped` with that request ID.
- Diagnostic-log inspection changes no services or retained evidence and keeps
  the existing JSONL output contract.

For an interactive smoke, use the harmless
[existing demo](../examples/github-actions/README.md) in a disposable directory.
Launch bare `devflow` there. Leave it idle, press Escape repeatedly on the
dashboard, then open help and use Escape to close it. Verify the dashboard and
services remain active throughout, then quit with `q`.
Inspect both logs and confirm only the fixture-owned daemon stops. Compare IDE
terminals with Windows Terminal/PowerShell when investigating native behavior.

## Delayed Escape investigation (2026-10-05)

The pinned [tcell v2.13.10 input processor](https://github.com/gdamore/tcell/blob/v2.13.10/input.go)
can emit Escape after a lone ESC prefix waits past its 50 ms expiry/60 ms timer.
A delay after `ESC [` or `ESC O` does not itself trigger that callback. Complete
Win32 Escape reports and nested reports are separate paths covered by the tests.

The regression uses tcell's actual decoder under virtual time, then replays its
events through the application loop. It failed before the fix by reaching owned
cleanup. Dashboard Escape is now ignored, including repeated/modified events;
modal cancellation and explicit quit retain their existing behavior.

The original idle input source remains unconfirmed. This patch retains stock
terminal startup and existing decoded-control diagnostics; deeper input
instrumentation is deferred. Native Windows console/IDE verification remains a
separate check.

The reduced patch passes full normal/race suites on macOS arm64 / Go 1.27.1,
with Delve excluded from the test PATH because Developer Tools security is
disabled. Vet, affected-package Staticcheck, CLI/example builds, version JSON,
Windows TUI test compilation and formatting/diff checks pass. Evidence:
`/tmp/devflow-escape-patch-{full,race,tui}.log`.

The default suite now includes a compiled bare-CLI terminal smoke. Run
`go test -count=1 ./internal/cli -run TestBareDashboardEscapePreservesOwnedService`.
On macOS this passed with the current handler and failed at the first Escape
when the previous quit behavior was restored in a disposable copy. The same
test selects ConPTY on Windows. The separate [Windows handoff](stability-handoffs.md)
covers the historical idle condition and IDE terminal.

## Limits

A decoded key does not prove a physical keypress or user intent. Native Windows
key records, internal parser decisions/timeouts and reader failures hidden by
tcell are unavailable through these hooks. Deeper observation needs upstream
support rather than a DevFlow-maintained terminal implementation.

If the process and its observer both disappear, these logs cannot supply an
unknown exit status, stack or cause. There is no session index or automatic
incomplete-session diagnosis. Logs append across restarts without new retention
machinery. Raw crash output can contain sensitive data; review it before sharing.
Keep personal paths, consumer-project details and copied incident identifiers
out of contributor documentation.
