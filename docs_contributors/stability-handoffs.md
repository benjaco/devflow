# Stability investigations for Ultra

## Ownership when another client replaces the daemon

Fixed. The two-client terminal regression originally failed on macOS when quitting dashboard A stopped the ready service started by client B. The dashboard now retains its verified daemon launch ID. A replacement daemon checks that ID before admitting cleanup.

Run the ownership cases on Unix or native Windows.

```sh
go test -count=3 ./internal/cli -run 'Test(BareDashboardEscapePreservesOwnedService|DashboardQuitPreservesAnotherClientsWatch)$'
go test -race ./pkg/daemon -run 'Test(OwnedStop|EnsureRejectsAnotherLaunch)'
```

The prior Windows fixture launched its own adapter copy. Removing this bypass
exposed a separate [native Windows failure](https://github.com/benjaco/devflow/actions/runs/48909149085/job/150419729543).
Client B could not rename the rebuilt adapter over the mapped `devflow-local.exe`.
The later cleanup EOF followed this setup error. Neither failure tested A's
quit against a replacement. The launcher now owns the private dashboard image.
Keep both clients on normal bootstrap. The [native Windows follow-up](https://github.com/benjaco/devflow/actions/runs/48910616270/job/150424721488)
passed all three replacement and attachment cases, owned quit and listener
lock reacquisition. See the [test expectations](testing.md#dashboard-and-lifecycle-stability).

A later two-client test stopped the daemon without replacing it. The owning
dashboard failed on quit because the listener was gone. An attached dashboard
still advertised a detached watch. Both cases now quit cleanly after confirmed
full stop. Missing listeners with retained ownership still report failure.

## Windows idle dashboard exit

The historical Windows PowerShell session logged a decoded Escape with no
modal after 271 idle seconds, then exited normally and stopped its services.
An idle dashboard should remain open. The current handler consumes Escape.
Default CI covers five virtual minutes of idle application and decoder time.
The native Windows job also leaves a real ConPTY idle for five minutes and
verifies a synced flush of the unchanged watch before touching the keyboard.
The historical log leaves the source of the decoded event unknown.

The Ultra review reproduced separate accidental exits with Alt+Q, a Win32
Alt+Q report and a bracketed paste containing `q`. All three reached
`quit_binding` through the real launcher. Modified `q` no longer quits.
Bracketed paste stays out of shortcuts, including pasted Ctrl+C. Unframed
characters remain indistinguishable from typing. These cases do not explain
the historical `decoded_escape`.

The [first Win32 Alt+Q run](https://github.com/benjaco/devflow/actions/runs/49014677904/job/150761868583)
on 4486f1e timed out with help visible and the service ready. ConPTY buffered
the fixture's bare Escape after a Win32 report. The later EOF came from
cleanup. The job stopped before the five-minute repeat. With [complete Win32
reports](testing.md#dashboard-and-lifecycle-stability), the [native follow-up](https://github.com/benjaco/devflow/actions/runs/49016845482/job/150768877402)
passed all three input cases and the five-minute ConPTY test (303.86 seconds
including setup and shutdown). The affected IDE remains the next place to
trace the source of the historical Escape.

1. Run the decoder and compiled-terminal regressions in PowerShell.

   ```powershell
   go test -count=5 ./pkg/tui -run TestApplicationEscapeDoesNotStopOwnedEnvironment
   go test -count=3 ./internal/cli -run TestDashboardIgnoresModifiedAndPastedQuit
   $env:DEVFLOW_TEST_DASHBOARD_IDLE = "1"
   go test -count=1 -v ./internal/cli -run TestBareDashboardEscapePreservesOwnedService
   Remove-Item Env:DEVFLOW_TEST_DASHBOARD_IDLE
   ```

2. Use the source-build instructions in [Windows verification](windows-verification.md)
   and the disposable fixture in [exit diagnostic verification](exit-diagnostics-verification.md).
   Open bare Devflow in Windows Terminal and in the affected IDE terminal.
   Leave each idle for at least five minutes, then exercise dashboard Escape,
   help Escape and explicit quit. Record the terminal host, Devflow version,
   watch run, service PID and daemon PID before and after the idle period.
   Use `devflow flush --json` from a second shell and require `started=false`
   and the same ready service before explicit quit.
3. On an unexpected exit, correlate the decoded input, application return,
   parent-observed child exit and daemon stop request in the two existing logs.
   An exit before a decoded event points to a different path. If Escape
   recurs, compare the hosts with input tracing from the terminal host or
   an upstream decoder hook. Distinguish a Win32 key report from a lone
   ESC prefix that expired. Existing Devflow logs cannot separate them.

## Explicit stop timeout during replacement setup

One macOS repetition of `TestDashboardQuitPreservesAnotherClientsWatch/same_binary_replacement` hit the five-second active-run stop deadline during `stop --all`, before client B started its watch or client A quit. The result reported that the service PID had exited by the time the daemon checked it. Six isolated repetitions and three repetitions of the full terminal cases then passed.

The separate `TestStopWaitsForDefaultGraceEscalation` reproduced a definite
deadline collision. A ready child exhausted the default five-second grace and
needed a forced kill. Explicit stop returned `resource_conflict` and dashboard
quit returned `deadline exceeded`. Both now wait for escalation and completion.
The original sleeping helper had no custom shutdown protocol.

On [macOS after the stop fix](https://github.com/benjaco/devflow/actions/runs/48910616270/job/150424721394),
dashboard quit succeeded and released the lease, but the stopped attempt
retained `logsComplete=false`. The output drain expired during process grace.
`TestAttemptCompletionDrainsAfterSlowStop` reproduced this ordering three
times. The shared drain now begins after the batch stops. This failure reached
the final evidence check and does not explain the earlier setup timeout.

The Ultra review reproduced a separate deadlock with two real CLI clients.
Run `go test -count=3 ./internal/cli -run '^TestStopAllInterruptsQueuedTaskStop$'`.
While a service awaited readiness, `stop --task` held the transition mutex
waiting for the controller. Full stop could not cancel the watch. The daemon
now releases the mutex at handoff and leaves status writes to the controller.
A delayed stop reply previously marked generation two stopped after restart.
The original sleeping-helper report had no concurrent scoped stop.

Two other shutdown checks exposed incorrect evidence. A child closing both
streams before `Stop` returned a signal error from `Wait`. A canceled flush
probe could still append output after `logsComplete=true`. The process now
checks stop intent after waiting and the engine tracks flush writers through
their actual return. See [shutdown tests](testing.md#dashboard-and-lifecycle-stability).

All ten Ultra repetitions passed with
`go test -count=10 ./internal/cli -run 'TestDashboardQuitPreservesAnotherClientsWatch/same_binary_replacement$'`.
Expect one successful full stop before B starts. If it recurs, capture
the fixture daemon's goroutines and retained run at the failed stop, before
cleanup. Compare process wait, pipe readers, attempt completion and run-store
writes. A dead PID alone cannot distinguish them.

## Linux readiness setup

[First attempt on Linux stable](https://github.com/benjaco/devflow/actions/runs/47651711344/job/146089102628)
reported `service did not reach readiness` at 6.06 seconds, before the test
triggered service exit. A retry passed. All 100 isolated macOS repetitions
passed. Holding the shared instance-index lock through engine startup on macOS
reproduced the same failure at 6.05 seconds, including the deferred three-second
stop wait. That demonstrates interference without establishing the CI cause.

The compiled CLI also blocked on a held user index lock with a valid existing
registration. For a first registration, even an accepted `runs cancel` left
both direct and daemon executions waiting. All three cases failed in
`go test -count=1 ./internal/cli -run '^TestInstanceIndexContention$'`.
Resolution now reuses an exact mapping and lets cancellation interrupt
registration. These cases are separate from the earlier fixture isolation.

Run `go test -count=20 ./pkg/daemon -run '^TestConfirmedServiceExitAllowsLaterDaemonExecution$'`.
The fixture now uses a private registry and passed 20 repetitions with
successful flushes of both watches. If setup fails again, retain its
status and join stack. No registration points to initialization or admission.
A registered handle and pending status point to readiness or persistence.
Compare under concurrent package load with the isolated run.

Two separate readiness problems reproduced with the compiled CLI on 73f2ce4.
Restart after full stop read the previous run's status, accepting an old PID
or rejecting a healthy replacement. Flush checked the default endpoint
instead of the one prepared for the running service. Both now have
[positive and negative regressions](testing.md#dashboard-and-lifecycle-stability).
The historical Linux timeout occurred during initial setup. These findings
do not establish its cause.

## Restart confirmation setup

The first local normal suite after the drain fix ran alongside the race suite
and missed the restart confirmation on macOS. The test expects confirmation
then selection. Before fixture isolation, holding the disposable user
`instance-index.lock` for 2.5 seconds at the replacement engine's Git lookup
reproduced the two-second timeout. The syscall trace attributed 2.50 seconds
to `registerIndex` before the callback. With a private index the same probe
passed in 0.46 seconds. The original run had no trace.

All 20 repetitions passed with
`go test -race -count=20 ./pkg/daemon -run '^TestLifecycleReplacementPreservesExplicitPromptPolicy$/^restart$'`.
On recurrence, capture a Go execution trace. One task call points to startup
or admission. Two calls warrant checking the replacement run's pending prompts
and any `interaction_required` error before attributing the timeout to policy.

## Adapter inspection timeout on macOS

One macOS arm64 race suite running alongside the normal suite timed out at
90 seconds in `TestBootstrapInspectionPreservesWatcherAfterAdapterRebuild/metadata`.
After changing the action label, `action list --json` should return the new
label while preserving the original watcher. Both streams were empty. The
test never reached preview or ownership checks for this edit.

Run `go test -race -count=8 -v ./internal/cli -run '^TestBootstrapInspectionPreservesWatcherAfterAdapterRebuild$'`
alongside the same command without `-race`. Both rounds of 16 follow-ups
passed. The second round sampled bootstrap lifetimes up to 1.55 seconds.
During concurrent full suites, two slower launchers were in child wait
when sampled and finished in 23.64 and 15.20 seconds. Those samples do not
identify the original stall.

On recurrence, sample the test's child and descendants during the stall.
A running Go builder or linker places the delay before publication. With no
builder, check for a bootstrap lock wait versus a process already executing
`devflow-local`. Capture the generated build directory and adapter identity
before cleanup. The failure output alone cannot identify the waiting stage.

Separate fixed publication bug. A failed key write after an adapter edit
allowed a later rollback to reuse the edited executable under the original
key. The real CLI returned the wrong label while the watcher was healthy.
The `failed_metadata_publication` subtest now verifies the original label
and ownership after rollback. This case returned an error immediately.
