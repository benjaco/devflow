package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/benjaco/devflow/internal/execution"
	"github.com/benjaco/devflow/internal/lock"
	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/daemon"
	"github.com/benjaco/devflow/pkg/instance"
)

func TestInstanceIndexContention(t *testing.T) {
	for _, scenario := range []string{"registered_watch", "cancel_daemon", "cancel_ci"} {
		t.Run(scenario, func(t *testing.T) {
			isolateJSONContractState(t)
			id, root, err := instance.IDForWorktree(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stopJSONContractDaemon(t, root) })
			writeLocalProjectFile(t, root, actionInspectionProjectSource)
			// Compile before taking the lock. Only registration and cancellation
			// are under test, independent of toolchain startup.
			if out, stderr, err := runJSONContractCommand(t, root, "action", "list", "--json"); err != nil {
				t.Fatalf("bootstrap: %v\n%s\n%s", err, out, stderr)
			}
			args := []string{"run", "up", "--json"}
			switch scenario {
			case "registered_watch":
				if _, err := instance.Resolve(root, "fixture"); err != nil {
					t.Fatal(err)
				}
				args = []string{"watch", "up", "--detach", "--json"}
			case "cancel_ci":
				args = append(args, "--ci")
			}
			global, err := instance.GlobalStateRoot()
			if err != nil {
				t.Fatal(err)
			}
			index, err := lock.Acquire(filepath.Join(global, "instance-index.lock"))
			if err != nil {
				t.Fatal(err)
			}
			cmd := jsonContractCommand(t, t.Context(), root, args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			done := make(chan struct{})
			var runErr error
			go func() {
				defer close(done)
				runErr = cmd.Run()
			}()
			t.Cleanup(func() {
				_ = index.Release()
				<-done
			})
			// The first local instance save precedes index registration. This
			// barrier also proves that the run was admitted and owns the lease.
			var runID string
			waitForCondition(t, 30*time.Second, func() bool {
				runs, err := instance.ListRuns(root, id)
				if err != nil || len(runs) != 1 {
					return false
				}
				runID = runs[0].RunID
				_, err = instance.Load(root, id)
				owner, ownerErr := execution.ReadOwner(root)
				return err == nil && ownerErr == nil && owner != nil
			})
			if scenario != "registered_watch" {
				out, stderr, err := runJSONContractCommand(t, root, "runs", "cancel", runID, "--json")
				var ack struct{ Accepted bool }
				if err != nil || json.Unmarshal([]byte(out), &ack) != nil || !ack.Accepted {
					t.Fatalf("cancel: %v\n%s\n%s", err, out, stderr)
				}
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatalf("%s blocked behind an unrelated instance-index writer", scenario)
			}
			if scenario == "registered_watch" {
				var start daemon.StartResult
				if runErr != nil || json.Unmarshal(stdout.Bytes(), &start) != nil || !start.Accepted || start.RunID != runID {
					t.Fatalf("watch admission: %v\n%s\n%s", runErr, &stdout, &stderr)
				}
				if got := flushDashboardWatch(t, root, id); got.runID != runID {
					t.Fatalf("unexpected watch after registration: %+v", got)
				}
				return
			}
			var result struct{ Error *api.CommandError }
			if runErr == nil || json.Unmarshal(stdout.Bytes(), &result) != nil || result.Error == nil || result.Error.Code != "operation_cancelled" {
				t.Fatalf("canceled run: %v\n%s\n%s", runErr, &stdout, &stderr)
			}
			record, err := instance.LoadRun(root, id, runID)
			if err != nil || record.State != api.RunCanceled || len(record.Attempts) != 0 {
				t.Fatalf("expected canceled run before execution: %+v, %v", record, err)
			}
			if owner, err := execution.ReadOwner(root); err != nil || owner != nil {
				t.Fatalf("canceled registration retained execution ownership: %+v, %v", owner, err)
			}
		})
	}
}
