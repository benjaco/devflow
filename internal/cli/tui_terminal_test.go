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
	isolateJSONContractState(t)
	worktree := t.TempDir()
	writeLocalProjectFile(t, worktree, actionInspectionProjectSource)
	id, root, err := instance.IDForWorktree(worktree)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	log := filepath.Join(t.TempDir(), "terminal.log")
	terminal := testutil.StartTerminal(t, ctx, buildBootstrapBinary(t), root, log, map[string]string{
		envBootstrapEntry: "1", envBootstrapRoot: testutil.RepoRoot(t), "TERM": "xterm-256color",
	})
	t.Cleanup(func() {
		stopJSONContractDaemon(t, root)
		terminal.Stop(t)
	})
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
		deadline, _ := ctx.Deadline()
		waitForCondition(t, time.Until(deadline), func() bool {
			data, _ := os.ReadFile(tuiLog)
			if !terminal.Alive() {
				t.Fatalf("TUI exited waiting for %q: %v", entry, terminal.Wait())
			}
			return strings.Count(string(data), entry) >= count
		})
	}
	waitForLog("event=terminal_initialized", 1)
	var service api.NodeStatus
	waitForCondition(t, 30*time.Second, func() bool {
		state, err := instance.LoadStatus(root, id)
		if err != nil {
			return false
		}
		service = state.Nodes["harmless"]
		return service.Ready && service.PID > 0
	})
	owner, err := instance.LoadDaemon(root, id)
	if err != nil || owner.PID <= 0 {
		t.Fatalf("daemon identity: %+v, %v", owner, err)
	}
	write := func(keys string) {
		t.Helper()
		if err := terminal.WriteString(keys); err != nil {
			t.Fatal(err)
		}
	}
	// Wait for each decoded event. Sending the keys together exercises a
	// different terminal sequence and can hide the isolated Escape regression.
	write("\x1b")
	waitForLog("event=dashboard_escape_ignored", 1)
	write("?")
	write("\x1b")
	waitForLog("modal=help", 1)
	write("\x1b")
	waitForLog("event=dashboard_escape_ignored", 2)
	if !instance.ProcessAlive(owner.PID) || !instance.ProcessAlive(service.PID) {
		t.Fatalf("Escape stopped the owned daemon %d or service %d", owner.PID, service.PID)
	}
	write("q")
	waitForCondition(t, 30*time.Second, func() bool {
		return !terminal.Alive() && !instance.ProcessAlive(owner.PID) && !instance.ProcessAlive(service.PID)
	})
	if err := terminal.Wait(); err != nil {
		t.Fatalf("explicit quit: %v", err)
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
			call := func(args ...string) string {
				t.Helper()
				out, stderr, err := runJSONContractCommand(t, root, args...)
				if err != nil {
					t.Fatalf("%v: %v\n%s\n%s", args, err, out, stderr)
				}
				return out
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
			watchIdentity := func() (int, api.NodeStatus) {
				t.Helper()
				out := call("flush", "up", "--timeout", "30s", "--json")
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
				if !svc.Ready || svc.PID <= 0 || svc.AttemptID == "" || !probe.Ready || !probe.Alive || probe.PID != svc.PID || flush.RunID != svc.RunID {
					t.Fatalf("service identity: %+v, flush: %s", svc, out)
				}
				pids = append(pids, ref.PID, svc.PID)
				return ref.PID, svc
			}
			var expectedDaemon int
			var expectedService api.NodeStatus
			if scenario == "preexisting_detached" {
				call("watch", "up", "--detach", "--json")
				expectedDaemon, expectedService = watchIdentity()
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			t.Cleanup(cancel)
			dashboardCLI := buildBootstrapBinary(t)
			env := map[string]string{envBootstrapEntry: "1", envBootstrapRoot: testutil.RepoRoot(t), "TERM": "xterm-256color"}
			terminal := testutil.StartTerminal(t, ctx, dashboardCLI, root, filepath.Join(t.TempDir(), "terminal.log"), env)
			t.Cleanup(func() {
				if terminal.Alive() {
					// On Windows the bootstrap parent and the dashboard are distinct
					// processes. Give the dashboard a chance to release its image.
					_ = terminal.WriteString("q")
					deadline := time.Now().Add(10 * time.Second)
					for terminal.Alive() && time.Now().Before(deadline) {
						time.Sleep(20 * time.Millisecond)
					}
				}
				terminal.Stop(t)
			})
			waitForCondition(t, time.Minute, func() bool {
				if !terminal.Alive() {
					t.Fatalf("dashboard exited during startup: %v", terminal.Wait())
				}
				data, _ := os.ReadFile(instance.LogPath(root, id, "tui"))
				return strings.Contains(string(data), "event=terminal_initialized")
			})
			if scenario != "preexisting_detached" {
				firstDaemon, firstService := watchIdentity()
				if scenario == "adapter_replacement" {
					writeLocalProjectFile(t, root, actionInspectionProjectSource+"\n// revision B\n")
				} else {
					call("stop", "--all", "--json")
				}
				call("watch", "up", "--detach", "--json")
				expectedDaemon, expectedService = watchIdentity()
				if expectedDaemon == firstDaemon || expectedService.PID == firstService.PID {
					t.Fatalf("expected replacement of daemon %d and service %d, got %d and %d", firstDaemon, firstService.PID, expectedDaemon, expectedService.PID)
				}
			}
			owner, err := execution.ReadOwner(root)
			if err != nil || owner == nil || owner.PID != expectedDaemon {
				t.Fatalf("watch owner: %+v, %v", owner, err)
			}
			if err := terminal.WriteString("q"); err != nil {
				t.Fatal(err)
			}
			waitForCondition(t, 30*time.Second, func() bool { return !terminal.Alive() })
			if err := terminal.Wait(); err != nil {
				t.Fatalf("dashboard quit: %v", err)
			}
			if !instance.ProcessAlive(expectedDaemon) || !instance.ProcessAlive(expectedService.PID) {
				t.Fatalf("dashboard quit stopped another client's daemon %d or service %d", expectedDaemon, expectedService.PID)
			}
			// A live PID or retained status alone does not establish that the same
			// watcher still owns the lease and can service requests.
			after, service := watchIdentity()
			if after != expectedDaemon || service.PID != expectedService.PID || service.AttemptID != expectedService.AttemptID || service.RunID != expectedService.RunID {
				t.Fatalf("watch replaced during quit: daemon=%d service=%+v", after, service)
			}
			lease, err := execution.Acquire(root, execution.Owner{Kind: "dashboard-quit-test"})
			if lease != nil {
				_ = lease.Release()
			}
			var conflict *execution.ConflictError
			if !errors.As(err, &conflict) || conflict.RecoveryRequired || conflict.Owner == nil || conflict.Owner.Token != owner.Token {
				t.Fatalf("original watch lease was lost: %v", err)
			}
		})
	}
}
