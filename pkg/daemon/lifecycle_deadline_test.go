package daemon

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benjaco/devflow/internal/execution"
	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/instance"
	"github.com/benjaco/devflow/pkg/project"
)

func TestRestartReadinessRejectsRetiredRun(t *testing.T) {
	isolateDaemonState(t)
	inst, err := instance.Resolve(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	// The requested run published readiness, but lost ownership before the
	// restart caller observed it. The status file can outlive that engine.
	nodes := map[string]api.NodeStatus{
		"service": {Name: "service", RunID: "requested", State: api.StateRunning, Ready: true},
	}
	if err := instance.SaveStatus(inst.Worktree, inst.ID, "up", api.ModeWatch, nodes); err != nil {
		t.Fatal(err)
	}
	for _, active := range []*activeRun{nil, {runID: "replacement"}, {runID: "requested", stopping: true}} {
		s := Server{worktree: inst.Worktree, instanceID: inst.ID, active: active}
		node, err := s.waitForTaskTerminalReadiness(t.Context(), "requested", "service", time.Second)
		if err == nil || node.Ready {
			t.Fatalf("accepted obsolete readiness: active=%+v node=%+v err=%v", active, node, err)
		}
	}
}

func TestQueuedLifecycleDeadlinePreservesCurrentWatcher(t *testing.T) {
	for _, action := range []Action{ActionInvalidate, ActionRestart, ActionRetarget} {
		t.Run(string(action), func(t *testing.T) {
			s := runControlServer(t, "queued-lifecycle-deadline-"+string(action), func(context.Context, *project.Runtime) error { return nil })
			response := s.handleRequest(context.Background(), Request{Action: ActionWatch, Target: "check"})
			if !response.OK {
				t.Fatalf("start watcher: %+v", response)
			}
			if !waitForDaemonCondition(3*time.Second, func() bool {
				state, err := instance.LoadStatus(s.worktree, s.instanceID)
				return err == nil && state.Nodes["check"].State == api.StateDone
			}) {
				t.Fatal("watcher did not settle")
			}
			s.mu.Lock()
			before := s.active
			s.mu.Unlock()
			s.transitionMu.Lock()
			unlock := sync.OnceFunc(s.transitionMu.Unlock)
			defer unlock()
			finished := make(chan Response, 1)
			go func() {
				finished <- s.handleRequest(context.Background(), Request{Action: action, Task: "check", Target: "check", TimeoutMs: 50})
			}()
			select {
			case response = <-finished:
			case <-time.After(time.Second):
				t.Error("expired lifecycle request waited for mutation admission")
				unlock()
				select {
				case response = <-finished:
				case <-time.After(3 * time.Second):
					t.Fatal("expired lifecycle request did not finish")
				}
			}
			unlock()
			if response.OK || response.Error == nil || response.Error.Code != "deadline_exceeded" {
				t.Errorf("expired lifecycle response = %+v", response)
			}
			s.mu.Lock()
			after := s.active
			s.mu.Unlock()
			if before != after {
				t.Fatal("expired queued lifecycle request stopped the current watcher")
			}
			select {
			case <-before.done:
				t.Fatal("expired queued lifecycle request canceled the current watcher")
			default:
			}
		})
	}
}

// The controller checks Done first to queue a command and then to accept
// its reply. Pause either side of dispatch without relying on scheduling.
type taskStopWaitingContext struct {
	context.Context
	check   int32
	checks  atomic.Int32
	waiting chan struct{}
	resume  chan struct{}
}

func (c *taskStopWaitingContext) Done() <-chan struct{} {
	if c.checks.Add(1) == c.check {
		close(c.waiting)
		if c.resume != nil {
			<-c.resume
		}
	}
	return c.Context.Done()
}

func TestStopAllInterruptsTaskStopDuringWatchStartup(t *testing.T) {
	isolateDaemonState(t)
	root := t.TempDir()
	inst, err := instance.Resolve(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	handle := newDaemonLifecycleHandle()
	const name = "watch-stop-while-starting"
	project.Register(project.Define(func(_ context.Context, b *project.Builder) error {
		b.Name(name)
		service := b.Service("service").Run(func(_ context.Context, rt *project.Runtime) error {
			rt.RegisterServiceHandle(handle)
			return nil
		}).Ready(func(ctx context.Context, _ *project.Runtime) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}).ReadyTimeout(time.Minute)
		b.Target("up", service)
		return nil
	}))
	s := &Server{worktree: root, instanceID: inst.ID, projectName: name, subscribers: map[chan api.Event]bool{}}
	if _, err := s.startActive(t.Context(), name, "up", api.ModeWatch, 1); err != nil {
		t.Fatal(err)
	}
	defer s.stopActive(3 * time.Second)
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("initial watch did not start service")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	queued := &taskStopWaitingContext{Context: ctx, check: 1, waiting: make(chan struct{})}
	taskStop := make(chan Response, 1)
	go func() { taskStop <- s.handleRequest(queued, Request{Action: ActionStop, Task: "service"}) }()
	select {
	case <-queued.waiting:
	case response := <-taskStop:
		t.Fatalf("scoped stop returned before readiness: %+v", response)
	case <-time.After(3 * time.Second):
		t.Fatal("scoped stop never queued with controller")
	}
	fullStop := make(chan Response, 1)
	go func() {
		fullStop <- s.handleRequest(t.Context(), Request{Action: ActionStop, All: true, MatchDaemon: anyDaemon})
	}()
	var full Response
	select {
	case full = <-fullStop:
	case <-time.After(3 * time.Second):
		cancel()
		full = <-fullStop
		t.Error("stop --all blocked until the scoped stop was canceled")
	}
	partial := <-taskStop
	if partial.OK || !full.OK || full.Lifecycle == nil || !full.Lifecycle.Success || handle.Alive() {
		t.Fatalf("full stop failed to interrupt queued task stop: full=%+v partial=%+v alive=%t", full, partial, handle.Alive())
	}
	if owner, err := execution.ReadOwner(root); err != nil || owner != nil {
		t.Fatalf("lease remains: owner=%+v err=%v", owner, err)
	}
}

func TestScopedStopMustNotOverwriteNewerServiceGeneration(t *testing.T) {
	isolateDaemonState(t)
	p := &daemonLifecycleProject{name: "delayed-scoped-stop-reply", handles: map[string][]*daemonLifecycleHandle{}}
	project.Register(p)
	root := t.TempDir()
	inst, err := instance.Resolve(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{worktree: root, instanceID: inst.ID, projectName: p.name, subscribers: map[chan api.Event]bool{}}
	if _, err := s.startActive(t.Context(), p.name, "dev", api.ModeWatch, 2); err != nil {
		t.Fatal(err)
	}
	defer s.stopActive(3 * time.Second)
	if !waitForDaemonCondition(4*time.Second, func() bool { return len(p.snapshots("frontend")) == 1 }) {
		t.Fatal("service not started")
	}
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	ctx := &taskStopWaitingContext{Context: t.Context(), check: 2, waiting: make(chan struct{}), resume: make(chan struct{})}
	result := make(chan error, 1)
	go func() { _, err := s.stopWork(ctx, false, "frontend"); result <- err }()
	select {
	case <-ctx.waiting:
	case <-time.After(4 * time.Second):
		close(ctx.resume)
		t.Fatal("task stop not delivered")
	}
	// A previously admitted restart can reach the same controller after
	// the stop but before the daemon processes that stop's reply.
	next, err := active.controller.Restart(t.Context(), "frontend")
	close(ctx.resume)
	stopErr := <-result
	if err != nil || stopErr != nil || !next.Ready {
		t.Fatalf("restart=%+v err=%v stopErr=%v", next, err, stopErr)
	}
	state, err := instance.LoadStatus(root, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if node := state.Nodes["frontend"]; node.Generation != next.Current.Generation || node.State != api.StateRunning || !node.Ready {
		t.Fatalf("stale stop overwrote a ready replacement: %+v", node)
	}
}
