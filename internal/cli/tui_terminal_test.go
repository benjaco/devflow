package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
