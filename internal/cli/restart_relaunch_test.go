package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/instance"
)

func TestRestartAfterFullStopWaitsForRelaunchedWatch(t *testing.T) {
	isolateJSONContractState(t)
	id, root, err := instance.IDForWorktree(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeLocalProjectFile(t, root, strings.Replace(actionInspectionProjectSource, ".RestartNever()", `.RestartNever().Ready(func(_ context.Context, rt *project.Runtime) error {
			_, err := os.Stat(rt.Abs("allow-ready"))
			return err
		})`, 1))
	marker := filepath.Join(root, "allow-ready")
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopJSONContractDaemon(t, root) })
	call := func(args ...string) {
		t.Helper()
		out, stderr, err := runJSONContractCommand(t, root, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s\n%s", args, err, out, stderr)
		}
	}
	stop := func(watch dashboardWatch) {
		t.Helper()
		call("stop", "--all", "--json")
		waitForCondition(t, 10*time.Second, func() bool {
			return !instance.ProcessAlive(watch.servicePID) && !instance.ProcessAlive(watch.daemonPID)
		})
	}
	restart := func() (api.LifecycleResult, error) {
		t.Helper()
		out, stderr, err := runJSONContractCommand(t, root, "restart", "harmless", "--json")
		var result api.LifecycleResult
		if decodeErr := json.Unmarshal([]byte(out), &result); decodeErr != nil {
			t.Fatalf("restart: %v, decode: %v\n%s\n%s", err, decodeErr, out, stderr)
		}
		return result, err
	}
	call("watch", "up", "--detach", "--json")
	first := flushDashboardWatch(t, root, id)
	stop(first)
	result, err := restart()
	next := flushDashboardWatch(t, root, id)
	if first.runID == next.runID || first.attemptID == next.attemptID || first.lease == next.lease {
		t.Fatalf("watch was not replaced: old=%+v new=%+v", first, next)
	}
	ready, loadErr := instance.LoadStatus(root, id)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	want := []string{"harmless"}
	expected := api.LifecycleProcessChange{
		Task: "harmless", PID: next.servicePID, Generation: ready.Nodes["harmless"].Generation, Ready: true,
	}
	if err != nil || !result.Success || result.Error != nil ||
		!slices.Equal(result.Restarted, want) || !slices.Equal(result.Affected, want) ||
		len(result.Stopped) != 0 || len(result.Processes) != 1 || result.Processes[0] != expected {
		t.Errorf("restart after stop returned %+v (%v), want a ready replacement %+v", result, err, expected)
	}

	stop(next)
	// Simulate an interrupted shutdown that retained a previous ready snapshot.
	// The next probe fails and must never report that prior PID as ready.
	if err := instance.SaveStatus(root, id, ready.Target, ready.Mode, ready.Nodes); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	failed, err := restart()
	waitForCondition(t, 10*time.Second, func() bool {
		status, err := instance.LoadStatus(root, id)
		if err != nil {
			return false
		}
		node := status.Nodes["harmless"]
		return node.RunID != next.runID && node.State == api.StateFailed && !node.Ready && node.PID == 0 && strings.Contains(node.LastError, "allow-ready")
	})
	if err == nil || failed.Success || failed.Error == nil ||
		len(failed.Restarted) != 0 || len(failed.Affected) != 0 || len(failed.Processes) != 0 {
		t.Fatalf("restart with failed readiness returned %+v (%v)", failed, err)
	}
}
