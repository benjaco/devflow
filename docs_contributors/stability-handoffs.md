# Stability investigations for Ultra

## Ownership when another client replaces the daemon

Fixed. The two-client terminal regression originally failed on macOS when quitting dashboard A stopped the ready service started by client B. The dashboard now retains its verified daemon launch ID. A replacement daemon checks that ID before admitting cleanup.

Run the ownership cases on Unix or native Windows.

```sh
go test -count=3 ./internal/cli -run 'Test(BareDashboardEscapePreservesOwnedService|DashboardQuitPreservesAnotherClientsWatch)$'
go test -race ./pkg/daemon -run 'Test(OwnedStop|EnsureRejectsAnotherLaunch)'
```

The terminal cases cover adapter replacement, a fresh daemon running the same executable, normal owned shutdown and an existing detached watch. See the [test expectations](testing.md).

## Windows idle dashboard exit

Run on a native Windows host with the current checkout. The previous report
observed a decoded Escape after about four and a half idle minutes. The dashboard
now consumes that event. Its physical or terminal-host origin remains unknown.

1. Run the decoder and compiled-terminal regressions in PowerShell.

   ```powershell
   go test -count=5 ./pkg/tui -run TestApplicationEscapeDoesNotStopOwnedEnvironment
   go test -count=3 ./internal/cli -run TestBareDashboardEscapePreservesOwnedService
   ```

2. Use the source-build instructions in [Windows verification](windows-verification.md)
   and the disposable fixture in [exit diagnostic verification](exit-diagnostics-verification.md).
   Open bare Devflow in Windows Terminal and in the affected IDE terminal.
   Leave each idle for at least five minutes, then exercise dashboard Escape,
   help Escape and explicit quit. Record the terminal host, Devflow version,
   watch run and daemon PID before and after the idle period.
3. On an unexpected exit, correlate the decoded input, application return,
   parent-observed child exit and daemon stop request in the two existing logs.
   Classify the earliest observed boundary. If the symptom never recurs, report
   the hosts and duration tested and leave input provenance open.

## Explicit stop timeout during replacement setup

One macOS repetition of `TestDashboardQuitPreservesAnotherClientsWatch/same_binary_replacement` hit the five-second active-run stop deadline during `stop --all`, before client B started its watch or client A quit. The result reported that the service PID had exited by the time the daemon checked it. Six isolated repetitions and three repetitions of the full terminal cases then passed.

If this recurs, retain the daemon log and capture a goroutine dump at the timeout in the disposable fixture. Correlate service exit, output drain and final run completion. The outer stop wait covers all three. Process termination alone allows five seconds of grace and another 500 ms after a forced kill. Which stage delayed this stop is still unknown.
