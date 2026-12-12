package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benjaco/devflow/internal/execution"
	"github.com/benjaco/devflow/pkg/instance"
)

func TestDashboardQuitAfterExternalStop(t *testing.T) {
	for _, owner := range []string{"owned", "attached"} {
		t.Run(owner, func(t *testing.T) {
			isolateJSONContractState(t)
			id, root, err := instance.IDForWorktree(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeLocalProjectFile(t, root, actionInspectionProjectSource)
			t.Cleanup(func() { stopJSONContractDaemon(t, root) })
			call := func(args ...string) {
				t.Helper()
				out, stderr, err := runJSONContractCommand(t, root, args...)
				if err != nil {
					t.Fatalf("%v: %v\n%s\n%s", args, err, out, stderr)
				}
			}
			if owner == "attached" {
				call("watch", "up", "--detach", "--json")
			}
			log := filepath.Join(t.TempDir(), "terminal.log")
			term := startDashboardTerminal(t, root, log, 0)
			waitForCondition(t, time.Minute, func() bool {
				if !term.Alive() {
					t.Fatalf("startup: %v", term.Wait())
				}
				data, _ := os.ReadFile(instance.LogPath(root, id, "tui"))
				return strings.Contains(string(data), "event=terminal_initialized")
			})
			before := flushDashboardWatch(t, root, id)
			call("stop", "--all", "--json")
			waitForCondition(t, 10*time.Second, func() bool {
				return !instance.ProcessAlive(before.daemonPID) && !instance.ProcessAlive(before.servicePID)
			})
			if err := term.WriteString("q"); err != nil {
				t.Fatal(err)
			}
			waitForCondition(t, 30*time.Second, func() bool { return !term.Alive() })
			out, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if err := term.Wait(); err != nil {
				t.Fatalf("dashboard quit after stop --all: %v\n%s", err, out[max(0, len(out)-512):])
			}
			if strings.Contains(string(out), "remains") {
				t.Fatalf("dashboard claimed a stopped service was still active: %s", out[max(0, len(out)-512):])
			}
			if ref, err := instance.LoadDaemon(root, id); err != nil || ref.PID != 0 {
				t.Fatalf("dashboard restarted a daemon during quit: %+v %v", ref, err)
			}
			if lease, err := execution.ReadOwner(root); err != nil || lease != nil {
				t.Fatalf("resurrected watch after full stop: %+v %v", lease, err)
			}
		})
	}
}
