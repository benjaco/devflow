package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/instance"
)

func TestFlushUsesRunningServiceEnvironment(t *testing.T) {
	isolateJSONContractState(t)
	id, root, err := instance.IDForWorktree(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Make the default and per-attempt endpoints disagree in both directions.
	// Each probe consumes its environment value to expose accidental sharing.
	source := strings.Replace(actionInspectionProjectSource, ".RestartNever()", `.RestartNever().
		BeforeRun(func(_ context.Context, rt *project.Runtime) error {
			rt.Env["DEVFLOW_TEST_READY_FOR"] = rt.AttemptID
			return os.Mkdir(rt.Abs(".devflow/ready-"+rt.AttemptID), 0700)
		}).
		Ready(func(_ context.Context, rt *project.Runtime) error {
			endpoint := rt.Env["DEVFLOW_TEST_READY_FOR"]
			if endpoint == "" { endpoint = "default" }
			delete(rt.Env, "DEVFLOW_TEST_READY_FOR")
			_, err := os.Stat(rt.Abs(".devflow/ready-"+endpoint))
			return err
		})`, 1)
	writeLocalProjectFile(t, root, source)
	var daemonPID int
	t.Cleanup(func() {
		stopJSONContractDaemon(t, root)
		if daemonPID > 0 {
			waitForCondition(t, 10*time.Second, func() bool { return !instance.ProcessAlive(daemonPID) })
		}
	})
	call := func(args ...string) {
		t.Helper()
		if out, stderr, err := runJSONContractCommand(t, root, args...); err != nil {
			t.Fatalf("%q: %v\n%s\n%s", args, err, out, stderr)
		}
	}
	call("watch", "up", "--detach", "--json")
	waitForCondition(t, 30*time.Second, func() bool {
		state, err := instance.LoadStatus(root, id)
		return err == nil && state.Nodes["harmless"].Ready
	})
	first := flushDashboardWatch(t, root, id)
	daemonPID = first.daemonPID
	fallback := filepath.Join(root, ".devflow", "ready-default")
	if err := os.Mkdir(fallback, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, ".devflow", "ready-"+first.attemptID)); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := runJSONContractCommand(t, root, "flush", "up", "--timeout", "30s", "--json")
	var failed api.FlushResult
	if err == nil || json.Unmarshal([]byte(out), &failed) != nil || failed.Success || !failed.Synced || failed.Started ||
		failed.RunID != first.runID || len(failed.Services) != 1 || failed.Services[0].Ready || !failed.Services[0].Alive ||
		failed.Services[0].PID != first.servicePID || !strings.Contains(failed.Services[0].Error, "ready-"+first.attemptID) {
		t.Fatalf("flush did not identify this attempt's unhealthy endpoint: %v\n%s\n%s", err, out, stderr)
	}
	if err := os.Remove(fallback); err != nil {
		t.Fatal(err)
	}
	call("restart", "harmless", "--json")
	second := flushDashboardWatch(t, root, id)
	if first.attemptID == second.attemptID || first.runID != second.runID || first.lease != second.lease || first.daemonPID != second.daemonPID {
		t.Fatalf("expected a new service attempt within the same watch: before=%+v after=%+v", first, second)
	}
	inst, err := instance.Load(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := inst.Env["DEVFLOW_TEST_READY_FOR"]; ok {
		t.Fatal("attempt environment escaped into persisted instance")
	}
}
