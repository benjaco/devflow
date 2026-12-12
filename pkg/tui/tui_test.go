package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/benjaco/devflow/internal/execution"
	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/daemon"
	"github.com/benjaco/devflow/pkg/database"
	"github.com/benjaco/devflow/pkg/instance"
	"github.com/benjaco/devflow/pkg/project"
)

type observedSimulationScreen struct {
	tcell.SimulationScreen
	frames    chan struct{}
	finalized atomic.Bool
	width     int
	height    int
}

func newObservedSimulationScreen(width, height int) *observedSimulationScreen {
	screen := &observedSimulationScreen{
		SimulationScreen: tcell.NewSimulationScreen("UTF-8"),
		frames:           make(chan struct{}, 32),
		width:            width,
		height:           height,
	}
	return screen
}

func (s *observedSimulationScreen) Init() error {
	if err := s.SimulationScreen.Init(); err != nil {
		return err
	}
	s.SetSize(s.width, s.height)
	return nil
}

func (s *observedSimulationScreen) Show() {
	s.SimulationScreen.Show()
	select {
	case s.frames <- struct{}{}:
	default:
	}
}

func (s *observedSimulationScreen) Fini() {
	s.finalized.Store(true)
	s.SimulationScreen.Fini()
}

func (s *observedSimulationScreen) waitForFrame(t *testing.T) {
	t.Helper()
	select {
	case <-s.frames:
	case <-time.After(time.Second):
		t.Fatal("TUI did not render a frame before the bounded timeout")
	}
}

func (s *observedSimulationScreen) postKey(t *testing.T, key tcell.Key, r rune) {
	t.Helper()
	for len(s.frames) > 0 {
		<-s.frames
	}
	if err := s.PostEvent(tcell.NewEventKey(key, r, tcell.ModNone)); err != nil {
		t.Fatal(err)
	}
	s.waitForFrame(t)
}

func dashboardState[T any](t *testing.T, d *dashboard, read func() T) T {
	t.Helper()
	result := make(chan T, 1)
	d.app.QueueUpdate(func() { result <- read() })
	select {
	case value := <-result:
		return value
	case <-time.After(time.Second):
		t.Fatal("TUI event loop did not process the state read")
		var zero T
		return zero
	}
}

func prepareRunningDashboard(t *testing.T) *dashboard {
	t.Helper()
	d := newDashboard(t.TempDir(), "lock-faithful")
	d.currentNodes = []api.NodeStatus{
		{Name: "alpha", Kind: "once", State: api.StateDone},
		{Name: "beta", Kind: "service", State: api.StateRunning, Ready: true},
	}
	d.allNodes = append([]api.NodeStatus(nil), d.currentNodes...)
	d.selectedName = "alpha"
	d.header.SetText("instance=lock-faithful target=dev mode=watch")
	d.renderTasks(d.currentNodes)
	d.reconcileSelection()
	d.updateLogsFromSnapshot(snapshot{logTitle: "alpha task log", nodes: d.currentNodes, logLines: []string{"ready"}})
	return d
}

func TestApplicationRunDrawsHandlesInputAndExitsWithoutDeadlock(t *testing.T) {
	for _, dimensions := range []struct {
		width  int
		height int
	}{{120, 36}, {100, 30}, {100, 12}, {80, 24}} {
		t.Run(fmt.Sprintf("%dx%d", dimensions.width, dimensions.height), func(t *testing.T) {
			d := prepareRunningDashboard(t)
			screen := newObservedSimulationScreen(dimensions.width, dimensions.height)
			d.app.SetScreen(screen)
			done := make(chan error, 1)
			go func() { done <- runTUIApplication(d.app) }()

			screen.waitForFrame(t)
			if dimensions.width == 120 && dimensions.height == 36 {
				if pane := dashboardState(t, d, func() dashboardPane { return d.focusedPane }); pane != dashboardPaneLogs {
					t.Fatalf("initial focused pane = %v, want logs", pane)
				}
				if title := dashboardState(t, d, func() string { return d.logs.GetTitle() }); !strings.Contains(title, "[FOCUSED]") {
					t.Fatalf("initial log title does not show focus: %q", title)
				}
				screen.postKey(t, tcell.KeyTab, 0)
				if pane := dashboardState(t, d, func() dashboardPane { return d.focusedPane }); pane != dashboardPaneTasks {
					t.Fatalf("focused pane after Tab = %v, want tasks", pane)
				}
				if title := dashboardState(t, d, func() string { return d.tasks.GetTitle() }); !strings.Contains(title, "[FOCUSED]") {
					t.Fatalf("task title does not show focus after Tab: %q", title)
				}
				screen.postKey(t, tcell.KeyDown, 0)
				if selected := dashboardState(t, d, func() string { return d.selectedName }); selected != "beta" {
					t.Fatalf("selected task after Down = %q, want beta", selected)
				}
				screen.postKey(t, tcell.KeyRune, 'k')
				if selected := dashboardState(t, d, func() string { return d.selectedName }); selected != "alpha" {
					t.Fatalf("selected task after k = %q, want alpha", selected)
				}
				screen.postKey(t, tcell.KeyRune, 'j')
				screen.postKey(t, tcell.KeyUp, 0)
				screen.postKey(t, tcell.KeyTab, 0)
				if pane := dashboardState(t, d, func() dashboardPane { return d.focusedPane }); pane != dashboardPaneLogs {
					t.Fatalf("focused pane after second Tab = %v, want logs", pane)
				}

				screen.postKey(t, tcell.KeyRune, '?')
				if open := dashboardState(t, d, func() bool { return d.helpOpen }); !open {
					t.Fatal("contextual help did not open")
				}
				if text := simulationScreenText(screen, dimensions.width, dimensions.height); !strings.Contains(text, "Contextual Help") {
					t.Fatalf("contextual help state was not rendered:\n%s", text)
				}
				screen.postKey(t, tcell.KeyEsc, 0)
				d.app.QueueUpdateDraw(func() {
					d.openLifecyclePlan(api.LifecyclePlan{RequestedAction: "restart", SelectedTask: "beta"}, func() {})
				})
				screen.waitForFrame(t)
				if open := dashboardState(t, d, func() bool { return d.lifecycleOverlay != lifecycleOverlayNone }); !open {
					t.Fatal("lifecycle modal did not render")
				}
				if text := simulationScreenText(screen, dimensions.width, dimensions.height); !strings.Contains(text, "Action: restart") {
					t.Fatalf("lifecycle plan was not rendered:\n%s", text)
				}
				screen.postKey(t, tcell.KeyEsc, 0)
			}

			if err := screen.PostEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone)); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("Application.Run remained blocked after q")
			}
			if !screen.finalized.Load() {
				t.Fatal("simulation screen was not finalized after TUI exit")
			}
		})
	}
}

func TestApplicationLifecyclePreviewConsumesEscapeAndRestoresDashboard(t *testing.T) {
	for _, action := range []string{"rerun", "retarget"} {
		t.Run(action, func(t *testing.T) {
			d := prepareRunningDashboard(t)
			screen := newObservedSimulationScreen(100, 30)
			d.app.SetScreen(screen)
			t.Cleanup(d.app.Stop)
			done := make(chan error, 1)
			go func() { done <- runTUIApplication(d.app) }()

			screen.waitForFrame(t)
			d.app.QueueUpdateDraw(func() {
				d.currentNodes = make([]api.NodeStatus, 24)
				for index := range d.currentNodes {
					d.currentNodes[index] = api.NodeStatus{Name: fmt.Sprintf("task-%02d", index), Kind: "once", State: api.StateDone}
				}
				d.allNodes = append([]api.NodeStatus(nil), d.currentNodes...)
				d.renderTasks(d.currentNodes)
				d.selectedName = "task-14"
				d.tasks.Select(15, 0)
				d.tasks.SetOffset(9, 0)
				d.app.SetFocus(d.logs)
			})
			screen.waitForFrame(t)
			beforeViewport := dashboardState(t, d, func() int {
				row, _ := d.tasks.GetOffset()
				return row
			})
			d.app.QueueUpdateDraw(func() {
				d.openLifecyclePlan(api.LifecyclePlan{RequestedAction: action, SelectedTask: "task-14"}, func() {
					t.Error("canceled lifecycle preview executed its action")
				})
			})
			screen.waitForFrame(t)

			screen.postKey(t, tcell.KeyEsc, 0)
			select {
			case err := <-done:
				t.Fatalf("Escape exited the TUI instead of closing the %s preview: %v", action, err)
			default:
			}
			state := dashboardState(t, d, func() struct {
				modal       bool
				pane        dashboardPane
				selected    string
				viewportRow int
				status      string
			} {
				row, _ := d.tasks.GetOffset()
				return struct {
					modal       bool
					pane        dashboardPane
					selected    string
					viewportRow int
					status      string
				}{d.lifecycleOverlay != lifecycleOverlayNone, d.focusedPane, d.selectedName, row, d.statusMessage}
			})
			if beforeViewport == 0 {
				t.Fatal("test did not establish a scrolled task viewport")
			}
			if state.modal || state.pane != dashboardPaneLogs || state.selected != "task-14" || state.viewportRow != beforeViewport || !strings.Contains(state.status, "canceled") {
				t.Fatalf("dashboard state changed after cancel: %+v", state)
			}

			// The next dashboard event proves Escape was consumed and normal event
			// routing resumes instead of leaving a hidden modal or stopped app.
			screen.postKey(t, tcell.KeyTab, 0)
			screen.postKey(t, tcell.KeyDown, 0)
			if selected := dashboardState(t, d, func() string { return d.selectedName }); selected != "task-15" {
				t.Fatalf("dashboard navigation did not resume after cancel: selected=%q", selected)
			}

			if err := screen.PostEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone)); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("TUI did not exit after the subsequent dashboard q")
			}
		})
	}
}

func TestApplicationLifecyclePreviewEnterExecutesExactlyOnce(t *testing.T) {
	d := prepareRunningDashboard(t)
	screen := newObservedSimulationScreen(100, 30)
	d.app.SetScreen(screen)
	t.Cleanup(d.app.Stop)
	done := make(chan error, 1)
	go func() { done <- runTUIApplication(d.app) }()
	screen.waitForFrame(t)

	var executions atomic.Int32
	d.app.QueueUpdateDraw(func() {
		d.openLifecyclePlan(api.LifecyclePlan{RequestedAction: "rerun", SelectedTask: "alpha"}, func() {
			executions.Add(1)
		})
	})
	screen.waitForFrame(t)
	screen.postKey(t, tcell.KeyEnter, 0)
	if got := executions.Load(); got != 1 {
		t.Fatalf("lifecycle Enter executions = %d, want 1", got)
	}
	screen.postKey(t, tcell.KeyDown, 0)
	if got := executions.Load(); got != 1 {
		t.Fatalf("dashboard event repeated lifecycle execution: %d", got)
	}

	if err := screen.PostEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("TUI did not exit after q")
	}
}

func TestApplicationInvalidateRunsImmediatelyWithoutConfirmation(t *testing.T) {
	previousCall := callDaemonForTUI
	requests := make(chan daemon.Request, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseRequest := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int32
	callDaemonForTUI = func(_ context.Context, _ string, req daemon.Request, _ func(api.Event)) (daemon.Response, error) {
		calls.Add(1)
		requests <- req
		<-release
		return daemon.Response{OK: true}, nil
	}
	d := prepareRunningDashboard(t)
	screen := newObservedSimulationScreen(100, 30)
	d.app.SetScreen(screen)
	t.Cleanup(d.app.Stop)
	// Unblock the fake daemon before stopping the application if an assertion
	// fails while the request is in flight.
	t.Cleanup(func() {
		releaseRequest()
		callDaemonForTUI = previousCall
	})
	done := make(chan error, 1)
	go func() { done <- runTUIApplication(d.app) }()
	screen.waitForFrame(t)

	screen.postKey(t, tcell.KeyRune, 'r')
	var req daemon.Request
	select {
	case req = <-requests:
	case <-time.After(time.Second):
		t.Fatal("invalidate shortcut did not dispatch its daemon request")
	}
	if req.Action != daemon.ActionInvalidate || req.Task != "alpha" || req.Preview {
		t.Fatalf("unexpected invalidate request: %+v", req)
	}
	state := dashboardState(t, d, func() struct {
		overlay lifecycleOverlayKind
		busy    bool
		status  string
	} {
		return struct {
			overlay lifecycleOverlayKind
			busy    bool
			status  string
		}{d.lifecycleOverlay, d.busy, d.statusMessage}
	})
	if state.overlay != lifecycleOverlayNone || !state.busy || !strings.Contains(state.status, "rerun running") {
		t.Fatalf("invalidate did not start directly: %+v", state)
	}

	for len(screen.frames) > 0 {
		<-screen.frames
	}
	releaseRequest()
	screen.waitForFrame(t)
	state = dashboardState(t, d, func() struct {
		overlay lifecycleOverlayKind
		busy    bool
		status  string
	} {
		return struct {
			overlay lifecycleOverlayKind
			busy    bool
			status  string
		}{d.lifecycleOverlay, d.busy, d.statusMessage}
	})
	if state.overlay != lifecycleOverlayNone || state.busy || !strings.Contains(state.status, "rerun successful") {
		t.Fatalf("invalidate completion state is wrong: %+v", state)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("invalidate daemon calls = %d, want 1", got)
	}

	if err := screen.PostEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("TUI did not exit after q")
	}
}

func TestApplicationRunRestoresScreenAfterDrawPanic(t *testing.T) {
	d := prepareRunningDashboard(t)
	screen := newObservedSimulationScreen(80, 24)
	d.app.SetScreen(screen)
	originalBeforeDraw := d.app.GetBeforeDrawFunc()
	d.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		originalBeforeDraw(screen)
		panic("synthetic draw panic")
	})
	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_ = runTUIApplication(d.app)
	}()
	select {
	case recovered := <-panicked:
		if recovered != "synthetic draw panic" {
			t.Fatalf("recovered panic = %v", recovered)
		}
	case <-time.After(time.Second):
		t.Fatal("draw panic left Application.Run blocked")
	}
	if !screen.finalized.Load() {
		t.Fatal("screen was not finalized after draw panic")
	}
}

func TestApplicationExitDiagnosticsDistinguishKeysFromReturn(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  tcell.Key
		r    rune
	}{
		{"quit_binding", tcell.KeyRune, 'q'},
		{"decoded_ctrl_c", tcell.KeyCtrlC, 0},
		{"application_returned", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := prepareRunningDashboard(t)
			screen := newObservedSimulationScreen(80, 24)
			d.app.SetScreen(screen)
			diagnostics, err := startTUIDiagnostics(t.TempDir(), "exit")
			if err != nil {
				t.Fatal(err)
			}
			d.diagnostics = diagnostics
			closed := false
			defer func() {
				if !closed {
					diagnostics.close(diagnostics.recordedFailure())
				}
			}()
			done := make(chan error, 1)
			go func() { done <- runTUIApplicationWithDiagnostics(d.app, diagnostics) }()
			screen.waitForFrame(t)
			// Consumed help keys must not leave a false exit request behind.
			screen.postKey(t, tcell.KeyRune, '?')
			screen.postKey(t, tcell.KeyEsc, 0)
			screen.postKey(t, tcell.KeyEsc, 0) // Dashboard Escape is also consumed.
			if tc.name == "application_returned" {
				d.app.QueueUpdate(func() { d.app.Stop() })
			} else {
				d.app.QueueEvent(tcell.NewEventKey(tc.key, tc.r, tcell.ModNone))
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
				diagnostics.close(err)
				closed = true
			case <-time.After(3 * time.Second):
				d.app.Stop()
				t.Fatal("application did not exit")
			}
			data, err := os.ReadFile(diagnostics.path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "event=tui_stopped status=returned reason="+tc.name) {
				t.Fatalf("missing exit reason: %s", data)
			}
			wantRequests := 1
			if tc.name == "application_returned" {
				wantRequests = 0
			}
			if strings.Count(string(data), "event=tui_exit_requested") != wantRequests {
				t.Fatalf("incorrect exit requests: %s", data)
			}
			text := string(data)
			if strings.Count(text, "event=dashboard_escape_ignored") != 1 {
				t.Fatalf("dashboard Escape was not recorded as ignored: %s", text)
			}
			if strings.Count(text, "event=terminal_initialized") != 1 || !strings.Contains(text, "raw_input=unavailable") {
				t.Fatalf("missing stock terminal boundary: %s", text)
			}
			inputID := ""
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(line, "event=input_observed control=escape modifiers=0 modal=help") {
					_, inputID, _ = strings.Cut(line, " sequence=")
				}
			}
			if inputID == "" || !strings.Contains(text, "event=input_routed input="+inputID+" forwarded=false") {
				t.Fatalf("help Escape observation or routing missing: %s", text)
			}
			if !strings.Contains(text, "user_intent=unknown") || !strings.Contains(text, "input_origin=unknown") {
				t.Fatalf("decoded input was not distinguished from physical intent: %s", text)
			}
			returned := strings.Index(text, "event=application_loop_returned")
			if returned < 0 || returned > strings.Index(text, "event=tui_stopped") {
				t.Fatalf("loop return was not recorded before final cleanup: %s", text)
			}
		})
	}
}

func TestTUIInputDiagnosticsExcludePromptText(t *testing.T) {
	d := prepareRunningDashboard(t)
	diagnostics, err := startTUIDiagnostics(t.TempDir(), "input-privacy")
	if err != nil {
		t.Fatal(err)
	}
	defer diagnostics.close(nil)
	d.diagnostics = diagnostics
	d.activeInput = true
	for _, r := range "private-q-prompt-answer" {
		event := tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone)
		if d.captureKeys(event) != event {
			t.Fatalf("typing %q was not forwarded to the input", r)
		}
	}
	escape := tcell.NewEventKey(tcell.KeyEsc, 0, tcell.ModAlt)
	if d.captureKeys(escape) != escape {
		t.Fatal("input modal Escape was not forwarded to its existing handler")
	}
	data, err := os.ReadFile(diagnostics.path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "private") || strings.Contains(text, "prompt-answer") || strings.Contains(text, "quit_binding") || strings.Contains(text, "event=tui_exit_requested") {
		t.Fatalf("prompt content or a false exit was logged: %s", text)
	}
	if strings.Count(text, "event=input_observed") != 1 || !strings.Contains(text, "modal=input") || !strings.Contains(text, "forwarded=true") {
		t.Fatalf("input Escape routing was not observed: %s", text)
	}
}

func TestApplicationReportsReturnedTerminalError(t *testing.T) {
	d := prepareRunningDashboard(t)
	screen := newObservedSimulationScreen(80, 24)
	d.app.SetScreen(screen)
	diagnostics, err := startTUIDiagnostics(t.TempDir(), "terminal-error")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { diagnostics.close(diagnostics.recordedFailure()) }()
	d.diagnostics = diagnostics
	done := make(chan error, 1)
	go func() { done <- runTUIApplicationWithDiagnostics(d.app, diagnostics) }()
	screen.waitForFrame(t)
	want := tcell.NewEventError(errors.New("synthetic terminal failure"))
	d.app.QueueEvent(want)
	select {
	case err := <-done:
		if err != want {
			t.Fatalf("terminal error was replaced: got %v, want %v", err, want)
		}
		diagnostics.recordError(err)
	case <-time.After(3 * time.Second):
		d.app.Stop()
		t.Fatal("application did not return after terminal error")
	}
	data, err := os.ReadFile(diagnostics.path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "event=application_loop_returned terminal_error=true error=true error_type=*tcell.EventError") || strings.Contains(string(data), "event=tui_exit_requested") {
		t.Fatalf("terminal error was confused with an input exit: %s", data)
	}
}

func TestApplicationPanicReturnsDiagnosticAfterRestoringScreen(t *testing.T) {
	d := prepareRunningDashboard(t)
	screen := newObservedSimulationScreen(80, 24)
	d.app.SetScreen(screen)
	originalBeforeDraw := d.app.GetBeforeDrawFunc()
	d.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		originalBeforeDraw(screen)
		panic("synthetic diagnosed draw panic")
	})
	diagnostics, err := startTUIDiagnostics(t.TempDir(), "draw-panic")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { diagnostics.close(diagnostics.recordedFailure()) }()

	runErr := runTUIApplicationWithDiagnostics(d.app, diagnostics)
	if runErr == nil || !strings.Contains(runErr.Error(), diagnostics.path) {
		t.Fatalf("application run error = %v, want diagnostic path %q", runErr, diagnostics.path)
	}
	if !screen.finalized.Load() {
		t.Fatal("screen was not finalized after diagnosed draw panic")
	}
	data, err := os.ReadFile(diagnostics.path)
	if err != nil {
		t.Fatal(err)
	}
	if text := string(data); !strings.Contains(text, "event=tui_panic") || !strings.Contains(text, "synthetic diagnosed draw panic") {
		t.Fatalf("TUI diagnostic does not contain the draw panic:\n%s", text)
	}
}

func TestBackgroundPanicStopsApplicationAndWritesDiagnostic(t *testing.T) {
	d := prepareRunningDashboard(t)
	screen := newObservedSimulationScreen(80, 24)
	d.app.SetScreen(screen)
	diagnostics, err := startTUIDiagnostics(t.TempDir(), "background-panic")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { diagnostics.close(diagnostics.recordedFailure()) }()
	d.diagnostics = diagnostics

	done := make(chan error, 1)
	go func() { done <- runTUIApplication(d.app) }()
	screen.waitForFrame(t)
	d.startBackground(func() { panic("synthetic background TUI panic") })
	select {
	case runErr := <-done:
		if runErr != nil {
			t.Fatalf("application run error = %v", runErr)
		}
	case <-time.After(time.Second):
		t.Fatal("background panic did not stop the TUI")
	}
	if !screen.finalized.Load() {
		t.Fatal("screen was not finalized after background panic")
	}
	failure := diagnostics.recordedFailure()
	if failure == nil || !strings.Contains(failure.Error(), diagnostics.path) {
		t.Fatalf("recorded failure = %v, want diagnostic path %q", failure, diagnostics.path)
	}
	data, err := os.ReadFile(diagnostics.path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "event=tui_panic") || !strings.Contains(text, "synthetic background TUI panic") {
		t.Fatalf("TUI diagnostic does not contain the panic:\n%s", text)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(diagnostics.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("TUI diagnostic permissions = %03o, want 600", got)
		}
	}
}

func TestTUIDiagnosticsCaptureUnhandledDependencyPanic(t *testing.T) {
	const helperEnv = "DEVFLOW_TEST_TUI_UNHANDLED_PANIC_ROOT"
	if root := os.Getenv(helperEnv); root != "" {
		if _, err := startTUIDiagnostics(root, "unhandled-panic"); err != nil {
			panic(err)
		}
		go func() { panic("synthetic unhandled dependency panic") }()
		select {}
	}

	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestTUIDiagnosticsCaptureUnhandledDependencyPanic$")
	cmd.Env = append(os.Environ(), helperEnv+"="+root)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("crashing helper unexpectedly succeeded:\n%s", output)
	}
	path := instance.LogPath(root, "unhandled-panic", tuiDiagnosticTask)
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	text := string(data)
	if !strings.Contains(text, "panic: synthetic unhandled dependency panic") {
		t.Fatalf("fatal Go crash was not duplicated to the TUI diagnostic:\n%s\nhelper output:\n%s", text, output)
	}
}

func TestReadLastLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "task.log")
	content := strings.Join([]string{"one", "two", "three", "four"}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, err := readLastLines(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(lines, ","); got != "three,four" {
		t.Fatalf("unexpected tail lines: %s", got)
	}
}

func TestOrderNodesForTUIUsesStableGraphOrderAcrossStateChanges(t *testing.T) {
	const name = "tui-stable-order-project"
	p := testProject{
		name: name,
		tasks: []project.Task{
			{Name: "build", Kind: project.KindOnce},
			{Name: "backend", Kind: project.KindService, Deps: []string{"build"}},
			{Name: "frontend", Kind: project.KindService},
		},
		targets: []project.Target{{Name: "dev", RootTasks: []string{"backend", "frontend"}}},
	}
	project.Register(p)
	inst := &api.Instance{LastRun: api.RunConfig{Project: name, Target: "dev"}}
	nodes := []api.NodeStatus{
		{Name: "frontend", State: api.StateRunning},
		{Name: "backend", State: api.StatePending},
		{Name: "build", State: api.StateDone},
	}
	orderNodesForTUI(nodes, inst, "dev")
	first := []string{nodes[0].Name, nodes[1].Name, nodes[2].Name}
	for index := range nodes {
		nodes[index].State = []api.NodeState{api.StateFailed, api.StateRunning, api.StateCached}[index]
	}
	orderNodesForTUI(nodes, inst, "dev")
	second := []string{nodes[0].Name, nodes[1].Name, nodes[2].Name}
	if strings.Join(first, ",") != "build,backend,frontend" || strings.Join(second, ",") != strings.Join(first, ",") {
		t.Fatalf("state transition reordered task rows: before=%v after=%v", first, second)
	}
}

func TestRenderHeaderIncludesStateSummary(t *testing.T) {
	snap := snapshot{
		instance: &api.Instance{
			ID:       "abc123",
			Worktree: "/tmp/worktree",
			DB: api.DBInstance{
				Name:          "coach",
				Host:          "127.0.0.1",
				Port:          5433,
				ContainerName: "devflow-pg-abc123",
			},
		},
		state: &instance.State{
			Target:    "fullstack",
			Mode:      api.ModeDev,
			UpdatedAt: time.Now().UTC(),
		},
		nodes: []api.NodeStatus{
			{Name: "postgres", State: api.StateRunning},
			{Name: "backend_dev", State: api.StateRunning},
			{Name: "build", State: api.StateCached},
			{Name: "done", State: api.StateDone},
			{Name: "db_prepare", State: api.StateMigrationNeeded},
		},
		daemon: &api.DaemonStatus{PID: 55, Alive: true},
		urls:   map[string]string{"backend": "http://localhost:8080"},
	}
	lines := renderHeader(snap, false)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"instance",
		"abc123",
		"backend=http://localhost:8080",
		"RUN=2",
		"CACHE=1",
		"DONE=1",
		"MIGR=1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected header to contain %q, got:\n%s", want, joined)
		}
	}
}

func TestStateBadgeShowsMigrationNeeded(t *testing.T) {
	if got := stateBadge(api.StateMigrationNeeded); got != "MIGR" {
		t.Fatalf("expected migration-needed badge, got %q", got)
	}
}

func TestApplyEventsReportsMigrationNeededState(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.applyEvents([]api.Event{{
		Type:  api.EventTaskState,
		Task:  "db_prepare",
		State: api.StateMigrationNeeded,
		Error: "generate a migration first",
	}})
	if got := d.statusMessage; !strings.Contains(got, "needs a migration") || !strings.Contains(got, "db_prepare") {
		t.Fatalf("expected migration-needed status, got %q", got)
	}
}

func TestApplyEventsReportsFailedMigrationNeededMessage(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.applyEvents([]api.Event{{
		Type:  api.EventTaskState,
		Task:  "db_prepare",
		State: api.StateFailed,
		Error: "prisma schema changed without a new migration; generate one with GeneratePrismaMigration before preparing the database",
	}})
	if got := d.statusMessage; !strings.Contains(got, "needs a migration") || strings.Contains(got, "failed") {
		t.Fatalf("expected failed migration-needed message to be presented as migration-needed, got %q", got)
	}
}

func TestNormalizeTUIStatePromotesFailedMigrationNeededSnapshot(t *testing.T) {
	node := normalizeTUIState(api.NodeStatus{
		Name:      "db_prepare",
		State:     api.StateFailed,
		LastError: "prisma schema changed without a new migration; generate one with GeneratePrismaMigration before preparing the database",
	}, nil)
	if node.State != api.StateMigrationNeeded {
		t.Fatalf("expected stale failed migration snapshot to render as migration-needed, got %q", node.State)
	}
}

func TestNormalizeTUIStatePromotesFailedDBPrepareWhenPrismaNeedsMigration(t *testing.T) {
	node := normalizeTUIState(api.NodeStatus{
		Name:  "db_prepare",
		State: api.StateFailed,
	}, &database.PrismaDevelopmentStatus{NeedsNewMigration: true})
	if node.State != api.StateMigrationNeeded {
		t.Fatalf("expected failed db_prepare to render as migration-needed when Prisma panel detects drift, got %q", node.State)
	}
}

func TestRenderLogPanelIncludesSelection(t *testing.T) {
	snap := snapshot{
		nodes: []api.NodeStatus{
			{Name: "backend_dev", Kind: "service", State: api.StateRunning, PID: 12},
		},
		logTitle: "backend_dev log",
		logLines: []string{"line one", "line two"},
	}
	lines := renderLogPanel(snap, "backend_dev")
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"selected: backend_dev",
		"kind=service",
		"state=running",
		"line two",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected log panel to contain %q, got:\n%s", want, joined)
		}
	}
}

func TestTaskLogPresentationUsesRedStderrWithoutPrefixes(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.selectedName = "build"
	snap := snapshot{
		nodes: []api.NodeStatus{{Name: "build", State: api.StateFailed, FailureExcerpts: []api.FailureExcerpt{{
			Reason: "process-failure", StartLine: 1, EndLine: 1, Lines: []string{"E: excerpt diagnostic"},
		}}}},
		logTitle: "build log",
		logLines: []string{"normal output", "E:   [blue]error detail[-]", "", "normal again"},
	}
	d.updateLogsFromSnapshot(snap)
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(80, 20)
	d.logs.SetRect(0, 0, 80, 20)
	d.logs.Draw(screen)
	rendered := strings.Split(simulationScreenText(screen, 80, 20), "\n")
	for _, want := range []struct {
		text string
		red  bool
	}{
		{"normal output", false},
		{"  [blue]error detail[-]", true},
		{"normal again", false},
		{"excerpt diagnostic", true},
	} {
		found := false
		for y, row := range rendered {
			x := strings.Index(row, want.text)
			if x < 0 {
				continue
			}
			found = true
			if strings.Contains(row, "E: ") {
				t.Fatalf("stream prefix remains visible: %q", row)
			}
			// Columns before the content are Unicode borders, so count cells.
			x = len([]rune(row[:x]))
			for column := x; column < x+len(want.text); column++ {
				_, style, _ := screen.Get(column, y)
				foreground, _, _ := style.Decompose()
				if (foreground == tcell.ColorRed) != want.red {
					t.Fatalf("wrong stream color for %q at column %d: %v", want.text, column, foreground)
				}
			}
			if want.text == "normal again" && strings.Trim(rendered[y-1], " │║") != "" {
				t.Fatalf("blank output line disappeared: %q", rendered[y-1])
			}
			break
		}
		if !found {
			t.Fatalf("missing log text %q:\n%s", want.text, strings.Join(rendered, "\n"))
		}
	}
	if snap.logLines[1] != "E:   [blue]error detail[-]" || snap.nodes[0].FailureExcerpts[0].Lines[0] != "E: excerpt diagnostic" {
		t.Fatal("rendering changed retained evidence")
	}
}

func TestRenderDatabasePanelIncludesPrismaSnapshots(t *testing.T) {
	snap := snapshot{
		instance: &api.Instance{
			DB: api.DBInstance{
				Name:          "app_wt_abc",
				Host:          "127.0.0.1",
				Port:          55432,
				User:          "devflow",
				Password:      "secret",
				Image:         "postgres:16.14",
				ContainerName: "devflow-pg-abc",
				VolumeName:    "devflow-pgdata-abc",
				SnapshotRoot:  "/tmp/devflow/db-snapshots",
			},
		},
		logTitle: databasePanelTitle,
		prisma: []prismaSnapshotSummary{
			{
				Key:            "prisma_new",
				CreatedAt:      time.Date(2026, 5, 3, 10, 30, 0, 0, time.UTC),
				MigrationNames: []string{"001_init", "002_add_role"},
			},
		},
	}
	lines := renderLogPanel(snap, "")
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"managed postgres",
		"host=127.0.0.1",
		"port=55432",
		"flavor=postgres",
		"container=devflow-pg-abc",
		"prisma snapshots: 1 cached migration-prefix states",
		"latest=prisma_new migrations=2",
		"002_add_role",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected database panel to contain %q, got:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "secret") {
		t.Fatalf("database panel leaked DB password:\n%s", joined)
	}
}

func TestRenderDatabasePanelShowsArchitectureSelectedPostGISFlavor(t *testing.T) {
	snap := snapshot{
		instance: &api.Instance{DB: api.DBInstance{
			Name:            "geo_wt_abc",
			Host:            "127.0.0.1",
			Port:            55432,
			User:            "devflow",
			Flavor:          database.FlavorPostGIS,
			PostgresVersion: 18,
			ContainerName:   "devflow-pg-abc",
		}},
		logTitle: databasePanelTitle,
	}
	joined := strings.Join(renderLogPanel(snap, ""), "\n")
	if !strings.Contains(joined, "flavor=postgis postgres=18 image=auto") {
		t.Fatalf("expected architecture-selected PostGIS flavor in database panel, got:\n%s", joined)
	}
}

func TestRenderDatabasePanelFlagsPrismaMigrationDrift(t *testing.T) {
	snap := snapshot{
		instance: &api.Instance{
			DB: api.DBInstance{Name: "app_wt_abc", Host: "127.0.0.1", Port: 55432, SnapshotRoot: "/tmp/snapshots"},
		},
		logTitle: databasePanelTitle,
		prismaCfg: tuiPrismaConfig{
			PrismaConfig: project.PrismaConfig{SchemaPath: "prisma/schema.prisma", MigrationsDir: "prisma/migrations"},
			Source:       "adapter",
			Available:    true,
		},
		prismaDev: &database.PrismaDevelopmentStatus{
			NeedsNewMigration: true,
			Reason:            "schema_changed",
			Message:           "Prisma schema changed without a new migration",
		},
	}
	lines := renderLogPanel(snap, "")
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"migration folder/state: needs new migration",
		"reason=schema_changed",
		"press m to create a migration for the selected task (F4 also works)",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected database panel to contain %q, got:\n%s", want, joined)
		}
	}
}

func TestLoadPrismaSnapshotSummariesSortsAndSkipsNonPrismaSnapshots(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "generic_migration_snapshot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "generic_migration_snapshot", "migrations.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SavePrismaSnapshot(root, "prisma_old", &database.PrismaState{
		SchemaHash: "schema-old",
		Migrations: []database.PrismaMigration{
			{Name: "001_init", Hash: "a"},
		},
		FullHash: "old",
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	if _, err := database.SavePrismaSnapshot(root, "prisma_new", &database.PrismaState{
		SchemaHash: "schema-new",
		Migrations: []database.PrismaMigration{
			{Name: "001_init", Hash: "a"},
			{Name: "002_posts", Hash: "b"},
		},
		FullHash: "new",
	}); err != nil {
		t.Fatal(err)
	}

	items, err := loadPrismaSnapshotSummaries(root, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("expected only Prisma snapshots, got %+v", items)
	}
	if items[0].Key != "prisma_new" {
		t.Fatalf("expected newest Prisma snapshot first, got %+v", items)
	}
	if strings.Join(items[0].MigrationNames, ",") != "001_init,002_posts" {
		t.Fatalf("unexpected migration names: %+v", items[0].MigrationNames)
	}
}

func TestGenerateMigrationFromTUIRequestsActionAndStreamsRelaunchProgress(t *testing.T) {
	worktree := t.TempDir()
	var gotRoot string
	var gotReq daemon.Request
	previousCall := callDaemonForTUI
	callDaemonForTUI = func(ctx context.Context, root string, req daemon.Request, onEvent func(api.Event)) (daemon.Response, error) {
		_ = ctx
		gotRoot = root
		gotReq = req
		if onEvent != nil {
			onEvent(api.Event{Type: api.EventRunStarted, Target: "prisma_new_migration"})
			onEvent(api.Event{Type: api.EventTaskState, Task: "prisma_new_migration", State: api.StateRunning})
			onEvent(api.Event{Type: api.EventLogLine, Task: "prisma_new_migration", Stream: "stdout", Line: "created migration add-age"})
			onEvent(api.Event{Type: api.EventLogLine, Task: "daemon", Stream: "status", Line: "detached target up relaunched"})
			success := true
			onEvent(api.Event{Type: api.EventRunFinished, Target: "prisma_new_migration", Success: &success})
		}
		return daemon.Response{OK: true}, nil
	}
	t.Cleanup(func() { callDaemonForTUI = previousCall })

	var progress []string
	if err := generateMigrationFromTUI(worktree, "prisma.migration.create", "add-age", func(message string) {
		progress = append(progress, message)
	}); err != nil {
		t.Fatal(err)
	}
	if gotRoot != worktree {
		t.Fatalf("unexpected daemon root: got %q want %q", gotRoot, worktree)
	}
	if gotReq.Action != daemon.ActionRunAction || gotReq.ActionKind != database.ActionMigrationCreate || gotReq.ActionID != "prisma.migration.create" || !gotReq.StreamEvents || gotReq.Inputs["name"] != "add-age" {
		t.Fatalf("unexpected daemon request: %+v", gotReq)
	}
	for _, want := range []string{
		"connecting to daemon",
		"run started: prisma_new_migration",
		"prisma_new_migration: running",
		"prisma_new_migration stdout: created migration add-age",
		"detached target up relaunched",
		"run finished: prisma_new_migration",
	} {
		if !tuiProgressContains(progress, want) {
			t.Fatalf("expected progress to contain %q, got %+v", want, progress)
		}
	}
}

func TestResolveRelaunchProjectFallsBackToDetectedProject(t *testing.T) {
	worktree := t.TempDir()
	const marker = "detected.txt"
	if err := os.WriteFile(filepath.Join(worktree, marker), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	const name = "tui-relaunch-detected-project"
	project.Register(detectorTestProject{
		testProject: testProject{
			name: name,
			tasks: []project.Task{
				{Name: "build", Kind: project.KindOnce, Cache: true},
			},
			targets: []project.Target{
				{Name: "up", RootTasks: []string{"build"}},
			},
		},
		marker: marker,
	})

	inst := &api.Instance{}
	inst.LastRun.Project = "stale-project-name"

	gotName, gotProject, err := resolveRelaunchProject(worktree, inst)
	if err != nil {
		t.Fatal(err)
	}
	if gotName != name {
		t.Fatalf("unexpected project name: got %q want %q", gotName, name)
	}
	if gotProject.Name() != name {
		t.Fatalf("unexpected project: got %q want %q", gotProject.Name(), name)
	}
}

func TestRenderFooterIncludesRetargetKey(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.setStatus("[green]ready")
	text := d.footer.GetText(false)
	if !strings.Contains(text, "t retarget") {
		t.Fatalf("expected footer to advertise retarget key, got %q", text)
	}
	if !strings.Contains(text, "d db") {
		t.Fatalf("expected footer to advertise database panel key, got %q", text)
	}
	if !strings.Contains(text, "m migration") {
		t.Fatalf("expected footer to advertise migration key, got %q", text)
	}
	if !strings.Contains(text, "j/k/arrows move") {
		t.Fatalf("expected footer to advertise normal movement keys, got %q", text)
	}
}

func TestRenderFooterShowsPrismaMigrationProgressStatus(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.setStatus(`[yellow]running Prisma migration generation for "add-age"...`)
	text := d.footer.GetText(false)
	if !strings.Contains(text, "m migration") {
		t.Fatalf("expected footer to keep migration shortcut while showing progress, got %q", text)
	}
	if !strings.Contains(text, `running Prisma migration generation for "add-age"`) {
		t.Fatalf("expected footer to render Prisma migration progress, got %q", text)
	}
}

func TestFooterAndContextualHelpRespectModalAndInputSemantics(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.setStatus("[red]restart failed: broken pipe")
	footer := d.footer.GetText(false)
	if !strings.Contains(footer, "restart failed") || !strings.Contains(footer, "?") {
		t.Fatalf("action status/help was not permanently visible: %q", footer)
	}
	if got := d.handleKeys(tcell.NewEventKey(tcell.KeyRune, '?', tcell.ModNone)); got != nil || !d.helpOpen {
		t.Fatalf("? did not open contextual help: event=%v open=%v", got, d.helpOpen)
	}
	if got := d.handleKeys(tcell.NewEventKey(tcell.KeyEsc, 0, tcell.ModNone)); got != nil || d.helpOpen {
		t.Fatalf("Escape did not return from help: event=%v open=%v", got, d.helpOpen)
	}
	d.activeInput = true
	d.renderFooter()
	footer = d.footer.GetText(false)
	if strings.Contains(footer, "q quit") || !strings.Contains(footer, "Enter accept") || !strings.Contains(footer, "Escape cancel") {
		t.Fatalf("text-input footer advertised global shortcuts: %q", footer)
	}
}

func TestLifecyclePlanEscapeCancelsWithoutExecuting(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	executed := false
	d.openLifecyclePlan(api.LifecyclePlan{
		RequestedAction:    "rerun",
		SelectedTask:       "backend_debug",
		ProcessesToStop:    []string{"backend_debug"},
		TasksToInvalidate:  []string{},
		TasksToExecute:     []string{"backend_debug"},
		ServicesToPreserve: []string{"frontend"},
		ServicesToRestart:  []string{"backend_debug"},
	}, func() { executed = true })
	d.handleKeys(tcell.NewEventKey(tcell.KeyEsc, 0, tcell.ModNone))
	if executed || d.lifecycleOverlay != lifecycleOverlayNone || !strings.Contains(d.statusMessage, "canceled") {
		t.Fatalf("Escape changed execution state: executed=%v overlay=%v status=%q", executed, d.lifecycleOverlay, d.statusMessage)
	}
}

func TestApplicationRetargetChooserIsVerticalScrollableAndCancelable(t *testing.T) {
	d := prepareRunningDashboard(t)
	screen := newObservedSimulationScreen(80, 24)
	d.app.SetScreen(screen)
	t.Cleanup(d.app.Stop)
	done := make(chan error, 1)
	go func() { done <- runTUIApplication(d.app) }()
	screen.waitForFrame(t)

	targets := []string{
		"unit", "backend", "dev", "ci", "deploy", "docs", "e2e", "frontend", "lint", "migration",
		"production_readiness_with_a_complete_selected_name", "release", "smoke", "staticcheck", "test",
	}
	d.app.QueueUpdateDraw(func() {
		d.app.SetFocus(d.logs)
		d.openRetargetChooser("dev", targets)
	})
	screen.waitForFrame(t)

	state := dashboardState(t, d, func() struct {
		ordered     []string
		selected    string
		currentItem string
		detail      string
	} {
		index := d.retargetList.GetCurrentItem()
		currentIndex := slices.Index(d.retargetTargets, "dev")
		currentItem, _ := d.retargetList.GetItemText(currentIndex)
		return struct {
			ordered     []string
			selected    string
			currentItem string
			detail      string
		}{append([]string(nil), d.retargetTargets...), d.retargetTargets[index], currentItem, d.retargetDetail.GetText(false)}
	})
	wantOrder := append([]string(nil), targets...)
	sort.Strings(wantOrder)
	if !slices.Equal(state.ordered, wantOrder) {
		t.Fatalf("retarget ordering = %v, want %v", state.ordered, wantOrder)
	}
	if state.selected == "dev" || !strings.Contains(state.currentItem, "dev") || !strings.Contains(state.currentItem, "current") || !strings.Contains(state.detail, state.selected) {
		t.Fatalf("retarget initial/current state is unclear: selected=%q current=%q detail=%q", state.selected, state.currentItem, state.detail)
	}
	const longTarget = "production_readiness_with_a_complete_selected_name"
	d.app.QueueUpdateDraw(func() { d.retargetList.SetCurrentItem(slices.Index(wantOrder, longTarget)) })
	screen.waitForFrame(t)
	if detail := dashboardState(t, d, func() string { return d.retargetDetail.GetText(false) }); !strings.Contains(detail, longTarget) {
		t.Fatalf("selected long target was not retained in full: %q", detail)
	}
	if rendered := simulationScreenText(screen, 80, 24); !strings.Contains(rendered, longTarget) {
		t.Fatalf("selected long target was clipped from the rendered chooser:\n%s", rendered)
	}

	// Home plus actual Down/j/k events prove the list scroll path can reach
	// every stable entry without falling through to dashboard navigation.
	screen.postKey(t, tcell.KeyHome, 0)
	visited := map[string]bool{}
	for index := range wantOrder {
		selected := dashboardState(t, d, func() string {
			return d.retargetTargets[d.retargetList.GetCurrentItem()]
		})
		visited[selected] = true
		if index+1 < len(wantOrder) {
			screen.postKey(t, tcell.KeyDown, 0)
		}
	}
	if len(visited) != len(wantOrder) {
		t.Fatalf("reachable retarget choices = %d, want %d: %v", len(visited), len(wantOrder), visited)
	}
	screen.postKey(t, tcell.KeyRune, 'k')
	screen.postKey(t, tcell.KeyRune, 'j')
	selected := dashboardState(t, d, func() string {
		return d.retargetTargets[d.retargetList.GetCurrentItem()]
	})
	detail := dashboardState(t, d, func() string { return d.retargetDetail.GetText(false) })
	if !strings.Contains(detail, selected) {
		t.Fatalf("selected target is clipped from chooser detail: selected=%q detail=%q", selected, detail)
	}

	screen.postKey(t, tcell.KeyEsc, 0)
	select {
	case err := <-done:
		t.Fatalf("retarget Escape exited the TUI: %v", err)
	default:
	}
	if pane := dashboardState(t, d, func() dashboardPane { return d.focusedPane }); pane != dashboardPaneLogs {
		t.Fatalf("retarget cancel restored pane %v, want logs", pane)
	}
	screen.postKey(t, tcell.KeyTab, 0)
	screen.postKey(t, tcell.KeyDown, 0)
	if selected := dashboardState(t, d, func() string { return d.selectedName }); selected != "beta" {
		t.Fatalf("dashboard navigation did not resume after chooser cancel: %q", selected)
	}

	if err := screen.PostEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("TUI did not exit after q")
	}
}

func TestApplicationRetargetChooserEnterOpensImpactPreviewOnce(t *testing.T) {
	previousCall := callDaemonForTUI
	var previews atomic.Int32
	callDaemonForTUI = func(_ context.Context, _ string, req daemon.Request, _ func(api.Event)) (daemon.Response, error) {
		previews.Add(1)
		if req.Action != daemon.ActionRetarget || req.Target != "next" || !req.Preview {
			t.Errorf("unexpected retarget preview request: %+v", req)
		}
		return daemon.Response{OK: true, Lifecycle: &api.LifecycleResult{Plan: api.LifecyclePlan{
			RequestedAction:   "retarget",
			SelectedTarget:    "next",
			TasksToExecute:    []string{"backend"},
			ServicesToRestart: []string{"backend"},
		}}}, nil
	}
	t.Cleanup(func() { callDaemonForTUI = previousCall })

	d := prepareRunningDashboard(t)
	screen := newObservedSimulationScreen(100, 30)
	d.app.SetScreen(screen)
	t.Cleanup(d.app.Stop)
	done := make(chan error, 1)
	go func() { done <- runTUIApplication(d.app) }()
	screen.waitForFrame(t)
	d.app.QueueUpdateDraw(func() { d.openRetargetChooser("current", []string{"next", "current"}) })
	screen.waitForFrame(t)
	screen.postKey(t, tcell.KeyDown, 0)
	screen.postKey(t, tcell.KeyEnter, 0)

	deadline := time.Now().Add(time.Second)
	for {
		if dashboardState(t, d, func() lifecycleOverlayKind { return d.lifecycleOverlay }) == lifecycleOverlayPlan {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("retarget Enter did not open the lifecycle impact preview")
		}
		time.Sleep(time.Millisecond)
	}
	if got := previews.Load(); got != 1 {
		t.Fatalf("retarget preview requests = %d, want 1", got)
	}
	screen.postKey(t, tcell.KeyEsc, 0)
	select {
	case err := <-done:
		t.Fatalf("impact-preview Escape exited the TUI: %v", err)
	default:
	}

	if err := screen.PostEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("TUI did not exit after q")
	}
}

func TestLiveLogFollowingPauseResumeAndTaskSwitch(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.selectedName = "backend"
	backendPath := filepath.Join(t.TempDir(), "backend.log")
	snap := snapshot{
		logTitle: "backend task log",
		logPath:  backendPath,
		logLines: []string{"one", "two", "three"},
		nodes:    []api.NodeStatus{{Name: "backend", State: api.StateRunning}},
	}
	d.updateLogsFromSnapshot(snap)
	if !d.logFollowing || !strings.Contains(d.logs.GetTitle(), "FOLLOWING") {
		t.Fatalf("running log did not open in follow mode: %q", d.logs.GetTitle())
	}
	d.scrollLogs(-1)
	snap.logLines = append(snap.logLines, "four")
	d.updateLogsFromSnapshot(snap)
	if d.logFollowing || !strings.Contains(d.logs.GetTitle(), "PAUSED") {
		t.Fatalf("manual upward scroll did not pause following: %q", d.logs.GetTitle())
	}
	d.resumeLogFollowing()
	if !d.logFollowing || !strings.Contains(d.logs.GetTitle(), "FOLLOWING") {
		t.Fatalf("f/End resume did not restore following: %q", d.logs.GetTitle())
	}
	d.selectedName = "frontend"
	d.updateLogsFromSnapshot(snapshot{
		logTitle: "frontend task log",
		logPath:  filepath.Join(t.TempDir(), "frontend.log"),
		logLines: []string{"fresh"},
		nodes:    []api.NodeStatus{{Name: "frontend", State: api.StateRunning}},
	})
	if !d.logFollowing {
		t.Fatal("switching task logs did not reset to follow mode")
	}
}

type runningLogDashboardFixture struct {
	dashboard  *dashboard
	screen     *observedSimulationScreen
	done       <-chan error
	worktree   string
	instanceID string
	logPath    string
}

func startRunningLogDashboard(t *testing.T, totalLines int) runningLogDashboardFixture {
	t.Helper()
	worktree := t.TempDir()
	inst, err := instance.Resolve(worktree, "durable-log")
	if err != nil {
		t.Fatal(err)
	}
	logPath := instance.LogPath(worktree, inst.ID, "backend")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeNumberedLogRange(t, logPath, 1, totalLines, false)
	saveRunningLogNode(t, worktree, inst.ID, logPath)

	d := newDashboard(worktree, inst.ID)
	if err := d.refresh(); err != nil {
		t.Fatal(err)
	}
	screen := newObservedSimulationScreen(100, 30)
	d.app.SetScreen(screen)
	done := make(chan error, 1)
	go func() { done <- runTUIApplication(d.app) }()
	screen.waitForFrame(t)
	t.Cleanup(func() {
		d.app.Stop()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("running log TUI did not stop during cleanup")
		}
	})
	return runningLogDashboardFixture{
		dashboard:  d,
		screen:     screen,
		done:       done,
		worktree:   worktree,
		instanceID: inst.ID,
		logPath:    logPath,
	}
}

func writeNumberedLogRange(t *testing.T, path string, first, last int, appendFile bool) {
	t.Helper()
	flags := os.O_CREATE | os.O_WRONLY
	if appendFile {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for line := first; line <= last; line++ {
		if _, err := fmt.Fprintf(file, "logical line %03d\n", line); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func saveRunningLogNode(t *testing.T, worktree, instanceID, logPath string) {
	t.Helper()
	if err := instance.SaveStatus(worktree, instanceID, "dev", api.ModeWatch, map[string]api.NodeStatus{
		"backend": {Name: "backend", Kind: string(project.KindService), State: api.StateRunning, Ready: true, LogPath: logPath},
	}); err != nil {
		t.Fatal(err)
	}
}

func refreshRunningLogDashboard(t *testing.T, fixture runningLogDashboardFixture) {
	t.Helper()
	for len(fixture.screen.frames) > 0 {
		<-fixture.screen.frames
	}
	var refreshErr error
	fixture.dashboard.app.QueueUpdateDraw(func() { refreshErr = fixture.dashboard.refresh() })
	if refreshErr != nil {
		t.Fatal(refreshErr)
	}
	fixture.screen.waitForFrame(t)
}

func visibleLogicalTopLine(d *dashboard) int {
	row, _ := d.logs.GetScrollOffset()
	if d.lastSnapshot.logStartLine <= 0 || len(d.lastSnapshot.logLines) == 0 {
		return 0
	}
	contentRow := len(renderLogPanel(d.lastSnapshot, d.selectedName)) - len(d.lastSnapshot.logLines)
	offset := max(0, row-contentRow)
	offset = min(offset, len(d.lastSnapshot.logLines)-1)
	return d.lastSnapshot.logStartLine + offset
}

func assertPausedLogicalTop(t *testing.T, fixture runningLogDashboardFixture, want int) {
	t.Helper()
	state := dashboardState(t, fixture.dashboard, func() struct {
		following bool
		title     string
		top       int
	} {
		return struct {
			following bool
			title     string
			top       int
		}{fixture.dashboard.logFollowing, fixture.dashboard.logs.GetTitle(), visibleLogicalTopLine(fixture.dashboard)}
	})
	if state.following || !strings.Contains(state.title, "PAUSED") || state.top != want {
		t.Fatalf("paused log state changed: following=%v title=%q logicalTop=%d want=%d", state.following, state.title, state.top, want)
	}
	wantLine := fmt.Sprintf("logical line %03d", want)
	if rendered := simulationScreenText(fixture.screen, 100, 30); !strings.Contains(rendered, wantLine) {
		t.Fatalf("anchored logical line %q is not visible in the paused viewport:\n%s", wantLine, rendered)
	}
}

func assertFollowingAtTail(t *testing.T, fixture runningLogDashboardFixture, lastLine int) {
	t.Helper()
	state := dashboardState(t, fixture.dashboard, func() struct {
		following bool
		title     string
	} {
		return struct {
			following bool
			title     string
		}{fixture.dashboard.logFollowing, fixture.dashboard.logs.GetTitle()}
	})
	if !state.following || !strings.Contains(state.title, "FOLLOWING") {
		t.Fatalf("explicit resume did not enable following: following=%v title=%q", state.following, state.title)
	}
	want := fmt.Sprintf("logical line %03d", lastLine)
	if rendered := simulationScreenText(fixture.screen, 100, 30); !strings.Contains(rendered, want) {
		t.Fatalf("explicit resume did not move to tail %q:\n%s", want, rendered)
	}
}

func TestApplicationPausedLogStateSurvivesRefreshAndHistory(t *testing.T) {
	t.Run("background refresh", func(t *testing.T) {
		fixture := startRunningLogDashboard(t, 500)
		fixture.screen.postKey(t, tcell.KeyPgUp, 0)
		logicalTop := dashboardState(t, fixture.dashboard, func() int { return visibleLogicalTopLine(fixture.dashboard) })
		assertPausedLogicalTop(t, fixture, logicalTop)

		writeNumberedLogRange(t, fixture.logPath, 501, 510, true)
		refreshRunningLogDashboard(t, fixture)
		refreshRunningLogDashboard(t, fixture)
		assertPausedLogicalTop(t, fixture, logicalTop)

		// A daemon status write can temporarily omit the selected task's log
		// metadata while a generation is being replaced. It remains the same
		// logical source and must not discard either pause intent or its anchor.
		saveRunningLogNode(t, fixture.worktree, fixture.instanceID, "")
		refreshRunningLogDashboard(t, fixture)
		assertPausedLogicalTop(t, fixture, logicalTop)
		if err := instance.SaveStatus(fixture.worktree, fixture.instanceID, "dev", api.ModeWatch, map[string]api.NodeStatus{}); err != nil {
			t.Fatal(err)
		}
		refreshRunningLogDashboard(t, fixture)
		assertPausedLogicalTop(t, fixture, logicalTop)
		saveRunningLogNode(t, fixture.worktree, fixture.instanceID, fixture.logPath)
		refreshRunningLogDashboard(t, fixture)
		assertPausedLogicalTop(t, fixture, logicalTop)

		fixture.screen.postKey(t, tcell.KeyRune, 'f')
		assertFollowingAtTail(t, fixture, 510)
	})

	t.Run("older history", func(t *testing.T) {
		fixture := startRunningLogDashboard(t, 500)
		fixture.screen.postKey(t, tcell.KeyPgUp, 0)
		logicalTop := dashboardState(t, fixture.dashboard, func() int { return visibleLogicalTopLine(fixture.dashboard) })
		assertPausedLogicalTop(t, fixture, logicalTop)
		fixture.screen.postKey(t, tcell.KeyRune, 'o')
		state := dashboardState(t, fixture.dashboard, func() struct {
			start  int
			end    int
			status string
		} {
			return struct {
				start  int
				end    int
				status string
			}{fixture.dashboard.lastSnapshot.logStartLine, fixture.dashboard.lastSnapshot.logEndLine, fixture.dashboard.statusMessage}
		})
		if state.start != 101 || state.end != 500 || !strings.Contains(state.status, "loaded 200 older") {
			t.Fatalf("older history load state = %+v", state)
		}
		assertPausedLogicalTop(t, fixture, logicalTop)

		fixture.screen.postKey(t, tcell.KeyEnd, 0)
		assertFollowingAtTail(t, fixture, 500)
	})

	t.Run("no older history", func(t *testing.T) {
		fixture := startRunningLogDashboard(t, 100)
		fixture.screen.postKey(t, tcell.KeyPgUp, 0)
		logicalTop := dashboardState(t, fixture.dashboard, func() int { return visibleLogicalTopLine(fixture.dashboard) })
		rowBefore := dashboardState(t, fixture.dashboard, func() int {
			row, _ := fixture.dashboard.logs.GetScrollOffset()
			return row
		})
		fixture.screen.postKey(t, tcell.KeyRune, 'o')
		state := dashboardState(t, fixture.dashboard, func() struct {
			row    int
			status string
		} {
			row, _ := fixture.dashboard.logs.GetScrollOffset()
			return struct {
				row    int
				status string
			}{row, fixture.dashboard.statusMessage}
		})
		if state.row != rowBefore || !strings.Contains(state.status, "complete retained log") {
			t.Fatalf("no-history o was not a status-only no-op: before=%d after=%+v", rowBefore, state)
		}
		assertPausedLogicalTop(t, fixture, logicalTop)

		fixture.screen.postKey(t, tcell.KeyRune, 'G')
		assertFollowingAtTail(t, fixture, 100)
	})
}

func TestLoadOlderLogContentPreservesPausedLogicalPosition(t *testing.T) {
	worktree := t.TempDir()
	inst, err := instance.Resolve(worktree, "older-log")
	if err != nil {
		t.Fatal(err)
	}
	logPath := instance.LogPath(worktree, inst.ID, "backend")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	var content strings.Builder
	for line := 1; line <= 500; line++ {
		_, _ = fmt.Fprintf(&content, "logical line %03d\n", line)
	}
	if err := os.WriteFile(logPath, []byte(content.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := instance.SaveStatus(worktree, inst.ID, "dev", api.ModeWatch, map[string]api.NodeStatus{
		"backend": {Name: "backend", Kind: string(project.KindService), State: api.StateRunning, LogPath: logPath},
	}); err != nil {
		t.Fatal(err)
	}

	d := newDashboard(worktree, inst.ID)
	d.selectedName = "backend"
	d.updateLogs()
	if d.lastSnapshot.logStartLine != 301 || d.lastSnapshot.logEndLine != 500 || !d.lastSnapshot.logTruncated {
		t.Fatalf("unexpected initial retained range: %d-%d truncated=%v", d.lastSnapshot.logStartLine, d.lastSnapshot.logEndLine, d.lastSnapshot.logTruncated)
	}
	d.setLogFollowing(false)
	d.logs.ScrollTo(25, 0)
	d.rememberLogScroll(d.renderedLogSource, 25, 0)
	anchorBefore := d.logSourceState(d.renderedLogSource).absoluteTopLine
	d.loadOlderLogContent()

	row, col := d.desiredLogScroll(d.renderedLogSource)
	state := d.logSourceState(d.renderedLogSource)
	if d.logFollowing || row != 225 || col != 0 || state.absoluteTopLine != anchorBefore {
		t.Fatalf("older history changed paused logical position: following=%v row=%d col=%d anchor=%d want=%d", d.logFollowing, row, col, state.absoluteTopLine, anchorBefore)
	}
	if d.lastSnapshot.logStartLine != 101 || d.lastSnapshot.logEndLine != 500 {
		t.Fatalf("unexpected expanded retained range: %d-%d", d.lastSnapshot.logStartLine, d.lastSnapshot.logEndLine)
	}

	// Appending live output while paused must leave the same logical content
	// under the viewport rather than snapping back to the tail.
	file, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("logical line 501\n"); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	d.updateLogs()
	row, col = d.desiredLogScroll(d.renderedLogSource)
	state = d.logSourceState(d.renderedLogSource)
	if d.logFollowing || row != 224 || col != 0 || state.absoluteTopLine != anchorBefore {
		t.Fatalf("background refresh changed paused viewport: following=%v row=%d col=%d anchor=%d want=%d", d.logFollowing, row, col, state.absoluteTopLine, anchorBefore)
	}
}

func TestLoadOlderLogContentWithoutHistoryPreservesFollowPreference(t *testing.T) {
	d := newDashboard(t.TempDir(), "complete-log")
	d.selectedName = "backend"
	d.updateLogsFromSnapshot(snapshot{
		logTitle:     "backend log",
		logPath:      filepath.Join(t.TempDir(), "backend.log"),
		logLines:     []string{"one", "two", "three"},
		logStartLine: 1,
		logEndLine:   3,
		nodes:        []api.NodeStatus{{Name: "backend", State: api.StateRunning}},
	})
	d.setLogFollowing(false)
	d.logs.ScrollTo(1, 0)
	d.rememberLogScroll(d.renderedLogSource, 1, 0)
	d.loadOlderLogContent()
	row, col := d.desiredLogScroll(d.renderedLogSource)
	if d.logFollowing || row != 1 || col != 0 || d.logLineLimit != 200 {
		t.Fatalf("no-history load changed paused state: following=%v row=%d col=%d limit=%d", d.logFollowing, row, col, d.logLineLimit)
	}
}

func TestExplicitLogFollowKeysResumeAtTail(t *testing.T) {
	for name, event := range map[string]*tcell.EventKey{
		"f":   tcell.NewEventKey(tcell.KeyRune, 'f', tcell.ModNone),
		"End": tcell.NewEventKey(tcell.KeyEnd, 0, tcell.ModNone),
		"G":   tcell.NewEventKey(tcell.KeyRune, 'G', tcell.ModNone),
	} {
		t.Run(name, func(t *testing.T) {
			d := newDashboard(t.TempDir(), "follow-key")
			d.selectedName = "backend"
			d.updateLogsFromSnapshot(snapshot{
				logTitle: "backend log",
				logPath:  filepath.Join(t.TempDir(), "backend.log"),
				logLines: []string{"one", "two", "three"},
				nodes:    []api.NodeStatus{{Name: "backend", State: api.StateRunning}},
			})
			d.focusedPane = dashboardPaneLogs
			d.setLogFollowing(false)
			d.logs.ScrollToBeginning()
			d.rememberLogScroll(d.renderedLogSource, 0, 0)
			if got := d.handleKeys(event); got != nil {
				t.Fatalf("follow key was not consumed: %#v", got)
			}
			if !d.logFollowing || !strings.Contains(d.logs.GetTitle(), "FOLLOWING") {
				t.Fatalf("%s did not resume live following: following=%v title=%q", name, d.logFollowing, d.logs.GetTitle())
			}
		})
	}
}

func TestReadLastLinesIsBoundedAndReportsRetainedRange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.log")
	var content strings.Builder
	for i := 1; i <= 300; i++ {
		_, _ = fmt.Fprintf(&content, "line %03d\n", i)
	}
	content.WriteString(strings.Repeat("x", 128*1024))
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := readLastLinesInfo(path, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.lines) != 200 || info.startLine != 102 || info.endLine != 301 || !info.truncated {
		t.Fatalf("unexpected bounded tail metadata: %+v", info)
	}
	if last := info.lines[len(info.lines)-1]; len(last) > 17*1024 || !strings.Contains(last, "line truncated") {
		t.Fatalf("oversized line was not safely truncated: bytes=%d tail=%q", len(last), last[max(0, len(last)-32):])
	}
}

func TestLifecycleBadgesAreDistinctWithoutColor(t *testing.T) {
	states := []api.NodeState{
		api.StatePending, api.StateStarting, api.StateRunning, api.StateReady,
		api.StateRestarting, api.StateCached, api.StateDone, api.StateFailed,
		api.StateCanceled, api.StateBlocked, api.StateStopped, api.StateDegraded,
		api.StateDirty,
	}
	seen := map[string]api.NodeState{}
	for _, state := range states {
		badge := stateBadge(state)
		if prior, exists := seen[badge]; exists {
			t.Fatalf("states %q and %q share monochrome badge %q", prior, state, badge)
		}
		seen[badge] = state
	}
	if reason := nodeStateReason(api.NodeStatus{State: api.StateBlocked, LastError: "waiting for database"}); !strings.Contains(reason, "database") {
		t.Fatalf("blocking reason was hidden: %q", reason)
	}
}

func TestResponsiveDashboardLayouts(t *testing.T) {
	cases := []struct {
		width      int
		height     int
		want       []string
		sideBySide bool
	}{
		{60, 24, []string{"? help", "backend_debug"}, false},
		{80, 24, []string{"backend_debug", "restart failed"}, false},
		{100, 12, []string{"backend_debug", "RUN"}, false},
		{100, 30, []string{"backend_debug", "task log"}, false},
		{119, 40, []string{"backend_debug", "task log", "restart failed"}, false},
		{120, 40, []string{"backend_debug", "task log", "restart failed"}, true},
		{180, 50, []string{"backend_debug", "task log", "restart failed"}, true},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%dx%d", tc.width, tc.height), func(t *testing.T) {
			d := newDashboard(t.TempDir(), "abc123")
			d.currentNodes = []api.NodeStatus{{Name: "backend_debug", Kind: "debug_service", State: api.StateRunning}}
			d.selectedName = "backend_debug"
			d.header.SetText("instance=abc123 target=dev mode=watch\nworktree=/tmp/example\ndb=running\nurls=backend\nstates=RUN=1")
			d.renderTasks(d.currentNodes)
			d.updateLogsFromSnapshot(snapshot{
				logTitle: "backend_debug task log",
				logLines: []string{"service output"},
				nodes:    d.currentNodes,
			})
			d.setStatus("[red]restart failed: broken pipe")
			d.applyResponsiveLayout(tc.width, tc.height)
			screen := tcell.NewSimulationScreen("UTF-8")
			if err := screen.Init(); err != nil {
				t.Fatal(err)
			}
			defer screen.Fini()
			screen.SetSize(tc.width, tc.height)
			d.pages.SetRect(0, 0, tc.width, tc.height)
			d.pages.Draw(screen)
			taskX, taskY, _, _ := d.tasks.GetRect()
			logX, logY, _, _ := d.logs.GetRect()
			if tc.sideBySide {
				if taskX >= logX || taskY != logY {
					t.Fatalf("wide workspace is not split left/right: tasks=(%d,%d) logs=(%d,%d)", taskX, taskY, logX, logY)
				}
			} else if tc.height >= 16 && (taskX != logX || taskY >= logY) {
				t.Fatalf("compact workspace is not stacked: tasks=(%d,%d) logs=(%d,%d)", taskX, taskY, logX, logY)
			}
			text := simulationScreenText(screen, tc.width, tc.height)
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("layout missing %q:\n%s", want, text)
				}
			}
		})
	}
}

func simulationScreenText(screen tcell.Screen, width, height int) string {
	var text strings.Builder
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			cell, _, _ := screen.Get(x, y)
			if cell == "" {
				cell = " "
			}
			text.WriteString(cell)
		}
		text.WriteByte('\n')
	}
	return text.String()
}

func TestDetachedQuitMessageIncludesInspectAndStopCommands(t *testing.T) {
	worktree := t.TempDir()
	inst, err := instance.Resolve(worktree, "test")
	if err != nil {
		t.Fatal(err)
	}
	inst.LastRun = api.RunConfig{Target: "dev", Detached: true, Mode: api.ModeWatch}
	if err := instance.Save(inst); err != nil {
		t.Fatal(err)
	}
	if err := instance.RecordDaemon(inst, os.Getpid(), ""); err != nil {
		t.Fatal(err)
	}
	lease, err := execution.Acquire(worktree, execution.Owner{Kind: "daemon", Target: "dev", Mode: string(api.ModeWatch)})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	var output bytes.Buffer
	writeDetachedQuitMessage(&output, worktree, inst.ID)
	message := output.String()
	for _, want := range []string{"remains active", "devflow status", "devflow stop", inst.ID, "dev"} {
		if !strings.Contains(message, want) {
			t.Fatalf("quit message missing %q: %q", want, message)
		}
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	writeDetachedQuitMessage(&output, worktree, inst.ID)
	if output.Len() != 0 {
		t.Fatalf("idle daemon was described as a live detached run: %q", output.String())
	}
}

func TestUpdateLogsKeepsPreviousLinesDuringTransientEmptyRead(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	logPath := filepath.Join(t.TempDir(), "task.log")
	d.updateLogsFromSnapshot(snapshot{
		logTitle: "task log",
		logPath:  logPath,
		logLines: []string{"first line"},
		nodes:    []api.NodeStatus{{Name: "task", State: api.StateRunning}},
	})
	d.updateLogsFromSnapshot(snapshot{
		logTitle: "task log",
		logPath:  logPath,
		nodes:    []api.NodeStatus{{Name: "task", State: api.StateRunning}},
	})
	text := d.logs.GetText(false)
	if !strings.Contains(text, "first line") {
		t.Fatalf("expected previous log content to remain visible, got %q", text)
	}
}

func TestUpdateLogsPreservesScrollForSameLogReload(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	logPath := filepath.Join(t.TempDir(), "task.log")
	lines := make([]string, 40)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d", i)
	}
	d.selectedName = "task"
	d.updateLogsFromSnapshot(snapshot{
		logTitle: "task log",
		logPath:  logPath,
		logLines: lines,
		nodes:    []api.NodeStatus{{Name: "task", State: api.StateRunning}},
	})
	d.scrollLogs(12)
	before := d.logSourceState(d.renderedLogSource)

	lines = append(lines, "new line")
	d.updateLogsFromSnapshot(snapshot{
		logTitle: "task log",
		logPath:  logPath,
		logLines: lines,
		nodes:    []api.NodeStatus{{Name: "task", State: api.StateRunning}},
	})

	after := d.logSourceState(d.renderedLogSource)
	if after.viewportRow != before.viewportRow || after.viewportColumn != before.viewportColumn || after.following {
		t.Fatalf("expected desired paused viewport to survive same-log reload: before=%+v after=%+v", before, after)
	}
}

func TestUpdateLogsRestoresDesiredScrollAfterTemporaryShortReload(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	logPath := filepath.Join(t.TempDir(), "task.log")
	lines := make([]string, 40)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d", i)
	}
	d.selectedName = "task"
	snap := snapshot{
		logTitle: "task log",
		logPath:  logPath,
		logLines: lines,
		nodes:    []api.NodeStatus{{Name: "task", State: api.StateRunning}},
	}
	d.updateLogsFromSnapshot(snap)
	d.scrollLogs(12)
	desired := d.logSourceState(d.renderedLogSource)

	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	d.logs.SetRect(0, 0, 80, 8)

	snap.logLines = []string{"restarting"}
	d.updateLogsFromSnapshot(snap)
	d.logs.Draw(screen)
	if row, _ := d.logs.GetScrollOffset(); row != 0 {
		t.Fatalf("expected tview to clamp the visible short-log offset, got row %d", row)
	}

	snap.logLines = lines
	d.updateLogsFromSnapshot(snap)
	restored := d.logSourceState(d.renderedLogSource)
	if restored.viewportRow != desired.viewportRow || restored.viewportColumn != desired.viewportColumn || restored.following {
		t.Fatalf("expected desired paused viewport to survive temporary short log: desired=%+v restored=%+v", desired, restored)
	}
}

func TestLogMouseCaptureForwardsNativeScrollAndRecordsDesiredOffset(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	logPath := filepath.Join(t.TempDir(), "task.log")
	d.selectedName = "task"
	d.updateLogsFromSnapshot(snapshot{
		logTitle: "task log",
		logPath:  logPath,
		logLines: []string{"first", "second"},
		nodes:    []api.NodeStatus{{Name: "task", State: api.StateRunning}},
	})

	capture := d.logs.GetMouseCapture()
	if capture == nil {
		t.Fatal("expected log mouse capture to be installed")
	}
	action, event := capture(tview.MouseScrollDown, tcell.NewEventMouse(0, 0, tcell.WheelDown, 0))
	if action != tview.MouseScrollDown || event == nil {
		t.Fatalf("expected native scroll event to be forwarded, got action=%v event=%v", action, event)
	}
	if d.logFollowing {
		t.Fatal("mouse scrolling did not persist paused follow intent")
	}
}

func TestUpdateLogsResetsScrollWhenLogChanges(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	firstLog := filepath.Join(t.TempDir(), "first.log")
	secondLog := filepath.Join(t.TempDir(), "second.log")
	d.selectedName = "first"
	d.updateLogsFromSnapshot(snapshot{
		logTitle: "first log",
		logPath:  firstLog,
		logLines: []string{"first"},
		nodes:    []api.NodeStatus{{Name: "first", State: api.StateRunning}},
	})
	d.logs.ScrollTo(9, 0)

	d.selectedName = "second"
	d.updateLogsFromSnapshot(snapshot{
		logTitle: "second log",
		logPath:  secondLog,
		logLines: []string{"second"},
		nodes:    []api.NodeStatus{{Name: "second", State: api.StateRunning}},
	})
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	d.logs.SetRect(0, 0, 80, 8)
	d.logs.Draw(screen)

	row, _ := d.logs.GetScrollOffset()
	if !d.logFollowing || d.renderedLogSource.task != "second" || row != 0 {
		t.Fatalf("expected new source to initialize at its tail: following=%v source=%+v row=%d", d.logFollowing, d.renderedLogSource, row)
	}
}

func TestHandleKeysPassesInputThroughWhenPopupActive(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.activeInput = true
	for _, r := range []rune{'m', 'r', 't', 'd', 'j', 'k', 'q', 'g'} {
		event := tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone)
		if got := d.handleKeys(event); got != event {
			t.Fatalf("expected rune %q to pass through while input is active", r)
		}
	}
}

func TestHandleKeysUsesLetterShortcutsWhenNoInputActive(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	if got := d.handleKeys(tcell.NewEventKey(tcell.KeyRune, 'd', tcell.ModNone)); got != nil {
		t.Fatalf("expected database shortcut to be handled, got %#v", got)
	}
	if !d.showDatabasePanel {
		t.Fatal("expected d to toggle the database panel")
	}
	if got := d.handleKeys(tcell.NewEventKey(tcell.KeyRune, 'l', tcell.ModNone)); got != nil {
		t.Fatalf("expected log shortcut to be handled, got %#v", got)
	}
	if !d.showDaemonLog || d.showDatabasePanel {
		t.Fatalf("expected l to toggle daemon log and hide database panel, got daemon=%v database=%v", d.showDaemonLog, d.showDatabasePanel)
	}
}

func TestMaybeStopDaemonForTUIOnlyStopsOwnedDaemon(t *testing.T) {
	previousStop := stopDaemonForTUI
	calls := 0
	stopDaemonForTUI = func(_ *daemon.Client, ctx context.Context, requestID string) (bool, error) {
		if requestID == "" {
			t.Fatal("missing owned stop request ID")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("expected shutdown call to have a deadline")
		}
		calls++
		return true, nil
	}
	t.Cleanup(func() { stopDaemonForTUI = previousStop })

	if err := maybeStopDaemonForTUI(nil, false, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("expected unowned daemon to be left running, got %d stop calls", calls)
	}
	if err := maybeStopDaemonForTUI(nil, true, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("expected owned daemon to be stopped once, got %d stop calls", calls)
	}
}

func TestDashboardReadsOnlyCompletedEventLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	d := &dashboard{eventsPath: path}
	if err := os.WriteFile(path, []byte("{\"task\":\"one\"}\n{\"task\":\"tw"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := d.readNewEvents(); len(got) != 1 || got[0].Task != "one" {
		t.Fatalf("first read: %+v", got)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("o\"}\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("append: %v, close: %v", err, closeErr)
	}
	if got := d.readNewEvents(); len(got) != 1 || got[0].Task != "two" {
		t.Fatalf("completed second event: %+v", got)
	}
	if got := d.readNewEvents(); len(got) != 0 {
		t.Fatalf("replayed events: %+v", got)
	}
}

func TestTUICleanupFailureIsReportedAfterOrdinaryQuit(t *testing.T) {
	diagnostics, err := startTUIDiagnostics(t.TempDir(), "failed-stop")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { diagnostics.close(diagnostics.recordedFailure()) }()
	diagnostics.recordExitRequest("quit_binding", 0, "dashboard.handleKeys")
	previousStop := stopDaemonForTUI
	stopDaemonForTUI = func(*daemon.Client, context.Context, string) (bool, error) {
		return false, context.DeadlineExceeded
	}
	t.Cleanup(func() { stopDaemonForTUI = previousStop })
	_ = maybeStopDaemonForTUI(nil, true, diagnostics)
	if err := diagnostics.recordedFailure(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("TUI final result after owned stop timed out = %v", err)
	}
}

func TestTUICleanupRecordsRequestAndPreservesFailure(t *testing.T) {
	diagnostics, err := startTUIDiagnostics(t.TempDir(), "cleanup-failure")
	if err != nil {
		t.Fatal(err)
	}
	original := diagnostics.recordError(errors.New("initiating TUI failure"))
	previousStop := stopDaemonForTUI
	requestID := ""
	stopDaemonForTUI = func(_ *daemon.Client, _ context.Context, id string) (bool, error) {
		requestID = id
		data, err := os.ReadFile(diagnostics.path)
		if err != nil {
			t.Fatal(err)
		}
		if id == "" || !strings.Contains(string(data), "event=daemon_cleanup_started request_id="+id) {
			t.Fatalf("request was sent before its cause was retained: %s", data)
		}
		return false, context.Canceled
	}
	t.Cleanup(func() { stopDaemonForTUI = previousStop })
	if err := maybeStopDaemonForTUI(nil, true, diagnostics); !errors.Is(err, context.Canceled) {
		t.Fatalf("cleanup result changed: %v", err)
	}
	if diagnostics.recordedFailure() != original {
		t.Fatal("cleanup overwrote the initiating failure")
	}
	diagnostics.close(original)
	data, err := os.ReadFile(diagnostics.path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, "event=daemon_cleanup_started request_id="+requestID)
	end := strings.Index(text, "event=daemon_cleanup_completed request_id="+requestID+" error=true")
	if start < 0 || end <= start || !strings.Contains(text[:start], "initiating TUI failure") || !strings.Contains(text[end:], "cancelled=true") || !strings.Contains(text[end:], "event=tui_stopped status=error reason=error") {
		t.Fatalf("cleanup outcomes or initiating failure were lost: %s", text)
	}
}

func TestCompactTUIStatusTruncatesAndRemovesDynamicColorMarkers(t *testing.T) {
	got := compactTUIStatus("one   [two]   three four five", 18)
	if got != "one (two) three..." {
		t.Fatalf("unexpected compact status: %q", got)
	}
}

func tuiProgressContains(progress []string, want string) bool {
	for _, message := range progress {
		if strings.Contains(message, want) {
			return true
		}
	}
	return false
}

func TestScrollLogsClampsAtTop(t *testing.T) {
	d := newDashboard(t.TempDir(), "abc123")
	d.logs.SetText(strings.Repeat("line\n", 50))
	d.logs.ScrollTo(10, 0)
	d.scrollLogs(-100)
	row, _ := d.logs.GetScrollOffset()
	if row != 0 {
		t.Fatalf("expected log scroll to clamp at top, got row %d", row)
	}
}

func TestLoadSnapshotAllowsMissingInitialStatus(t *testing.T) {
	worktree := t.TempDir()
	inst, err := instance.Resolve(worktree, "test")
	if err != nil {
		t.Fatal(err)
	}
	inst.LastRun.Target = "up"
	inst.LastRun.Mode = api.ModeDev
	if err := instance.Save(inst); err != nil {
		t.Fatal(err)
	}

	snap, err := loadSnapshot(worktree, inst.ID, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if snap.state == nil {
		t.Fatal("expected placeholder state")
	}
	if snap.state.Target != "up" {
		t.Fatalf("unexpected placeholder target %q", snap.state.Target)
	}
	if snap.state.Mode != api.ModeDev {
		t.Fatalf("unexpected placeholder mode %q", snap.state.Mode)
	}
	if len(snap.nodes) != 0 {
		t.Fatalf("expected no nodes before initial status, got %d", len(snap.nodes))
	}
}

func TestLoadSnapshotPreservesRecordedResourcesAfterDaemonExit(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("HOME", cacheRoot)
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	t.Setenv("LOCALAPPDATA", cacheRoot)
	worktree := t.TempDir()
	inst, err := instance.Resolve(worktree, "test")
	if err != nil {
		t.Fatal(err)
	}
	inst.Env["RECOVERY_VALUE"] = "preserve"
	inst.LastRun = api.RunConfig{Target: "development", Mode: api.ModeWatch}
	if err := instance.Save(inst); err != nil {
		t.Fatal(err)
	}
	if err := instance.RecordDaemon(inst, 1<<30, "daemon.log"); err != nil {
		t.Fatal(err)
	}
	nodes := map[string]api.NodeStatus{
		"process": {Name: "process", Kind: "service", State: api.StateRunning, PID: os.Getpid()},
		"handle":  {Name: "handle", Kind: "service", State: api.StateReady},
	}
	if err := instance.SaveStatus(worktree, inst.ID, "development", api.ModeWatch, nodes); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(worktree, ".devflow", "state", "instances", inst.ID)
	before := map[string][]byte{}
	for _, name := range []string{"instance.json", "runtime.env", "status.json", "daemon.json"} {
		before[name], err = os.ReadFile(filepath.Join(stateDir, name))
		if err != nil {
			t.Fatal(err)
		}
	}

	snap, err := loadSnapshot(worktree, inst.ID, false, false, "process")
	if err != nil {
		t.Fatal(err)
	}
	if snap.daemon == nil || snap.daemon.Alive || snap.daemon.PID != 1<<30 {
		t.Errorf("snapshot hid the recorded daemon exit: %+v", snap.daemon)
	}
	for name, want := range nodes {
		if got := snap.state.Nodes[name]; got.State != want.State || got.PID != want.PID {
			t.Errorf("snapshot claimed resource %q was cleaned up: %+v", name, got)
		}
	}
	for name, want := range before {
		got, err := os.ReadFile(filepath.Join(stateDir, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("read-only snapshot changed %s: %v", name, err)
		}
	}
}

func TestLoadSnapshotOverlaysLastRunOnEmptyPersistedStatus(t *testing.T) {
	worktree := t.TempDir()
	inst, err := instance.Resolve(worktree, "test")
	if err != nil {
		t.Fatal(err)
	}
	inst.LastRun.Target = "up"
	inst.LastRun.Mode = api.ModeWatch
	if err := instance.Save(inst); err != nil {
		t.Fatal(err)
	}
	if err := instance.SaveStatus(worktree, inst.ID, "", "", map[string]api.NodeStatus{}); err != nil {
		t.Fatal(err)
	}

	snap, err := loadSnapshot(worktree, inst.ID, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if snap.state.Target != "up" || snap.state.Mode != api.ModeWatch {
		t.Fatalf("expected last run target/mode overlay, got target=%q mode=%q", snap.state.Target, snap.state.Mode)
	}
}

func TestLoadSnapshotDatabasePanelReadsPrismaSnapshots(t *testing.T) {
	worktree := t.TempDir()
	inst, err := instance.Resolve(worktree, "test")
	if err != nil {
		t.Fatal(err)
	}
	snapshotRoot := t.TempDir()
	inst.DB = api.DBInstance{
		Name:          "app_wt_abc",
		Host:          "127.0.0.1",
		Port:          55432,
		ContainerName: "devflow-pg-abc",
		SnapshotRoot:  snapshotRoot,
	}
	if err := instance.Save(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SavePrismaSnapshot(snapshotRoot, "prisma_001", &database.PrismaState{
		SchemaHash: "schema",
		Migrations: []database.PrismaMigration{
			{Name: "001_init", Hash: "a"},
		},
		FullHash: "full",
	}); err != nil {
		t.Fatal(err)
	}

	snap, err := loadSnapshot(worktree, inst.ID, false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if snap.logTitle != databasePanelTitle {
		t.Fatalf("expected database panel snapshot, got %q", snap.logTitle)
	}
	if len(snap.prisma) != 1 || snap.prisma[0].Key != "prisma_001" {
		t.Fatalf("expected loaded Prisma snapshot summary, got %+v", snap.prisma)
	}
}

type testProject struct {
	name    string
	tasks   []project.Task
	targets []project.Target
}

func (p testProject) Name() string              { return p.name }
func (p testProject) Tasks() []project.Task     { return p.tasks }
func (p testProject) Targets() []project.Target { return p.targets }
func (p testProject) ConfigureInstance(ctx context.Context, worktree string) (project.InstanceConfig, error) {
	return project.InstanceConfig{}, nil
}

type detectorTestProject struct {
	testProject
	marker string
}

func (p detectorTestProject) DetectWorktree(worktree string) bool {
	_, err := os.Stat(filepath.Join(worktree, p.marker))
	return err == nil
}
