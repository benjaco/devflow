package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/benjaco/devflow/internal/execution"
	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/instance"
)

func isolateDaemonState(t *testing.T) {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("HOME", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LOCALAPPDATA", cache)
}

func TestOwnedStopWire(t *testing.T) {
	isolateDaemonState(t)
	const matched = `{"action":"stop_owned","matchDaemon":"current"}`
	for _, tc := range []struct {
		name       string
		launchID   string
		request    string
		disconnect bool
		skipAck    bool
		wantError  bool
		wantStop   bool
	}{
		{name: "matched", launchID: "current", request: matched, wantStop: true},
		{name: "stale owner", launchID: "replacement", request: matched},
		{name: "stale owner without ACK", launchID: "replacement", request: matched, skipAck: true},
		{name: "empty owner", launchID: "current", request: `{"action":"stop_owned","matchDaemon":""}`, wantError: true},
		{name: "both IDs empty", request: `{"action":"stop_owned"}`, wantError: true},
		{name: "wildcard is not ownership", launchID: "current", request: `{"action":"stop_owned","matchDaemon":"*"}`},
		{name: "retired full stop", launchID: "current", request: `{"action":"stop","all":true}`, wantError: true},
		{name: "matched response write disconnect", launchID: "current", request: matched, disconnect: true, wantStop: true},
		{name: "matched without ACK", launchID: "current", request: matched, skipAck: true, wantStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, err := instance.Resolve(t.TempDir(), "owned-stop")
			if err != nil {
				t.Fatal(err)
			}
			nodes := map[string]api.NodeStatus{"service": {Name: "service", State: api.StatePending}}
			if err := instance.SaveStatus(inst.Worktree, inst.ID, "up", api.ModeWatch, nodes); err != nil {
				t.Fatal(err)
			}
			before, err := instance.LoadStatus(inst.Worktree, inst.ID)
			if err != nil {
				t.Fatal(err)
			}
			stopped := make(chan struct{})
			active := &activeRun{done: stopped, cancel: func() { close(stopped) }}
			s := &Server{
				worktree: inst.Worktree, instanceID: inst.ID, launchID: tc.launchID,
				active: active, shutdown: make(chan struct{}), logPath: filepath.Join(inst.Worktree, "daemon.log"),
			}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			server, client := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				s.handleConn(ctx, server)
			}()
			defer func() {
				client.Close()
				cancel()
				<-done
			}()
			// net.Pipe has no socket buffer. Write through the closing brace
			// only, and consume the server's whole response line before ACK.
			if _, err := io.WriteString(client, tc.request); err != nil {
				t.Fatal(err)
			}
			if tc.disconnect {
				// net.Pipe cannot complete a response write without a reader.
				client.Close()
			} else {
				line, err := bufio.NewReader(client).ReadBytes('\n')
				if err != nil {
					t.Fatal(err)
				}
				var reply frame
				if err := json.Unmarshal(line, &reply); err != nil {
					t.Fatal(err)
				}
				resp := reply.Response
				if reply.Type != "response" || reply.ID == "" || resp == nil || resp.ID != reply.ID {
					t.Fatalf("invalid response envelope: %+v", reply)
				}
				if resp.OK == tc.wantError || (resp.Error != nil) != tc.wantError || (resp.Stop != nil) != tc.wantStop {
					t.Fatalf("unexpected stop response: %+v", resp)
				}
				if tc.wantStop && (resp.Stop.InstanceID != inst.ID || !slices.Contains(resp.Stop.Stopped, "daemon")) {
					t.Fatalf("stop did not report the daemon: %+v", resp.Stop)
				}
				if !tc.skipAck {
					ack, err := json.Marshal(frame{Type: responseAckFrameType, ID: reply.ID})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := client.Write(ack); err != nil {
						t.Fatal(err)
					}
				}
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("stop handler did not finish")
			}
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}

			select {
			case <-s.shutdown:
				if !tc.wantStop {
					t.Error("unowned request shut down the daemon")
				}
			default:
				if tc.wantStop {
					t.Error("accepted stop left the daemon running")
				}
			}
			after, err := instance.LoadStatus(inst.Worktree, inst.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantStop {
				if s.active != nil || after.Nodes["service"].State != api.StateStopped {
					t.Error("accepted stop left the active run or the pending task behind")
				}
			} else if s.active != active || active.stopping || !reflect.DeepEqual(before, after) {
				t.Error("unowned request changed the active run or persisted status")
			}
		})
	}
}

func TestOwnedStopCannotRepeatCleanupOnRetiringListener(t *testing.T) {
	isolateDaemonState(t)
	inst, err := instance.Resolve(t.TempDir(), "retiring")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{worktree: inst.Worktree, instanceID: inst.ID, launchID: "original"}
	req := Request{Action: actionStopOwned, MatchDaemon: s.launchID}
	if resp := s.handleRequest(t.Context(), req); !resp.OK || !resp.shutdownAfterReply {
		t.Fatalf("owned stop did not commit: %+v", resp)
	}
	generation := s.generation
	if resp := s.handleRequest(t.Context(), req); !resp.OK || resp.Stop != nil || resp.shutdownAfterReply || s.generation != generation {
		t.Fatalf("second stop repeated cleanup: %+v", resp)
	}
}

func TestEnsureRejectsAnotherLaunch(t *testing.T) {
	isolateDaemonState(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	restore := SetStartDaemonFuncForTest(func(worktree, _, _, _ string) error {
		go func() { done <- Serve(ctx, Options{Worktree: worktree, LaunchID: "another-launch"}) }()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		return nil
	})
	defer restore()
	defer cancel()
	client, started, err := Ensure(ctx, t.TempDir(), "")
	if err == nil || started || client != nil {
		t.Fatalf("granted ownership of a different daemon: client=%v started=%t err=%v", client, started, err)
	}
}

func TestOwnedStopAgainstOlderDaemon(t *testing.T) {
	client, err := Dial(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client.ownedLaunchID = "original"
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: client.socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := client.StopOwned(ctx, "quit")
		result <- err
	}()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	// Older daemons decode the action and ignore unfamiliar fields. Adding
	// an ownership field to their existing stop action would still stop work.
	var oldRequest struct{ Action Action }
	if err := json.NewDecoder(conn).Decode(&oldRequest); err != nil {
		t.Fatal(err)
	}
	if oldRequest.Action == ActionStop {
		t.Fatal("older daemon would execute an unguarded stop")
	}
	rejected := errorResponse("quit", errors.New("unknown daemon action"))
	if err := json.NewEncoder(conn).Encode(frame{Type: responseFrameType, ID: "quit", Response: &rejected}); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil || ctx.Err() != nil {
		t.Fatalf("older daemon rejection: %v (context: %v)", err, ctx.Err())
	}
}

func TestOwnedStopCurrentOperator(t *testing.T) {
	isolateDaemonState(t)
	worktree := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	finished := make(chan struct{})
	launched := false
	restore := SetStartDaemonFuncForTest(func(worktree, _, _, launchID string) error {
		if launched {
			return errors.New("second client attempted to launch another daemon")
		}
		launched = true
		go func() {
			defer close(finished)
			if err := Serve(ctx, Options{Worktree: worktree, LaunchID: launchID}); err != nil {
				t.Errorf("serve: %v", err)
			}
		}()
		t.Cleanup(func() { cancel(); <-finished })
		return nil
	})
	defer restore()

	owner, started, err := Ensure(ctx, worktree, "")
	if err != nil || !started || !owner.OwnsDaemon() {
		t.Fatalf("starter did not acquire ownership: started=%v err=%v", started, err)
	}
	operator, started, err := Ensure(ctx, worktree, "")
	if err != nil || started || operator.OwnsDaemon() {
		t.Fatalf("expected a non-owning client: started=%v err=%v", started, err)
	}
	// A delayed starter must leave the published listener and its owner intact.
	competing, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if err := Serve(competing, Options{Worktree: worktree, LaunchID: "late"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("competing daemon startup: %v", err)
	}
	res, err := owner.Call(ctx, Request{Action: ActionPing})
	if err != nil || res.LaunchID != owner.ownedLaunchID {
		t.Fatalf("lost original daemon: %+v, %v", res, err)
	}
	// The ordinary operator sends stop --all through Client.Call, including its wire scope.
	resp, err := operator.Call(ctx, Request{Action: ActionStop, All: true})
	if err != nil || !resp.OK || resp.Stop == nil || !slices.Contains(resp.Stop.Stopped, "daemon") {
		t.Fatalf("operator stop failed: response=%+v err=%v", resp, err)
	}
	select {
	case <-finished:
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
	case <-ctx.Done():
		t.Fatal("daemon did not exit after operator stop")
	}
	if stopped, err := owner.StopOwned(ctx, "later-quit"); err != nil || stopped {
		t.Fatalf("quit after completed operator stop: stopped=%t err=%v", stopped, err)
	}
}

func TestOwnedStopMissingListenerWithRetainedState(t *testing.T) {
	isolateDaemonState(t)
	for _, remaining := range []string{"daemon", "service", "owner", "missing_instance"} {
		t.Run(remaining, func(t *testing.T) {
			client, err := Dial(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			client.ownedLaunchID = "original"
			if remaining != "missing_instance" {
				inst, err := instance.Resolve(client.worktree, "test")
				if err != nil {
					t.Fatal(err)
				}
				switch remaining {
				case "daemon":
					if err := instance.RecordDaemon(inst, os.Getpid(), ""); err != nil {
						t.Fatal(err)
					}
				case "service":
					inst.Processes["service"] = api.ProcessRef{PID: os.Getpid()}
					if err := instance.Save(inst); err != nil {
						t.Fatal(err)
					}
				case "owner":
					lease, err := execution.Acquire(client.worktree, execution.Owner{Kind: "daemon"})
					if err != nil {
						t.Fatal(err)
					}
					if err := lease.Abandon(); err != nil {
						t.Fatal(err)
					}
				}
			}
			if stopped, err := client.StopOwned(t.Context(), "quit"); stopped || !daemonListenerAbsent(err) {
				t.Fatalf("lost listener error with %s: stopped=%t err=%v", remaining, stopped, err)
			}
		})
	}
}
