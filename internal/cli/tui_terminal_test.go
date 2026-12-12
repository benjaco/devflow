package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benjaco/devflow/internal/execution"
	"github.com/benjaco/devflow/internal/testutil"
	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/instance"
)

func TestBareDashboardEscapePreservesOwnedService(t *testing.T) {
	var idle time.Duration
	if os.Getenv("DEVFLOW_TEST_DASHBOARD_IDLE") == "1" {
		idle = 5 * time.Minute
	}
	testOwnedDashboardInput(t, "", idle)
}

const win32AltQ = "\x1b[81;16;113;1;2;1_"

func TestDashboardIgnoresModifiedAndPastedQuit(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"alt_q", "\x1bq"},
		{"win32_alt_q", win32AltQ},
		{"bracketed_paste", "\x1b[200~q\x1b[201~"},
	} {
		t.Run(tc.name, func(t *testing.T) { testOwnedDashboardInput(t, tc.input, 0) })
	}
}

func testOwnedDashboardInput(t *testing.T, input string, idle time.Duration) {
	t.Helper()
	isolateJSONContractState(t)
	worktree := t.TempDir()
	writeLocalProjectFile(t, worktree, actionInspectionProjectSource)
	id, root, err := instance.IDForWorktree(worktree)
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "terminal.log")
	t.Cleanup(func() { stopJSONContractDaemon(t, root) })
	terminal := startDashboardTerminal(t, root, log, idle)
	tuiLog := instance.LogPath(root, id, "tui")
	t.Cleanup(func() {
		if t.Failed() {
			for _, path := range []string{log, tuiLog, instance.LogPath(root, id, "daemon")} {
				data, _ := os.ReadFile(path)
				t.Logf("%s: %s", filepath.Base(path), data[max(0, len(data)-(8<<10)):])
			}
		}
	})
	waitForLog := func(entry string, count int) {
		t.Helper()
		t.Logf("waiting for %q occurrence %d", entry, count)
		waitForCondition(t, time.Minute, func() bool {
			data, _ := os.ReadFile(tuiLog)
			if !terminal.Alive() {
				t.Fatalf("TUI exited waiting for %q: %v", entry, terminal.Wait())
			}
			return strings.Count(string(data), entry) >= count
		})
	}
	waitForLog("event=terminal_initialized", 1)
	before := flushDashboardWatch(t, root, id)
	if idle > 0 {
		// Leave the actual terminal untouched past the reported 271 seconds.
		t.Logf("leaving the owned dashboard idle for %s", idle)
		exited := make(chan error, 1)
		go func() { exited <- terminal.Wait() }()
		select {
		case err := <-exited:
			t.Fatalf("dashboard exited without terminal input: %v", err)
		case <-time.After(idle):
		}
		if after := flushDashboardWatch(t, root, id); after != before {
			t.Fatalf("idle watch changed: before=%+v after=%+v", before, after)
		}
	}
	write := func(keys string) {
		t.Helper()
		if err := terminal.WriteString(keys); err != nil {
			t.Fatal(err)
		}
	}
	escape, help, quit := "\x1b", "?", "q"
	if input == win32AltQ {
		// After a Win32 key report ConPTY buffers a lone ESC as the start
		// of another sequence. Use complete key reports throughout this case.
		escape = "\x1b[27;1;27;1;0;1_"
		help = "\x1b[191;53;63;1;16;1_"
		quit = "\x1b[81;16;113;1;0;1_"
	}
	// Wait for each decoded event. Sending the keys together exercises a
	// different terminal sequence and can hide the isolated Escape regression.
	write(escape)
	waitForLog("event=dashboard_escape_ignored", 1)
	if input != "" {
		// The following help dialog proves the loop processed the input
		// and remained interactive before we check the live watch.
		write(input)
	}
	write(help)
	write(escape)
	waitForLog("modal=help", 1)
	write(escape)
	waitForLog("event=dashboard_escape_ignored", 2)
	if after := flushDashboardWatch(t, root, id); after != before {
		t.Fatalf("terminal input changed the watch: before=%+v after=%+v", before, after)
	}
	write(quit)
	waitForCondition(t, 30*time.Second, func() bool {
		return !terminal.Alive() && !instance.ProcessAlive(before.daemonPID) && !instance.ProcessAlive(before.servicePID)
	})
	if err := terminal.Wait(); err != nil {
		t.Fatalf("explicit quit: %v", err)
	}
	if owner, err := execution.ReadOwner(root); err != nil || owner != nil {
		t.Fatalf("owned quit left watch ownership: %+v, %v", owner, err)
	}
	data, err := os.ReadFile(tuiLog)
	if err != nil || strings.Count(string(data), "event=tui_exit_requested") != 1 || !strings.Contains(string(data), "event=tui_exit_requested reason=quit_binding") {
		t.Fatalf("expected q to be the only quit request: %v\n%s", err, data)
	}
}

func TestDashboardQuitPreservesAnotherClientsWatch(t *testing.T) {
	for _, scenario := range []string{"adapter_replacement", "same_binary_replacement", "preexisting_detached"} {
		t.Run(scenario, func(t *testing.T) {
			isolateJSONContractState(t)
			worktree := t.TempDir()
			writeLocalProjectFile(t, worktree, actionInspectionProjectSource)
			id, root, err := instance.IDForWorktree(worktree)
			if err != nil {
				t.Fatal(err)
			}
			call := func(args ...string) {
				t.Helper()
				out, stderr, err := runJSONContractCommand(t, root, args...)
				if err != nil {
					t.Fatalf("%v: %v\n%s\n%s", args, err, out, stderr)
				}
			}
			var pids []int
			t.Cleanup(func() {
				stopJSONContractDaemon(t, root)
				waitForCondition(t, 10*time.Second, func() bool {
					for _, pid := range pids {
						if instance.ProcessAlive(pid) {
							return false
						}
					}
					return true
				})
			})
			watchIdentity := func() dashboardWatch {
				t.Helper()
				watch := flushDashboardWatch(t, root, id)
				pids = append(pids, watch.daemonPID, watch.servicePID)
				return watch
			}
			var expected dashboardWatch
			if scenario == "preexisting_detached" {
				call("watch", "up", "--detach", "--json")
				expected = watchIdentity()
			}
			log := filepath.Join(t.TempDir(), "terminal.log")
			terminal := startDashboardTerminal(t, root, log, 0)
			waitForCondition(t, time.Minute, func() bool {
				if !terminal.Alive() {
					t.Fatalf("dashboard exited during startup: %v", terminal.Wait())
				}
				data, _ := os.ReadFile(instance.LogPath(root, id, "tui"))
				return strings.Contains(string(data), "event=terminal_initialized")
			})
			if scenario != "preexisting_detached" {
				first := watchIdentity()
				if scenario == "adapter_replacement" {
					writeLocalProjectFile(t, root, actionInspectionProjectSource+"\n// revision B\n")
				} else {
					call("stop", "--all", "--json")
				}
				call("watch", "up", "--detach", "--json")
				expected = watchIdentity()
				if first.daemonPID == expected.daemonPID || first.servicePID == expected.servicePID || first.lease == expected.lease {
					t.Fatalf("expected a new daemon, service and lease: first=%+v replacement=%+v", first, expected)
				}
			}
			if err := terminal.WriteString("q"); err != nil {
				t.Fatal(err)
			}
			waitForCondition(t, 30*time.Second, func() bool { return !terminal.Alive() })
			if err := terminal.Wait(); err != nil {
				t.Fatalf("dashboard quit: %v", err)
			}
			if scenario == "preexisting_detached" {
				out, err := os.ReadFile(log)
				if err != nil || !strings.Contains(string(out), "remains") {
					t.Fatalf("missing detached watch reminder: %v\n%s", err, out[max(0, len(out)-512):])
				}
			}
			if !instance.ProcessAlive(expected.daemonPID) || !instance.ProcessAlive(expected.servicePID) {
				t.Fatalf("dashboard quit stopped another client's watch: %+v", expected)
			}
			if after := watchIdentity(); after != expected {
				t.Fatalf("watch replaced during quit: before=%+v after=%+v", expected, after)
			}
			if images, err := filepath.Glob(filepath.Join(root, ".devflow", "bin", "dashboard-*")); err != nil || len(images) != 0 {
				t.Fatalf("dashboard left executable copies: %v, %v", images, err)
			}
		})
	}
}

func startDashboardTerminal(t *testing.T, root, log string, idle time.Duration) *testutil.Terminal {
	t.Helper()
	// Keep the parent alive until cleanup can quit the Windows dashboard child.
	ctx, cancel := context.WithTimeout(context.Background(), idle+2*time.Minute)
	t.Cleanup(cancel)
	terminal := testutil.StartTerminal(t, ctx, buildBootstrapBinary(t), root, log, map[string]string{
		envBootstrapEntry: "1", envBootstrapRoot: testutil.RepoRoot(t), "TERM": "xterm-256color",
	})
	t.Cleanup(func() {
		if terminal.Alive() {
			_ = terminal.WriteString("q")
			deadline := time.Now().Add(10 * time.Second)
			for terminal.Alive() && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
		}
		terminal.Stop(t)
	})
	return terminal
}

type dashboardWatch struct {
	daemonPID, servicePID   int
	runID, attemptID, lease string
}

// Flush can start a missing watch. Check the reply and the live lock so a
// new watch or a retained snapshot cannot pass for the original execution.
func flushDashboardWatch(t *testing.T, root, id string) dashboardWatch {
	t.Helper()
	out, stderr, err := runJSONContractCommand(t, root, "flush", "up", "--timeout", "30s", "--json")
	if err != nil {
		t.Fatalf("flush: %v\n%s\n%s", err, out, stderr)
	}
	var flush api.FlushResult
	if err := json.Unmarshal([]byte(out), &flush); err != nil || !flush.Success || !flush.Synced || flush.Started || len(flush.Services) != 1 {
		t.Fatalf("expected a successful flush of the existing watch: %v\n%s", err, out)
	}
	ref, err := instance.LoadDaemon(root, id)
	if err != nil || ref.PID <= 0 {
		t.Fatalf("daemon identity: %+v, %v", ref, err)
	}
	state, err := instance.LoadStatus(root, id)
	if err != nil {
		t.Fatal(err)
	}
	svc := state.Nodes["harmless"]
	probe := flush.Services[0]
	if !svc.Ready || svc.PID <= 0 || svc.AttemptID == "" || svc.RunID == "" || !probe.Ready || !probe.Alive || probe.PID != svc.PID || flush.RunID != svc.RunID {
		t.Fatalf("service identity: %+v, flush: %s", svc, out)
	}
	lease, err := execution.Acquire(root, execution.Owner{Kind: "dashboard-test"})
	if lease != nil {
		_ = lease.Release()
	}
	var conflict *execution.ConflictError
	if !errors.As(err, &conflict) || conflict.RecoveryRequired || conflict.Owner == nil || conflict.Owner.PID != ref.PID || conflict.Owner.Token == "" {
		t.Fatalf("watch lease not held by daemon %d: %v", ref.PID, err)
	}
	return dashboardWatch{daemonPID: ref.PID, servicePID: svc.PID, runID: svc.RunID, attemptID: svc.AttemptID, lease: conflict.Owner.Token}
}
