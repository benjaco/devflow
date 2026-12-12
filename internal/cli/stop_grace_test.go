package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benjaco/devflow/internal/execution"
	"github.com/benjaco/devflow/internal/testutil"
	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/instance"
)

func TestStopWaitsForDefaultGraceEscalation(t *testing.T) {
	for _, via := range []string{"stop_all", "dashboard_quit"} {
		t.Run(via, func(t *testing.T) {
			isolateJSONContractState(t)
			worktree := t.TempDir()
			writeLocalProjectFile(t, worktree, stopGraceProject)
			id, root, err := instance.IDForWorktree(worktree)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stopJSONContractDaemon(t, root) })
			var terminal *testutil.Terminal
			if via == "dashboard_quit" {
				terminal = startDashboardTerminal(t, root, filepath.Join(t.TempDir(), "terminal.log"))
				waitForCondition(t, time.Minute, func() bool {
					data, _ := os.ReadFile(instance.LogPath(root, id, "tui"))
					return strings.Contains(string(data), "event=terminal_initialized")
				})
			} else if out, stderr, err := runJSONContractCommand(t, root, "watch", "up", "--detach", "--json"); err != nil {
				t.Fatalf("watch setup: %v\n%s\n%s", err, out, stderr)
			}
			out, stderr, err := runJSONContractCommand(t, root, "flush", "up", "--timeout", "30s", "--json")
			var flush api.FlushResult
			if err != nil || json.Unmarshal([]byte(out), &flush) != nil || !flush.Success || flush.Started || len(flush.Services) != 1 || !flush.Services[0].Ready || flush.Services[0].PID <= 0 {
				t.Fatalf("service setup: %v\n%s\n%s", err, out, stderr)
			}
			ref, err := instance.LoadDaemon(root, id)
			if err != nil || ref.PID <= 0 {
				t.Fatalf("daemon setup: %+v, %v", ref, err)
			}
			if terminal != nil {
				if err := terminal.WriteString("q"); err != nil {
					t.Fatal(err)
				}
				waitForCondition(t, 30*time.Second, func() bool { return !terminal.Alive() })
				if err := terminal.Wait(); err != nil {
					log, _ := os.ReadFile(instance.LogPath(root, id, "tui"))
					t.Fatalf("owned quit failed: %v\n%s", err, log)
				}
			} else {
				out, stderr, err := runJSONContractCommand(t, root, "stop", "--all", "--json")
				var result struct {
					Stopped   []string
					Lifecycle api.LifecycleResult
				}
				if err != nil || json.Unmarshal([]byte(out), &result) != nil || !result.Lifecycle.Success || !slices.Contains(result.Stopped, "slow") || !slices.Contains(result.Stopped, "daemon") {
					t.Fatalf("stop --all failed after readiness: %v\n%s\n%s", err, out, stderr)
				}
			}
			waitForCondition(t, 10*time.Second, func() bool {
				return !instance.ProcessAlive(ref.PID) && !instance.ProcessAlive(flush.Services[0].PID)
			})
			if _, err := os.Stat(filepath.Join(root, "grace-expired")); err != nil {
				t.Fatalf("service did not exhaust its graceful shutdown interval: %v", err)
			}
			if owner, err := execution.ReadOwner(root); err != nil || owner != nil {
				t.Fatalf("stop left execution ownership: %+v, %v", owner, err)
			}
			record, err := instance.LoadRun(root, id, flush.RunID)
			if err != nil || !record.State.Terminal() || len(record.Attempts) != 1 || !record.Attempts[0].LogsComplete || record.Attempts[0].State != api.StateStopped {
				t.Fatalf("incomplete watch after shutdown: %+v, %v", record, err)
			}
		})
	}
}

const stopGraceProject = `package main
import (
	"context"
	"os"
	"time"

	"github.com/benjaco/devflow/pkg/process"
	"github.com/benjaco/devflow/pkg/project"
)
func init() {
	if len(os.Args) == 2 && os.Args[1] == "--slow-child" {
		if err := os.WriteFile("ready", []byte("ready"), 0600); err != nil { panic(err) }
		time.Sleep(2*time.Minute)
		os.Exit(0)
	}
	project.Register(project.Define(func(_ context.Context, b *project.Builder) error {
		b.Name("stop-grace")
		b.DefaultTarget("up")
		service := b.Service("slow").Run(func(ctx context.Context, rt *project.Runtime) error {
			exe, err := os.Executable()
			if err != nil { return err }
			_, err = rt.StartServiceSpec(ctx, process.CommandSpec{
				Name: exe, Args: []string{"--slow-child"},
				GracefulStop: func(stop context.Context) error {
					// The protocol did not acknowledge. Only forced termination can stop the child.
					<-stop.Done()
					if err := os.WriteFile(rt.Abs("grace-expired"), nil, 0600); err != nil { return err }
					return stop.Err()
				},
			})
			return err
		}).ReadyFile("ready")
		b.Target("up", service)
		return nil
	}))
}
`
