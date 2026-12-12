package tui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/benjaco/devflow/internal/execution"
	"github.com/benjaco/devflow/internal/shutdown"
	"github.com/benjaco/devflow/internal/tasklog"
	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/daemon"
	"github.com/benjaco/devflow/pkg/database"
	"github.com/benjaco/devflow/pkg/graph"
	"github.com/benjaco/devflow/pkg/instance"
	"github.com/benjaco/devflow/pkg/process"
	"github.com/benjaco/devflow/pkg/project"
	"github.com/benjaco/devflow/pkg/watch"
)

type Options struct {
	Worktree   string
	InstanceID string
	Client     *daemon.Client
	Output     io.Writer
}

type snapshot struct {
	instance     *api.Instance
	state        *instance.State
	prompts      []api.Prompt
	nodes        []api.NodeStatus
	daemon       *api.DaemonStatus
	urls         map[string]string
	logTitle     string
	logPath      string
	logLines     []string
	logStartLine int
	logEndLine   int
	logTruncated bool
	logSource    logSource
	prisma       []prismaSnapshotSummary
	prismaErr    string
	prismaCfg    tuiPrismaConfig
	prismaDev    *database.PrismaDevelopmentStatus
	prismaDevErr string
}

type logSourceKind string

const (
	logSourceTask     logSourceKind = "task"
	logSourceDaemon   logSourceKind = "daemon"
	logSourceDatabase logSourceKind = "database"
)

// logSource contains only durable identity. Paths and snapshot metadata are
// deliberately excluded because they can disappear briefly during service
// replacement or change as a log is rotated.
type logSource struct {
	instanceID string
	kind       logSourceKind
	task       string
}

type logSourceState struct {
	initialized     bool
	following       bool
	viewportRow     int
	viewportColumn  int
	absoluteTopLine int
	hasLineAnchor   bool
}

type prismaSnapshotSummary struct {
	Key             string
	CreatedAt       time.Time
	SchemaHash      string
	BaseFingerprint string
	MigrationNames  []string
}

type tuiPrismaConfig struct {
	project.PrismaConfig
	Source    string
	Available bool
}

type dashboard struct {
	root              string
	instanceID        string
	eventsPath        string
	app               *tview.Application
	pages             *tview.Pages
	header            *tview.TextView
	tasks             *tview.Table
	logs              *tview.TextView
	footer            *tview.TextView
	content           *tview.Flex
	layout            *tview.Flex
	tooSmall          *tview.TextView
	showDaemonLog     bool
	showDatabasePanel bool
	selectedName      string
	allNodes          []api.NodeStatus
	currentNodes      []api.NodeStatus
	attentionOnly     bool
	statusMessage     string
	statusAt          time.Time
	busy              bool
	eventOffset       int64
	activePromptID    string
	activeInput       bool
	lastSnapshot      snapshot
	renderedLogSource logSource
	logSourceStates   map[logSource]logSourceState
	logFollowing      bool
	logLineLimit      int
	helpOpen          bool
	lifecycleOverlay  lifecycleOverlayKind
	overlayReturnPane dashboardPane
	lifecycleExecute  func()
	retargetList      *tview.List
	retargetTargets   []string
	retargetCurrent   string
	retargetDetail    *tview.TextView
	focusedPane       dashboardPane
	compactLevel      int
	diagnostics       *tuiDiagnostics
	inputCause        uint64
	terminalObserved  bool
}

type dashboardPane uint8

const (
	dashboardPaneNone dashboardPane = iota
	dashboardPaneTasks
	dashboardPaneLogs
)

type lifecycleOverlayKind uint8

const (
	lifecycleOverlayNone lifecycleOverlayKind = iota
	lifecycleOverlayPlan
	lifecycleOverlayRetarget
)

const (
	fallbackRefreshInterval = 2 * time.Second
	databasePanelTitle      = "database / prisma"
	daemonLogTitle          = "daemon log"
)

var callDaemonForTUI = func(ctx context.Context, root string, req daemon.Request, onEvent func(api.Event)) (daemon.Response, error) {
	if req.Preview {
		return daemon.PreviewLifecycle(ctx, root, req)
	}
	client, _, err := daemon.Ensure(ctx, root, "")
	if err != nil {
		return daemon.Response{}, err
	}
	return client.Call(ctx, req, onEvent)
}

var stopDaemonForTUI = (*daemon.Client).StopOwned

func Run(opts Options) (runErr error) {
	root, id, err := resolveInstance(opts.Worktree, opts.InstanceID)
	if err != nil {
		return err
	}
	if opts.Client != nil && opts.Client.InstanceID() != id {
		return fmt.Errorf("dashboard instance %q differs from daemon client instance %q", id, opts.Client.InstanceID())
	}
	diagnostics, err := startTUIDiagnostics(root, id)
	if err != nil {
		return err
	}
	client := opts.Client
	defer func() {
		if recovered := recover(); recovered != nil {
			runErr = diagnostics.recordRecoveredPanic(recovered)
		}
		// Preserve an initiating error before cancellation or owned cleanup.
		if runErr != nil {
			runErr = diagnostics.recordError(runErr)
		}
		_ = maybeStopDaemonForTUI(client, client.OwnsDaemon(), diagnostics)
		if client != nil && !client.OwnsDaemon() {
			writeDetachedQuitMessage(opts.Output, root, id)
		}
		if recorded := diagnostics.recordedFailure(); recorded != nil {
			runErr = recorded
		}
		diagnostics.close(runErr)
	}()

	if client == nil {
		client, _, err = daemon.Ensure(context.Background(), root, "")
		if err != nil {
			return err
		}
	}
	d := newDashboard(root, id)
	d.diagnostics = diagnostics
	if err := d.refresh(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.startBackground(func() { d.daemonEventLoop(ctx, client) })
	d.startBackground(func() { d.eventLoop(ctx) })
	d.startBackground(func() { d.fallbackRefreshLoop(ctx) })
	return runTUIApplicationWithDiagnostics(d.app, diagnostics)
}

func runTUIApplicationWithDiagnostics(app *tview.Application, diagnostics *tuiDiagnostics) (runErr error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			runErr = diagnostics.recordRecoveredPanic(recovered)
		}
	}()
	runErr = runTUIApplication(app)
	_, terminalError := runErr.(*tcell.EventError)
	diagnostics.recordEvent("event=application_loop_returned terminal_error=%t error=%t error_type=%T", terminalError, runErr != nil, runErr)
	return runErr
}

func runTUIApplication(app *tview.Application) (err error) {
	// tview restores the screen when its event loop panics. On ordinary return
	// Stop is already a no-op, while on initialization errors it finalizes any
	// partially initialized screen before control returns to the shell.
	defer func() {
		if recovered := recover(); recovered != nil {
			panic(recovered)
		}
		app.Stop()
	}()
	return app.Run()
}

func writeDetachedQuitMessage(output io.Writer, root, instanceID string) {
	inst, err := instance.Load(root, instanceID)
	if err != nil || !inst.LastRun.Detached || !instance.ProcessAlive(inst.Daemon.PID) {
		return
	}
	// LastRun is retained for restart even after the watch has stopped.
	owner, err := execution.ReadOwner(root)
	if err != nil || owner == nil || owner.Kind != "daemon" || owner.PID != inst.Daemon.PID ||
		owner.Target != inst.LastRun.Target || owner.Mode != string(inst.LastRun.Mode) {
		return
	}
	if output == nil {
		output = os.Stdout
	}
	_, _ = fmt.Fprintf(output, "DevFlow run %s (%s) remains active. Inspect: devflow status --worktree %q --json  Stop: devflow stop --worktree %q --all\n", inst.LastRun.Target, instanceID, root, root)
}

func maybeStopDaemonForTUI(client *daemon.Client, enabled bool, diagnostics *tuiDiagnostics) error {
	if !enabled {
		diagnostics.recordEvent("event=daemon_cleanup_skipped owned=false")
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdown.RequestTimeout)
	defer cancel()
	requestID := fmt.Sprintf("tui-stop-%d-%d", os.Getpid(), time.Now().UnixNano())
	diagnostics.recordEvent("event=daemon_cleanup_started request_id=%s owned=true", requestID)
	stopped, err := stopDaemonForTUI(client, ctx, requestID)
	if err == nil && !stopped {
		diagnostics.recordEvent("event=daemon_cleanup_skipped request_id=%s reason=owned_daemon_gone", requestID)
		return nil
	}
	diagnostics.recordEvent("event=daemon_cleanup_completed request_id=%s error=%t error_type=%T cancelled=%t deadline=%t", requestID, err != nil, err, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded))
	if err != nil && diagnostics != nil {
		diagnostics.recordError(fmt.Errorf("stop TUI-owned environment: %w", err))
	}
	return err
}

func newDashboard(root, instanceID string) *dashboard {
	d := &dashboard{
		root:            root,
		instanceID:      instanceID,
		eventsPath:      instance.EventsPath(root, instanceID),
		app:             tview.NewApplication(),
		header:          tview.NewTextView(),
		tasks:           tview.NewTable(),
		logs:            tview.NewTextView(),
		footer:          tview.NewTextView(),
		tooSmall:        tview.NewTextView(),
		logSourceStates: map[logSource]logSourceState{},
		logFollowing:    true,
		logLineLimit:    200,
	}

	d.header.
		SetDynamicColors(true).
		SetWrap(false).
		SetBorder(true).
		SetTitle(" Instance ")

	d.tasks.
		SetBorders(false).
		SetSelectable(true, false).
		SetFixed(1, 0).
		SetBorder(true).
		SetTitle(" Tasks ")
	d.tasks.SetSelectionChangedFunc(func(row, _ int) {
		if row <= 0 || row-1 >= len(d.currentNodes) {
			return
		}
		if d.selectTaskSource(d.currentNodes[row-1].Name) {
			d.updateLogs()
		}
	})

	d.logs.
		SetDynamicColors(true).
		SetWrap(false).
		SetBorder(true).
		SetTitle(" Logs ")
	d.logs.SetScrollable(true)
	// Focus callbacks are the source of truth for pane styling. The draw hook
	// runs while tview holds its application lock and therefore must never ask
	// the application for its current focus.
	d.tasks.SetFocusFunc(func() {
		d.focusedPane = dashboardPaneTasks
		d.updateFocusTreatment()
	})
	d.tasks.SetBlurFunc(func() {
		if d.focusedPane == dashboardPaneTasks {
			d.focusedPane = dashboardPaneNone
			d.updateFocusTreatment()
		}
	})
	d.logs.SetFocusFunc(func() {
		d.focusedPane = dashboardPaneLogs
		d.updateFocusTreatment()
	})
	d.logs.SetBlurFunc(func() {
		if d.focusedPane == dashboardPaneLogs {
			d.focusedPane = dashboardPaneNone
			d.updateFocusTreatment()
		}
	})

	d.tasks.SetMouseCapture(func(action tview.MouseAction, event *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		switch action {
		case tview.MouseScrollUp:
			d.scrollLogs(-3)
			return tview.MouseConsumed, nil
		case tview.MouseScrollDown:
			d.scrollLogs(3)
			return tview.MouseConsumed, nil
		default:
			return action, event
		}
	})
	d.logs.SetMouseCapture(func(action tview.MouseAction, event *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		switch action {
		case tview.MouseScrollUp:
			d.app.SetFocus(d.logs)
			d.setLogFollowing(false)
			d.rememberLogScrollDelta(-1)
		case tview.MouseScrollDown:
			d.app.SetFocus(d.logs)
			d.setLogFollowing(false)
			d.rememberLogScrollDelta(1)
		case tview.MouseLeftClick:
			d.app.SetFocus(d.logs)
		}
		return action, event
	})

	d.footer.
		SetDynamicColors(true).
		SetWrap(false).
		SetBorder(true).
		SetTitle(" Keys ")

	d.content = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(d.tasks, 0, 2, true).
		AddItem(d.logs, 0, 3, false)
	d.layout = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(d.header, 7, 0, false).
		AddItem(d.content, 0, 1, true).
		AddItem(d.footer, 5, 0, false)
	d.tooSmall.SetTextAlign(tview.AlignCenter).SetBorder(true).SetTitle(" DevFlow ")
	d.pages = tview.NewPages().
		AddPage("main", d.layout, true, true).
		AddPage("too_small", d.tooSmall, true, false)

	d.setStatus("[green]ready")

	d.app.EnableMouse(true)
	// Keep bracketed paste out of shortcuts and tview's Ctrl+C handler.
	d.app.EnablePaste(true)
	d.app.SetRoot(d.pages, true)
	d.app.SetFocus(d.logs)
	d.app.SetInputCapture(d.captureKeys)
	d.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		width, height := screen.Size()
		if d.diagnostics != nil && !d.terminalObserved {
			d.terminalObserved = true
			tty, hasTty := screen.Tty()
			d.diagnostics.recordEvent("event=terminal_initialized tty=%T has_tty=%t width=%d height=%d raw_input=unavailable", tty, hasTty, width, height)
		}
		if d.applyResponsiveLayout(width, height) {
			d.tooSmall.SetRect(0, 0, width, height)
			d.tooSmall.Draw(screen)
			return true
		}
		return false
	})
	d.updateFocusTreatment()
	return d
}

func (d *dashboard) applyResponsiveLayout(width, height int) bool {
	if width < 40 || height < 10 {
		d.tooSmall.SetText(fmt.Sprintf("Terminal too small (%dx%d)\nResize to at least 40x10. Press ? for help or q to quit.", width, height))
		// Drawing the fallback directly avoids Pages.ShowPage/HidePage here.
		// Those methods can delegate focus back to Application.SetFocus, which
		// would re-enter the application lock held around before-draw callbacks.
		return !d.helpOpen && !d.activeInput && d.lifecycleOverlay == lifecycleOverlayNone
	}
	nextCompact := 0
	if width <= 60 || height < 20 {
		nextCompact = 2
	} else if width < 100 || height < 28 {
		nextCompact = 1
	}
	if nextCompact != d.compactLevel {
		d.compactLevel = nextCompact
		d.renderFooter()
	}
	if d.attentionOnly {
		if d.content.GetItem(0) != d.header {
			// Reuse the widgets when moving panes so focus and scroll state survive.
			d.content.Clear().AddItem(d.header, 0, 1, false).AddItem(d.tasks, 0, 1, true)
			d.layout.Clear().AddItem(d.content, 0, 1, true).AddItem(d.logs, 0, 1, false).AddItem(d.footer, 4, 0, false)
		}
		d.content.SetDirection(tview.FlexColumn)
		d.content.ResizeItem(d.header, min(40, width/3), 0)
		// Four rows fit the task heading and one task; cap the strip so the
		// borderless log keeps most of the space, including on short screens.
		stripHeight := min(7, max(4, height/3))
		d.layout.ResizeItem(d.content, stripHeight, 0)
		d.layout.ResizeItem(d.footer, 4, 0)
		// tview can track the table's end after a resize, hiding the selected
		// task while its log remains open. Clamp the viewport without reselecting.
		row, _ := d.tasks.GetSelection()
		offset, column := d.tasks.GetOffset()
		offset = max(0, min(offset, row-1))
		offset = max(offset, row-(stripHeight-3))
		d.tasks.SetOffset(offset, column)
		return false
	}
	if d.content.GetItem(0) != d.tasks {
		d.content.Clear().AddItem(d.tasks, 0, 2, true).AddItem(d.logs, 0, 3, false)
		d.layout.Clear().AddItem(d.header, 7, 0, false).AddItem(d.content, 0, 1, true).AddItem(d.footer, 5, 0, false)
	}
	wideWorkspace := width >= 120 && height >= 24
	if wideWorkspace {
		d.content.SetDirection(tview.FlexColumn)
	} else {
		d.content.SetDirection(tview.FlexRow)
	}
	switch {
	case height < 16:
		// At 100x12 this leaves six rows for the bordered task table, so
		// navigation remains useful while the optional log pane is hidden.
		d.layout.ResizeItem(d.header, 3, 0)
		d.layout.ResizeItem(d.content, 0, 1)
		d.layout.ResizeItem(d.footer, 3, 0)
		d.content.ResizeItem(d.tasks, 0, 1)
		d.content.ResizeItem(d.logs, 0, 0)
	case height < 24:
		d.layout.ResizeItem(d.header, 3, 0)
		d.layout.ResizeItem(d.content, 0, 1)
		d.layout.ResizeItem(d.footer, 4, 0)
		d.content.ResizeItem(d.tasks, 0, 2)
		d.content.ResizeItem(d.logs, 0, 2)
	default:
		d.layout.ResizeItem(d.header, 7, 0)
		d.layout.ResizeItem(d.content, 0, 1)
		d.layout.ResizeItem(d.footer, 5, 0)
		d.content.ResizeItem(d.tasks, 0, 2)
		d.content.ResizeItem(d.logs, 0, 3)
	}
	return false
}

func (d *dashboard) updateFocusTreatment() {
	d.logs.SetBorder(!d.attentionOnly)
	if d.focusedPane == dashboardPaneTasks {
		d.tasks.SetBorderColor(tcell.ColorLightBlue).SetTitle(" Tasks [FOCUSED] ")
	} else {
		d.tasks.SetBorderColor(tcell.ColorGray).SetTitle(" Tasks ")
	}
	logTitle := strings.TrimSpace(d.logs.GetTitle())
	logTitle = strings.TrimSuffix(logTitle, "[FOCUSED]")
	logTitle = strings.TrimSpace(logTitle)
	if d.focusedPane == dashboardPaneLogs {
		d.logs.SetBorderColor(tcell.ColorLightBlue).SetTitle(" " + logTitle + " [FOCUSED] ")
	} else {
		d.logs.SetBorderColor(tcell.ColorGray).SetTitle(" " + logTitle + " ")
	}
	// Borderless logs hide the TextView title; keep source/follow/focus context
	// in the footer so it stays visible without decorating copied log rows.
	if d.attentionOnly {
		d.footer.SetTitle(d.logs.GetTitle())
	} else {
		d.footer.SetTitle(" Keys ")
	}
}

func (d *dashboard) fallbackRefreshLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(fallbackRefreshInterval):
			d.app.QueueUpdateDraw(func() {
				_ = d.refresh()
			})
		}
	}
}

func (d *dashboard) eventLoop(ctx context.Context) {
	dir := filepath.Dir(d.eventsPath)
	runner, err := watch.New(watch.Options{
		Root:         dir,
		Debounce:     40 * time.Millisecond,
		PollInterval: 250 * time.Millisecond,
		WatchPaths:   []string{"events.jsonl"},
		WatchOnly:    true,
	})
	if err != nil {
		return
	}
	batches, errs, err := runner.Start(ctx)
	if err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-errs:
			if !ok {
				return
			}
		case batch, ok := <-batches:
			if !ok {
				return
			}
			if !stringSliceContains(batch.Files, "events.jsonl") {
				continue
			}
			events := d.readNewEvents()
			d.app.QueueUpdateDraw(func() {
				d.applyEvents(events)
				_ = d.refresh()
			})
		}
	}
}

func (d *dashboard) daemonEventLoop(ctx context.Context, client *daemon.Client) {
	if client == nil {
		return
	}
	_ = client.Subscribe(ctx, func(evt api.Event) {
		d.app.QueueUpdateDraw(func() {
			d.applyEvents([]api.Event{evt})
			_ = d.refresh()
		})
	})
}

func (d *dashboard) captureKeys(event *tcell.EventKey) *tcell.EventKey {
	d.inputCause = d.observeControl(event)
	defer func() { d.inputCause = 0 }()
	forwarded := d.handleKeys(event)
	// tview itself stops on an unchanged Ctrl+C event. Observe only events
	// actually forwarded so a modal consuming a key is not reported as an exit.
	if forwarded == event && event.Key() == tcell.KeyCtrlC {
		d.diagnostics.recordExitRequest("decoded_ctrl_c", d.inputCause, "tview.Application.Run.forwardedCtrlC")
	}
	if d.inputCause != 0 {
		d.diagnostics.recordEvent("event=input_routed input=%d forwarded=%t handler=dashboard.captureKeys", d.inputCause, forwarded != nil)
	}
	return forwarded
}

func (d *dashboard) handleKeys(event *tcell.EventKey) *tcell.EventKey {
	if d.helpOpen {
		if event.Key() == tcell.KeyEsc || (event.Key() == tcell.KeyRune && (event.Rune() == '?' || event.Rune() == 'q')) {
			d.closeHelp()
			return nil
		}
		return event
	}
	if d.routeLifecycleOverlayKey(event) {
		return nil
	}
	if d.activeInput {
		return event
	}
	logsFocused := d.focusedPane == dashboardPaneLogs
	switch event.Key() {
	case tcell.KeyEsc:
		// A terminal parser can synthesize Escape from a delayed sequence.
		// Only modal cancellation uses it; it must never stop owned services.
		d.diagnostics.recordEvent("event=dashboard_escape_ignored input=%d", d.inputCause)
		return nil
	case tcell.KeyTAB, tcell.KeyBacktab:
		if logsFocused {
			d.app.SetFocus(d.tasks)
		} else {
			d.app.SetFocus(d.logs)
		}
		d.updateFocusTreatment()
		d.renderFooter()
		return nil
	case tcell.KeyHome:
		if logsFocused {
			d.setLogFollowing(false)
			d.logs.ScrollToBeginning()
			d.rememberLogScroll(d.renderedLogSource, 0, 0)
			d.updateLogs()
		} else {
			d.selectIndex(0)
		}
		return nil
	case tcell.KeyEnd:
		if logsFocused {
			d.resumeLogFollowing()
		} else {
			d.selectIndex(len(d.currentNodes) - 1)
		}
		return nil
	case tcell.KeyPgUp:
		d.pauseAndScrollLogs(-10)
		return nil
	case tcell.KeyPgDn:
		d.scrollLogs(10)
		return nil
	case tcell.KeyF2:
		d.toggleDatabasePanel()
		return nil
	case tcell.KeyF3:
		d.toggleDaemonLog()
		return nil
	case tcell.KeyF4:
		d.openMigrationPrompt()
		return nil
	case tcell.KeyF5:
		d.triggerInvalidateSelected()
		return nil
	case tcell.KeyF6:
		d.triggerRetargetSelected()
		return nil
	case tcell.KeyRune:
		switch event.Rune() {
		case '?':
			d.openHelp()
			return nil
		case 'q':
			if event.Modifiers() != tcell.ModNone {
				return event
			}
			d.diagnostics.recordExitRequest("quit_binding", 0, "dashboard.handleKeys")
			d.app.Stop()
			return nil
		case 'j':
			if logsFocused {
				d.scrollLogs(1)
			} else {
				d.moveSelection(1)
			}
			return nil
		case 'k':
			if logsFocused {
				d.pauseAndScrollLogs(-1)
			} else {
				d.moveSelection(-1)
			}
			return nil
		case 'g':
			if logsFocused {
				d.setLogFollowing(false)
				d.logs.ScrollToBeginning()
				d.rememberLogScroll(d.renderedLogSource, 0, 0)
				d.updateLogs()
			} else {
				d.selectIndex(0)
			}
			return nil
		case 'G':
			if logsFocused {
				d.resumeLogFollowing()
			} else {
				d.selectIndex(len(d.currentNodes) - 1)
			}
			return nil
		case 'f':
			d.resumeLogFollowing()
			return nil
		case 'o':
			if logsFocused {
				d.loadOlderLogContent()
			}
			return nil
		case 'a':
			d.attentionOnly = !d.attentionOnly
			d.header.ScrollToBeginning()
			d.updateFocusTreatment()
			_ = d.refresh()
			return nil
		case 'l':
			d.toggleDaemonLog()
			return nil
		case 'd':
			d.toggleDatabasePanel()
			return nil
		case 'm':
			d.openMigrationPrompt()
			return nil
		case 'r':
			d.triggerInvalidateSelected()
			return nil
		case 't':
			d.triggerRetargetSelected()
			return nil
		}
	case tcell.KeyDown:
		if logsFocused {
			d.scrollLogs(1)
		} else {
			d.moveSelection(1)
		}
		return nil
	case tcell.KeyUp:
		if logsFocused {
			d.pauseAndScrollLogs(-1)
		} else {
			d.moveSelection(-1)
		}
		return nil
	}
	return event
}

func (d *dashboard) routeLifecycleOverlayKey(event *tcell.EventKey) bool {
	switch d.lifecycleOverlay {
	case lifecycleOverlayNone:
		return false
	case lifecycleOverlayPlan:
		switch event.Key() {
		case tcell.KeyEsc:
			// Consume before changing pages so the key never reaches the restored pane.
			d.closeLifecycleOverlay("[yellow]lifecycle action canceled")
			return true
		}
	case lifecycleOverlayRetarget:
		switch event.Key() {
		case tcell.KeyEsc:
			d.closeLifecycleOverlay("[yellow]retarget canceled")
			return true
		case tcell.KeyEnter:
			d.selectRetargetTarget()
			return true
		case tcell.KeyDown:
			d.moveRetargetSelection(1)
			return true
		case tcell.KeyUp:
			d.moveRetargetSelection(-1)
			return true
		case tcell.KeyRune:
			switch event.Rune() {
			case 'j':
				d.moveRetargetSelection(1)
				return true
			case 'k':
				d.moveRetargetSelection(-1)
				return true
			}
		}
	}
	return false
}

func (d *dashboard) openHelp() {
	if d.activeInput || d.helpOpen {
		return
	}
	help := tview.NewTextView().
		SetDynamicColors(true).
		SetText(strings.Join([]string{
			"[yellow]Navigation[-]  Tab changes pane; j/k or arrows move in the focused pane.",
			"[yellow]Logs[-]        running logs open at the tail; Page Up/up pauses; End/f resumes; o loads older retained lines.",
			"[yellow]Actions[-]     r reruns the selected scope immediately; t previews retarget scope; m creates a migration for the selected task.",
			"[yellow]Views[-]       l switches task/daemon log; d opens database details.",
			"[yellow]Quit[-]        q or Ctrl+C closes the UI; a pre-existing detached run remains active.",
			"[yellow]Escape[-]      closes dialogs or help; does nothing on the dashboard.",
			"",
			"Press Escape, ? or q to close help.",
		}, "\n"))
	help.SetBorder(true).SetTitle(" Contextual Help ")
	d.helpOpen = true
	d.pages.AddPage("help", centered(help, 88, 13), true, true)
	d.app.SetFocus(help)
	d.renderFooter()
}

func (d *dashboard) closeHelp() {
	d.helpOpen = false
	d.pages.RemovePage("help")
	d.app.SetFocus(d.logs)
	d.updateFocusTreatment()
	d.renderFooter()
}

func (d *dashboard) toggleDaemonLog() {
	d.showDaemonLog = !d.showDaemonLog
	if d.showDaemonLog {
		d.showDatabasePanel = false
	}
	d.updateLogs()
}

func (d *dashboard) toggleDatabasePanel() {
	d.showDatabasePanel = !d.showDatabasePanel
	if d.showDatabasePanel {
		d.showDaemonLog = false
	}
	d.updateLogs()
}

func (d *dashboard) moveSelection(delta int) {
	if len(d.currentNodes) == 0 {
		return
	}
	row, _ := d.tasks.GetSelection()
	index := max(0, min(len(d.currentNodes)-1, row-1+delta))
	d.selectIndex(index)
}

func (d *dashboard) selectIndex(index int) {
	if len(d.currentNodes) == 0 {
		return
	}
	index = max(0, min(len(d.currentNodes)-1, index))
	changed := d.selectTaskSource(d.currentNodes[index].Name)
	d.tasks.Select(index+1, 0)
	if changed {
		d.updateLogs()
	}
}

func (d *dashboard) selectTaskSource(name string) bool {
	if name == d.selectedName {
		return false
	}
	d.selectedName = name
	d.logLineLimit = 200
	return true
}

func (d *dashboard) refresh() error {
	requestedSelection := d.selectedName
	snap, err := loadSnapshotWithLogLimit(d.root, d.instanceID, d.showDaemonLog, d.showDatabasePanel, d.selectedName, d.logLineLimit)
	if err != nil {
		d.header.SetText(fmt.Sprintf("[red]failed to load instance state: %v", err))
		return err
	}
	d.allNodes = append([]api.NodeStatus(nil), snap.nodes...)
	d.currentNodes = filterAttentionNodes(snap.nodes, d.attentionOnly)
	snap.nodes = d.currentNodes
	d.header.SetText(strings.Join(renderHeader(snap, d.attentionOnly), "\n"))
	d.renderTasks(snap.nodes)
	d.reconcileSelection()
	if !d.showDaemonLog && !d.showDatabasePanel && d.selectedName != requestedSelection {
		selectedSnap, reloadErr := loadSnapshotWithLogLimit(d.root, d.instanceID, false, false, d.selectedName, d.logLineLimit)
		if reloadErr == nil {
			selectedSnap.nodes = d.currentNodes
			snap = selectedSnap
		}
	}
	d.updateLogsFromSnapshot(snap)
	d.reconcilePrompts(snap)
	d.renderFooter()
	return nil
}

func filterAttentionNodes(nodes []api.NodeStatus, enabled bool) []api.NodeStatus {
	if !enabled {
		return append([]api.NodeStatus(nil), nodes...)
	}
	out := make([]api.NodeStatus, 0, len(nodes))
	for _, node := range nodes {
		switch node.State {
		case api.StateStarting, api.StateReady, api.StateRunning, api.StateRestarting, api.StateFailed, api.StateBlocked, api.StateDegraded, api.StateMigrationNeeded:
			out = append(out, node)
		}
	}
	return out
}

func (d *dashboard) renderTasks(nodes []api.NodeStatus) {
	rowOffset, columnOffset := d.tasks.GetOffset()
	d.tasks.Clear()
	headers := []string{"STATE", "TASK", "KIND", "REASON"}
	if d.attentionOnly {
		headers = headers[:2]
	}
	for col, header := range headers {
		d.tasks.SetCell(0, col, tview.NewTableCell(header).
			SetSelectable(false).
			SetAttributes(tcell.AttrBold).
			SetTextColor(tcell.ColorWhite))
	}
	for row, node := range nodes {
		state := stateBadge(node.State)
		if node.Ready && node.State == api.StateRunning && (node.Kind == string(project.KindService) || node.Kind == string(project.KindDebugService)) {
			state = "READY"
		}
		color := stateColor(node.State)
		d.tasks.SetCell(row+1, 0, tview.NewTableCell(state).
			SetTextColor(color).
			SetSelectable(true))
		d.tasks.SetCell(row+1, 1, tview.NewTableCell(node.Name).
			SetTextColor(color).
			SetSelectable(true).SetExpansion(1))
		if d.attentionOnly {
			continue
		}
		d.tasks.SetCell(row+1, 2, tview.NewTableCell(node.Kind).
			SetTextColor(tcell.ColorGray).
			SetSelectable(true))
		d.tasks.SetCell(row+1, 3, tview.NewTableCell(nodeStateReason(node)).
			SetTextColor(color).
			SetSelectable(true).
			SetMaxWidth(56))
	}
	d.tasks.SetOffset(rowOffset, columnOffset)
}

func nodeStateReason(node api.NodeStatus) string {
	switch node.State {
	case api.StateFailed, api.StateCanceled, api.StateBlocked, api.StateDegraded, api.StateMigrationNeeded:
		reason := strings.TrimSpace(node.LastError)
		if reason == "" {
			return string(node.State)
		}
		if len(reason) > 120 {
			return reason[:117] + "..."
		}
		return reason
	default:
		return ""
	}
}

func (d *dashboard) reconcileSelection() {
	if len(d.currentNodes) == 0 {
		// An atomic daemon status replacement can briefly expose no nodes. Keep
		// the selected task identity so that this incomplete snapshot cannot be
		// mistaken for a user-requested log-source switch.
		return
	}
	if d.selectedName != "" {
		for i, node := range d.currentNodes {
			if node.Name == d.selectedName {
				d.tasks.Select(i+1, 0)
				return
			}
		}
	}
	d.selectTaskSource(d.currentNodes[0].Name)
	d.tasks.Select(1, 0)
}

func (d *dashboard) updateLogs() {
	snap, err := loadSnapshotWithLogLimit(d.root, d.instanceID, d.showDaemonLog, d.showDatabasePanel, d.selectedName, d.logLineLimit)
	if err != nil {
		d.logs.SetTitle(" Logs ")
		d.logs.SetText(fmt.Sprintf("failed to load logs: %v", err))
		d.updateFocusTreatment()
		return
	}
	d.updateLogsFromSnapshot(snap)
}

func (d *dashboard) updateLogsFromSnapshot(snap snapshot) {
	nextSource := d.logSourceForSnapshot(snap)
	snap.logSource = nextSource
	snap = d.preserveTransientLogSnapshot(snap, nextSource)
	d.lastSnapshot = snap

	state := d.logSourceState(nextSource)
	// The per-source state is authoritative. Snapshot rendering never changes
	// follow preference, even if lifecycle/log metadata was temporarily absent.
	d.logFollowing = state.following
	followState := "PAUSED"
	if d.logFollowing {
		followState = "FOLLOWING"
	}
	d.logs.SetTitle(" " + snap.logTitle + " · " + followState + " ")
	lines := renderLogPanel(snap, d.selectedName)
	d.logs.SetText(strings.Join(lines, "\n"))
	if d.logFollowing {
		d.logs.ScrollToEnd()
		state.hasLineAnchor = false
	} else {
		var row, col int
		state, row, col = d.viewportForSnapshot(state, snap)
		d.logs.ScrollTo(row, col)
		state.viewportRow = row
		state.viewportColumn = col
	}
	d.logSourceStates[nextSource] = state
	d.renderedLogSource = nextSource
	d.updateFocusTreatment()
}

func (d *dashboard) logSourceForSnapshot(snap snapshot) logSource {
	if snap.logSource.kind != "" {
		return snap.logSource
	}
	source := logSource{instanceID: d.instanceID, kind: logSourceTask, task: d.selectedName}
	switch {
	case d.showDatabasePanel || snap.logTitle == databasePanelTitle:
		source.kind = logSourceDatabase
		source.task = ""
	case d.showDaemonLog || snap.logTitle == daemonLogTitle:
		source.kind = logSourceDaemon
		source.task = ""
	case source.task == "":
		if selected := findSelectedNode(snap.nodes, ""); selected != nil {
			source.task = selected.Name
		}
	}
	return source
}

func (d *dashboard) logSourceState(source logSource) logSourceState {
	if d.logSourceStates == nil {
		d.logSourceStates = map[logSource]logSourceState{}
	}
	state, ok := d.logSourceStates[source]
	if !ok || !state.initialized {
		state = logSourceState{initialized: true, following: true}
		d.logSourceStates[source] = state
	}
	return state
}

func (d *dashboard) setLogFollowing(following bool) {
	source := d.renderedLogSource
	if source.kind == "" {
		source = d.logSourceForSnapshot(d.lastSnapshot)
	}
	state := d.logSourceState(source)
	state.following = following
	if following {
		state.hasLineAnchor = false
	}
	d.logSourceStates[source] = state
	d.logFollowing = following
}

func (d *dashboard) preserveTransientLogSnapshot(snap snapshot, source logSource) snapshot {
	previous := d.lastSnapshot
	if source != d.renderedLogSource || source != d.logSourceForSnapshot(previous) || len(previous.logLines) == 0 || len(snap.logLines) > 0 {
		return snap
	}
	if source.kind == logSourceDatabase || !transientEmptyLogAllowed(snap, source) {
		return snap
	}
	// Status and log files are replaced independently. Carry the complete
	// retained window until the same logical source publishes usable metadata
	// again, avoiding a false source transition and a clamped historical view.
	if snap.logPath == "" {
		snap.logPath = previous.logPath
	}
	snap.logLines = append([]string(nil), previous.logLines...)
	snap.logStartLine = previous.logStartLine
	snap.logEndLine = previous.logEndLine
	snap.logTruncated = previous.logTruncated
	return snap
}

func transientEmptyLogAllowed(snap snapshot, source logSource) bool {
	if source.kind == logSourceDaemon {
		return true
	}
	if source.kind != logSourceTask {
		return false
	}
	var node *api.NodeStatus
	for index := range snap.nodes {
		if snap.nodes[index].Name == source.task {
			node = &snap.nodes[index]
			break
		}
	}
	if node == nil {
		return true
	}
	switch node.State {
	case api.StatePending, api.StateStarting, api.StateReady, api.StateRunning, api.StateRestarting, api.StateDirty:
		return true
	default:
		return false
	}
}

func logContentStartRow(snap snapshot, selectedName string) (int, bool) {
	if snap.logStartLine <= 0 || len(snap.logLines) == 0 {
		return 0, false
	}
	return len(renderLogPanel(snap, selectedName)) - len(snap.logLines), true
}

func (d *dashboard) viewportForSnapshot(state logSourceState, snap snapshot) (logSourceState, int, int) {
	row := state.viewportRow
	if !state.hasLineAnchor {
		return state, max(0, row), max(0, state.viewportColumn)
	}
	contentStart, ok := logContentStartRow(snap, d.selectedName)
	if !ok {
		return state, max(0, row), max(0, state.viewportColumn)
	}
	absolute := max(snap.logStartLine, min(snap.logEndLine, state.absoluteTopLine))
	offset := min(len(snap.logLines)-1, max(0, absolute-snap.logStartLine))
	state.absoluteTopLine = snap.logStartLine + offset
	state.viewportRow = contentStart + offset
	state.viewportColumn = max(0, state.viewportColumn)
	return state, state.viewportRow, state.viewportColumn
}

func absoluteLogLineAtRow(snap snapshot, selectedName string, row int) (int, bool) {
	contentStart, ok := logContentStartRow(snap, selectedName)
	if !ok || row < contentStart {
		return 0, false
	}
	offset := min(len(snap.logLines)-1, max(0, row-contentStart))
	return snap.logStartLine + offset, true
}

func (d *dashboard) scrollLogs(delta int) {
	if delta == 0 {
		return
	}
	wasFollowing := d.logFollowing
	row, col := d.desiredLogScroll(d.renderedLogSource)
	if wasFollowing {
		row, col = d.logs.GetScrollOffset()
	}
	d.setLogFollowing(false)
	nextRow := row + delta
	if nextRow < 0 {
		nextRow = 0
	}
	d.logs.ScrollTo(nextRow, col)
	d.rememberLogScroll(d.renderedLogSource, nextRow, col)
}

func (d *dashboard) pauseAndScrollLogs(delta int) {
	d.scrollLogs(delta)
	d.updateLogs()
}

func (d *dashboard) resumeLogFollowing() {
	d.setLogFollowing(true)
	if d.lastSnapshot.state != nil || d.lastSnapshot.logTitle != "" {
		d.updateLogsFromSnapshot(d.lastSnapshot)
	} else {
		d.updateLogs()
	}
}

func (d *dashboard) loadOlderLogContent() {
	if !d.lastSnapshot.logTruncated {
		d.setStatus("[yellow]the complete retained log is already loaded")
		return
	}
	previous := d.lastSnapshot
	nextLimit := min(1000, d.logLineLimit+200)
	if nextLimit == d.logLineLimit {
		d.setStatus(fmt.Sprintf("[yellow]the maximum retained window of %d lines is already loaded", d.logLineLimit))
		return
	}
	d.setStatus(fmt.Sprintf("[yellow]loading up to %d retained log lines...", nextLimit))
	snap, err := loadSnapshotWithLogLimit(d.root, d.instanceID, d.showDaemonLog, d.showDatabasePanel, d.selectedName, nextLimit)
	if err != nil {
		d.setStatus(fmt.Sprintf("[red]failed to load older log content: %v", err))
		return
	}
	d.logLineLimit = nextLimit
	prepended := 0
	if d.logSourceForSnapshot(previous) == d.logSourceForSnapshot(snap) && previous.logStartLine > snap.logStartLine {
		prepended = previous.logStartLine - snap.logStartLine
	}
	d.updateLogsFromSnapshot(snap)
	if prepended > 0 {
		d.setStatus(fmt.Sprintf("[green]loaded %d older retained log lines", prepended))
	} else {
		d.setStatus("[yellow]no additional retained log lines were available")
	}
}

func (d *dashboard) rememberLogScrollDelta(delta int) {
	if delta == 0 {
		return
	}
	row, col := d.logs.GetScrollOffset()
	nextRow := row + delta
	if nextRow < 0 {
		nextRow = 0
	}
	d.rememberLogScroll(d.renderedLogSource, nextRow, col)
}

func (d *dashboard) desiredLogScroll(source logSource) (int, int) {
	if source.kind != "" {
		state := d.logSourceState(source)
		return state.viewportRow, state.viewportColumn
	}
	return d.logs.GetScrollOffset()
}

func (d *dashboard) rememberLogScroll(source logSource, row, col int) {
	if source.kind == "" {
		return
	}
	if row < 0 {
		row = 0
	}
	if col < 0 {
		col = 0
	}
	state := d.logSourceState(source)
	state.following = d.logFollowing
	state.viewportRow = row
	state.viewportColumn = col
	if absolute, ok := absoluteLogLineAtRow(d.lastSnapshot, d.selectedName, row); ok {
		state.absoluteTopLine = absolute
		state.hasLineAnchor = true
	}
	d.logSourceStates[source] = state
}

func (d *dashboard) setStatus(msg string) {
	d.statusMessage = truncateStatusMessage(msg, 240)
	d.statusAt = time.Now()
	d.renderFooter()
}

func truncateStatusMessage(message string, limit int) string {
	if limit <= 0 || len(message) <= limit {
		return message
	}
	const suffix = "… (? help; task log has details)"
	return truncateTUILogLine(message, limit-len(suffix)) + suffix
}

func (d *dashboard) renderFooter() {
	status := d.statusMessage
	if status == "" {
		status = "[green]ready"
	}
	timestamp := ""
	if !d.statusAt.IsZero() {
		timestamp = d.statusAt.Format("15:04:05") + "  "
	}
	if d.helpOpen {
		d.footer.SetText("Escape/? close help\n" + timestamp + status)
		return
	}
	if d.activeInput {
		d.footer.SetText("Enter accept  Escape cancel  editing keys available\n" + timestamp + status)
		return
	}
	if d.attentionOnly || d.compactLevel >= 2 {
		d.footer.SetText("? help  Tab focus  q quit  f follow  o older  a attention\n" + timestamp + status)
		return
	}
	d.footer.SetText("? help  Tab focus  q quit  j/k/arrows move  Home/End contextual  f follow  o older\n" +
		"l task/daemon log  d db  a attention  m migration  r rerun  t retarget\n" + timestamp + status)
}

func migrationActionForTask(p project.Project, task string) (project.Action, error) {
	var actions, matches []project.Action
	for _, action := range project.Actions(p) {
		if action.Kind != database.ActionMigrationCreate {
			continue
		}
		actions = append(actions, action)
		// Match declared relationships, not component names or shared database dependencies.
		if task != "" && (action.Task == task || slices.Contains(action.Effects.Invalidates, task)) {
			matches = append(matches, action)
		}
	}
	if len(matches) > 0 {
		actions = matches
	}
	if len(actions) == 1 {
		return actions[0], nil
	}
	if len(actions) == 0 {
		return project.Action{}, fmt.Errorf("no migration-create action is registered")
	}
	ids := make([]string, 0, len(actions))
	for _, action := range actions {
		ids = append(ids, action.ID)
	}
	return project.Action{}, fmt.Errorf("ambiguous migration action for task %q; select a task associated with one of: %s", task, strings.Join(ids, ", "))
}

func (d *dashboard) openMigrationPrompt() {
	if d.busy {
		d.setStatus("[yellow]action already running")
		return
	}
	inst, err := instance.Load(d.root, d.instanceID)
	if err != nil {
		d.setStatus(fmt.Sprintf("[red]failed to load instance: %v", err))
		return
	}
	_, p, err := resolveRelaunchProject(d.root, inst)
	if err != nil {
		d.setStatus(fmt.Sprintf("[red]failed to resolve project: %v", err))
		return
	}
	action, err := migrationActionForTask(p, d.selectedName)
	if err != nil {
		d.setStatus("[red]" + tview.Escape(err.Error()))
		return
	}
	title := action.Label
	if title == "" {
		title = "Create Migration"
	}
	var input *tview.InputField
	input = tview.NewInputField().
		SetLabel("Migration name ").
		SetFieldWidth(48).
		SetDoneFunc(func(key tcell.Key) {
			switch key {
			case tcell.KeyEscape:
				d.closeMigrationPrompt()
				return
			case tcell.KeyEnter:
			default:
				return
			}
			name := strings.TrimSpace(input.GetText())
			if name == "" {
				d.setStatus("[red]migration name is required")
				return
			}
			d.closeMigrationPrompt()
			// Keep the action shown by this prompt even if a refresh changes selection.
			d.triggerGenerateMigration(action.ID, name)
		})
	frame := tview.NewFrame(input).
		SetBorders(1, 1, 1, 1, 1, 1).
		AddText(tview.Escape(title), true, tview.AlignCenter, tcell.ColorWhite).
		AddText("Enter creates the migration. Escape cancels.", false, tview.AlignCenter, tcell.ColorGray).
		AddText(tview.Escape(action.ID), false, tview.AlignCenter, tcell.ColorGray)
	d.activeInput = true
	d.pages.AddPage("migration", centered(frame, 84, 8), true, true)
	d.app.SetFocus(input)
	d.renderFooter()
}

func (d *dashboard) closeMigrationPrompt() {
	d.activeInput = false
	d.pages.RemovePage("migration")
	d.app.SetFocus(d.logs)
	d.updateFocusTreatment()
	d.renderFooter()
}

func (d *dashboard) triggerGenerateMigration(actionID, name string) {
	if d.busy {
		d.setStatus("[yellow]action already running")
		return
	}
	if strings.TrimSpace(name) == "" {
		d.setStatus("[red]migration name is required")
		return
	}
	d.busy = true
	d.showDatabasePanel = false
	d.showDaemonLog = false
	d.updateLogs()
	d.setStatus(fmt.Sprintf("[yellow]creating migration %q...", name))
	d.startBackground(func() {
		progress := func(message string) {
			message = strings.TrimSpace(message)
			if message == "" {
				return
			}
			d.app.QueueUpdateDraw(func() {
				if d.busy {
					d.setStatus("[yellow]" + message)
				}
			})
		}
		err := generateMigrationFromTUI(d.root, actionID, name, progress)
		d.app.QueueUpdateDraw(func() {
			d.busy = false
			d.showDatabasePanel = err == nil
			d.showDaemonLog = false
			if err != nil {
				d.setStatus(fmt.Sprintf("[red]migration failed: %v", err))
				_ = d.refresh()
				return
			}
			d.setStatus(fmt.Sprintf("[green]created migration %q", name))
			_ = d.refresh()
		})
	})
}

func (d *dashboard) triggerInvalidateSelected() {
	if d.busy {
		d.setStatus("[yellow]action already running")
		return
	}
	node := findSelectedNode(d.currentNodes, d.selectedName)
	if node == nil {
		d.setStatus("[red]no task selected")
		return
	}

	// Invalidate is intentionally a one-key action in the TUI. The daemon still
	// calculates the scoped lifecycle work; only the extra confirmation is skipped.
	d.executeInvalidate(node.Name)
}

func (d *dashboard) executeInvalidate(selected string) {
	d.busy = true
	d.setStatus(fmt.Sprintf("[yellow]rerun running for %s...", selected))
	d.startBackground(func() {
		err := invalidateAndRerunDownstream(d.root, d.instanceID, selected, func() {
			d.app.QueueUpdateDraw(func() {
				d.setStatus(fmt.Sprintf("[yellow]rerun running: invalidated downstream from %s...", selected))
			})
		})
		d.app.QueueUpdateDraw(func() {
			d.busy = false
			if err != nil {
				d.setStatus(fmt.Sprintf("[red]rerun failed: %v", err))
				return
			}
			d.setStatus(fmt.Sprintf("[green]rerun successful for %s", selected))
			_ = d.refresh()
		})
	})
}

func (d *dashboard) triggerRetargetSelected() {
	if d.busy {
		d.setStatus("[yellow]action already running")
		return
	}
	inst, err := instance.Load(d.root, d.instanceID)
	if err != nil {
		d.setStatus(fmt.Sprintf("[red]retarget failed to load instance: %v", err))
		return
	}
	_, p, err := resolveRelaunchProject(d.root, inst)
	if err != nil {
		d.setStatus(fmt.Sprintf("[red]retarget failed to resolve project: %v", err))
		return
	}
	targets := make([]string, 0)
	for _, target := range p.Targets() {
		targets = append(targets, target.Name)
	}
	alternates := 0
	for _, target := range targets {
		if target != inst.LastRun.Target {
			alternates++
		}
	}
	if alternates == 0 {
		d.setStatus("[yellow]no alternate target is available")
		return
	}
	d.openRetargetChooser(inst.LastRun.Target, targets)
}

func (d *dashboard) openRetargetChooser(current string, targets []string) {
	ordered := append([]string(nil), targets...)
	sort.Strings(ordered)
	if len(ordered) == 0 {
		d.setStatus("[yellow]no target is available")
		return
	}

	detail := tview.NewTextView().
		SetDynamicColors(false).
		SetWrap(true).
		SetWordWrap(false)
	list := tview.NewList().
		ShowSecondaryText(false).
		SetWrapAround(false)
	initialIndex := 0
	foundAlternative := false
	for index, target := range ordered {
		label := target
		if target == current {
			label += "  (current)"
		} else if !foundAlternative {
			// Match the former chooser's safe default: Enter should preview an
			// actual retarget, while the active target remains visible and marked.
			initialIndex = index
			foundAlternative = true
		}
		list.AddItem(label, "", 0, nil)
	}
	setDetail := func(index int) {
		if index < 0 || index >= len(ordered) {
			return
		}
		marker := ""
		if ordered[index] == current {
			marker = " (current)"
		}
		detail.SetText(fmt.Sprintf("Selected target%s:\n%s", marker, ordered[index]))
	}
	list.SetChangedFunc(func(index int, _ string, _ string, _ rune) { setDetail(index) })
	list.SetSelectedFunc(func(_ int, _ string, _ string, _ rune) { d.selectRetargetTarget() })
	list.SetDoneFunc(func() { d.closeLifecycleOverlay("[yellow]retarget canceled") })
	list.SetCurrentItem(initialIndex)
	setDetail(initialIndex)

	chooser := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(detail, 4, 0, false).
		AddItem(list, 0, 1, true)
	chooser.SetBorder(true).SetTitle(" Retarget ")
	height := min(24, max(10, len(ordered)+7))

	d.retargetList = list
	d.retargetTargets = ordered
	d.retargetCurrent = current
	d.retargetDetail = detail
	d.openLifecycleOverlay(lifecycleOverlayRetarget, wideCentered(chooser, height))
	d.app.SetFocus(list)
	d.setStatus("[yellow]retarget chooser open; arrows or j/k select, Enter previews, Escape cancels")
}

func (d *dashboard) planRetarget(selected string) {
	d.busy = true
	d.setStatus(fmt.Sprintf("[yellow]retarget request accepted for %s; planning scope...", selected))
	d.startBackground(func() {
		plan, err := previewLifecycleForTUI(d.root, daemon.Request{Action: daemon.ActionRetarget, Target: selected})
		d.app.QueueUpdateDraw(func() {
			d.busy = false
			if err != nil {
				d.setStatus(fmt.Sprintf("[red]retarget planning failed: %v", err))
				return
			}
			d.openLifecyclePlan(plan, func() { d.executeRetarget(selected) })
		})
	})
}

func (d *dashboard) executeRetarget(selected string) {
	d.busy = true
	d.setStatus(fmt.Sprintf("[yellow]retarget running for %s...", selected))
	d.startBackground(func() {
		err := retargetAndRelaunch(d.root, d.instanceID, selected)
		d.app.QueueUpdateDraw(func() {
			d.busy = false
			if err != nil {
				d.setStatus(fmt.Sprintf("[red]retarget failed: %v", err))
				return
			}
			d.setStatus(fmt.Sprintf("[green]retarget successful for %s", selected))
			_ = d.refresh()
		})
	})
}

func (d *dashboard) openLifecyclePlan(plan api.LifecyclePlan, execute func()) {
	text := strings.Join([]string{
		fmt.Sprintf("Action: %s", plan.RequestedAction),
		fmt.Sprintf("Selected: %s%s", plan.SelectedTask, plan.SelectedTarget),
		fmt.Sprintf("Invalidate: %s", lifecycleList(plan.TasksToInvalidate)),
		fmt.Sprintf("Stop: %s", lifecycleList(plan.ProcessesToStop)),
		fmt.Sprintf("Execute: %s", lifecycleList(plan.TasksToExecute)),
		fmt.Sprintf("Preserve: %s", lifecycleList(plan.ServicesToPreserve)),
		fmt.Sprintf("Restart/start: %s", lifecycleList(plan.ServicesToRestart)),
	}, "\n")
	modal := tview.NewModal().
		SetText(text).
		AddButtons([]string{"Execute", "Cancel"}).
		SetDoneFunc(func(_ int, label string) {
			if label != "Execute" {
				d.closeLifecycleOverlay("[yellow]lifecycle action canceled")
				return
			}
			d.confirmLifecyclePlan()
		})
	d.lifecycleExecute = execute
	d.openLifecycleOverlay(lifecycleOverlayPlan, modal)
	d.app.SetFocus(modal)
	d.setStatus("[yellow]lifecycle plan ready; Enter executes, Escape cancels")
}

func (d *dashboard) openLifecycleOverlay(kind lifecycleOverlayKind, primitive tview.Primitive) {
	returnPane := d.focusedPane
	if returnPane == dashboardPaneNone {
		returnPane = dashboardPaneLogs
	}
	d.overlayReturnPane = returnPane
	d.lifecycleOverlay = kind
	d.activeInput = true
	d.pages.AddPage("lifecycle_overlay", primitive, true, true)
}

func (d *dashboard) confirmLifecyclePlan() {
	if d.lifecycleOverlay != lifecycleOverlayPlan {
		return
	}
	execute := d.lifecycleExecute
	// Clear the callback before invoking it. Keyboard input is captured at the
	// application boundary and modal mouse callbacks share this path, so even a
	// repeated event cannot execute a lifecycle action twice.
	d.lifecycleExecute = nil
	d.closeLifecycleOverlay("")
	if execute != nil {
		execute()
	}
}

func (d *dashboard) moveRetargetSelection(delta int) {
	if d.lifecycleOverlay != lifecycleOverlayRetarget || d.retargetList == nil || len(d.retargetTargets) == 0 {
		return
	}
	index := d.retargetList.GetCurrentItem()
	index = max(0, min(len(d.retargetTargets)-1, index+delta))
	d.retargetList.SetCurrentItem(index)
}

func (d *dashboard) selectRetargetTarget() {
	if d.lifecycleOverlay != lifecycleOverlayRetarget || d.retargetList == nil {
		return
	}
	index := d.retargetList.GetCurrentItem()
	if index < 0 || index >= len(d.retargetTargets) {
		return
	}
	selected := d.retargetTargets[index]
	current := d.retargetCurrent
	d.closeLifecycleOverlay("")
	if selected == current {
		d.setStatus(fmt.Sprintf("[yellow]target %s is already active", selected))
		return
	}
	d.planRetarget(selected)
}

func (d *dashboard) closeLifecycleOverlay(status string) {
	returnPane := d.overlayReturnPane
	d.lifecycleOverlay = lifecycleOverlayNone
	d.overlayReturnPane = dashboardPaneNone
	d.lifecycleExecute = nil
	d.retargetList = nil
	d.retargetTargets = nil
	d.retargetCurrent = ""
	d.retargetDetail = nil
	d.activeInput = false
	d.pages.RemovePage("lifecycle_overlay")
	if returnPane == dashboardPaneTasks {
		d.app.SetFocus(d.tasks)
	} else {
		d.app.SetFocus(d.logs)
	}
	d.updateFocusTreatment()
	if status != "" {
		d.setStatus(status)
	} else {
		d.renderFooter()
	}
}

func lifecycleList(values []string) string {
	if len(values) == 0 {
		return "none"
	}
	return strings.Join(values, ", ")
}

func loadSnapshot(root, instanceID string, showDaemon bool, showDatabase bool, selectedName string) (snapshot, error) {
	return loadSnapshotWithLogLimit(root, instanceID, showDaemon, showDatabase, selectedName, 200)
}

func loadSnapshotWithLogLimit(root, instanceID string, showDaemon bool, showDatabase bool, selectedName string, logLineLimit int) (snapshot, error) {
	inst, err := instance.Load(root, instanceID)
	if err != nil {
		return snapshot{}, err
	}
	state, err := instance.LoadStatus(root, instanceID)
	if err != nil {
		if !os.IsNotExist(err) {
			return snapshot{}, err
		}
		state = &instance.State{
			Target: inst.LastRun.Target,
			Mode:   inst.LastRun.Mode,
			Nodes:  map[string]api.NodeStatus{},
		}
	}
	if state.Target == "" && inst.LastRun.Target != "" {
		state.Target = inst.LastRun.Target
	}
	if state.Mode == "" && inst.LastRun.Mode != "" {
		state.Mode = inst.LastRun.Mode
	}
	// A daemon exit does not prove its resources stopped. Rendering preserves
	// recovery evidence; only an explicit operation may reconcile ownership.
	daemon := daemonStatus(inst)

	var prisma []prismaSnapshotSummary
	var prismaErr string
	var prismaCfg tuiPrismaConfig
	var prismaDev *database.PrismaDevelopmentStatus
	var prismaDevErr string
	if showDatabase {
		prismaCfg, err = resolvePrismaConfig(root, inst)
		if err != nil {
			prismaDevErr = err.Error()
		}
		if prismaCfg.Available {
			prismaDev, err = database.InspectPrismaDevelopmentStatus(root, prismaCfg.SchemaPath, prismaCfg.MigrationsDir, prismaCfg.BasePaths, inst.DB.SnapshotRoot)
			if err != nil {
				prismaDevErr = err.Error()
			}
		}
		prisma, err = loadPrismaSnapshotSummaries(inst.DB.SnapshotRoot, 10)
		if err != nil {
			prismaErr = err.Error()
		}
	}

	nodes := make([]api.NodeStatus, 0, len(state.Nodes))
	for _, node := range state.Nodes {
		nodes = append(nodes, normalizeTUIState(node, prismaDev))
	}
	orderNodesForTUI(nodes, inst, state.Target)

	selected := findLogNode(nodes, selectedName)
	logTitle := "selected log"
	logPath := ""
	logSource := logSource{instanceID: instanceID, kind: logSourceTask, task: selectedName}
	if showDatabase {
		logTitle = databasePanelTitle
		logSource.kind = logSourceDatabase
		logSource.task = ""
	} else if showDaemon {
		logTitle = daemonLogTitle
		logSource.kind = logSourceDaemon
		logSource.task = ""
		if daemon != nil {
			logPath = daemon.LogPath
		}
	} else if selected != nil {
		logTitle = selected.Name + " log"
		logPath = selected.LogPath
		logSource.task = selected.Name
	} else if selectedName != "" {
		// Preserve the requested task identity across a temporarily incomplete
		// daemon status snapshot even when its mutable log metadata is absent.
		logTitle = selectedName + " log"
	}
	if logLineLimit <= 0 {
		logLineLimit = 200
	}
	logInfo, _ := readLastLinesInfo(logPath, logLineLimit)
	var prompts []api.Prompt
	if state.RunID != "" {
		promptCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		prompts, err = instance.ListPrompts(promptCtx, root, instanceID, state.RunID)
		cancel()
		if err != nil && !errors.Is(err, instance.ErrRunExpired) {
			return snapshot{}, err
		}
	}

	return snapshot{
		instance:     inst,
		state:        state,
		prompts:      prompts,
		nodes:        nodes,
		daemon:       daemon,
		urls:         instanceURLs(inst),
		logTitle:     logTitle,
		logPath:      logPath,
		logLines:     logInfo.lines,
		logStartLine: logInfo.startLine,
		logEndLine:   logInfo.endLine,
		logTruncated: logInfo.truncated,
		logSource:    logSource,
		prisma:       prisma,
		prismaErr:    prismaErr,
		prismaCfg:    prismaCfg,
		prismaDev:    prismaDev,
		prismaDevErr: prismaDevErr,
	}, nil
}

func findLogNode(nodes []api.NodeStatus, selectedName string) *api.NodeStatus {
	if selectedName == "" {
		if len(nodes) == 0 {
			return nil
		}
		return &nodes[0]
	}
	for index := range nodes {
		if nodes[index].Name == selectedName {
			return &nodes[index]
		}
	}
	return nil
}

func orderNodesForTUI(nodes []api.NodeStatus, inst *api.Instance, target string) {
	positions := map[string]int{}
	if inst != nil && strings.TrimSpace(inst.LastRun.Project) != "" && strings.TrimSpace(target) != "" {
		if p, err := project.Lookup(inst.LastRun.Project); err == nil {
			if execProject, resolvedTarget, err := project.ResolveExecutionProject(p, target); err == nil {
				if g, err := graph.New(execProject.Tasks(), execProject.Targets()); err == nil {
					if closure, err := g.TargetClosure(resolvedTarget); err == nil {
						for index, name := range closure {
							positions[name] = index + 1
						}
					}
				}
			}
		}
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		left, leftOK := positions[nodes[i].Name]
		right, rightOK := positions[nodes[j].Name]
		if leftOK != rightOK {
			return leftOK
		}
		if leftOK && left != right {
			return left < right
		}
		return nodes[i].Name < nodes[j].Name
	})
}

func normalizeTUIState(node api.NodeStatus, prismaDev *database.PrismaDevelopmentStatus) api.NodeStatus {
	if node.State == api.StateFailed && looksLikeMigrationNeededStatus(node.LastError) {
		node.State = api.StateMigrationNeeded
	}
	if node.State == api.StateFailed && prismaDev != nil && prismaDev.NeedsNewMigration && node.Name == "db_prepare" {
		node.State = api.StateMigrationNeeded
	}
	return node
}

func renderHeader(snap snapshot, attentionOnly bool) []string {
	if attentionOnly {
		daemonState := "stopped"
		if snap.daemon != nil && snap.daemon.Alive {
			daemonState = "running"
		}
		return []string{
			fmt.Sprintf("[yellow]target[-]: %s", snap.state.Target),
			fmt.Sprintf("[yellow]mode[-]: %s", snap.state.Mode),
			fmt.Sprintf("[yellow]instance[-]: %s", snap.instance.ID),
			fmt.Sprintf("[yellow]daemon[-]: %s", daemonState),
		}
	}
	urlParts := make([]string, 0, len(snap.urls))
	for name, url := range snap.urls {
		urlParts = append(urlParts, fmt.Sprintf("%s=%s", name, url))
	}
	sort.Strings(urlParts)
	if len(urlParts) == 0 {
		urlParts = append(urlParts, "no urls")
	}

	daemonText := "daemon: stopped"
	if snap.daemon != nil {
		state := "stopped"
		if snap.daemon.Alive {
			state = "running"
		}
		daemonText = fmt.Sprintf("daemon: %s pid=%d", state, snap.daemon.PID)
	}

	counts := map[api.NodeState]int{}
	for _, node := range snap.nodes {
		counts[node.State]++
	}

	return []string{
		fmt.Sprintf("[yellow]instance[-]: %s    [yellow]target[-]: %s    [yellow]mode[-]: %s", snap.instance.ID, snap.state.Target, snap.state.Mode),
		fmt.Sprintf("[yellow]worktree[-]: %s", snap.instance.Worktree),
		fmt.Sprintf("[yellow]db[-]: %s host=%s port=%d container=%s", snap.instance.DB.Name, snap.instance.DB.Host, snap.instance.DB.Port, snap.instance.DB.ContainerName),
		fmt.Sprintf("[yellow]urls[-]: %s", strings.Join(urlParts, "    ")),
		fmt.Sprintf("[yellow]%s[-]    [yellow]states[-]: WAIT=%d START=%d RUN=%d READY=%d RSTR=%d CACHE=%d DONE=%d MIGR=%d FAIL=%d BLOCK=%d DEGR=%d CANC=%d STOP=%d",
			daemonText,
			counts[api.StatePending]+counts[api.StateDirty],
			counts[api.StateStarting],
			counts[api.StateRunning],
			counts[api.StateReady],
			counts[api.StateRestarting],
			counts[api.StateCached],
			counts[api.StateDone],
			counts[api.StateMigrationNeeded],
			counts[api.StateFailed],
			counts[api.StateBlocked],
			counts[api.StateDegraded],
			counts[api.StateCanceled],
			counts[api.StateStopped],
		),
	}
}

func (d *dashboard) readNewEvents() []api.Event {
	info, err := os.Stat(d.eventsPath)
	if err != nil {
		return nil
	}
	if info.Size() < d.eventOffset {
		d.eventOffset = 0
	}
	file, err := os.Open(d.eventsPath)
	if err != nil {
		return nil
	}
	defer file.Close()
	if _, err := file.Seek(d.eventOffset, 0); err != nil {
		return nil
	}
	reader := bufio.NewReader(file)
	out := make([]api.Event, 0, 8)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			// A writer can still be appending the final JSONL record. Resume
			// at its beginning once a newline commits the complete event.
			break
		}
		d.eventOffset += int64(len(line))
		var evt api.Event
		if json.Unmarshal(line, &evt) == nil {
			out = append(out, evt)
		}
	}
	return out
}

func (d *dashboard) applyEvents(events []api.Event) {
	if len(events) == 0 {
		return
	}
	for _, evt := range events {
		switch evt.Type {
		case api.EventWatchCycleStart:
			d.setStatus(fmt.Sprintf("[yellow]watch: files=%s affected=%s", strings.Join(evt.Files, ","), strings.Join(evt.AffectedTasks, ",")))
		case api.EventWatchCycleDone:
			if evt.Success != nil && *evt.Success {
				d.setStatus(fmt.Sprintf("[green]watch complete: files=%s", strings.Join(evt.Files, ",")))
			} else {
				d.setStatus(fmt.Sprintf("[red]watch failed: files=%s", strings.Join(evt.Files, ",")))
			}
		case api.EventRunStarted:
			d.setStatus(fmt.Sprintf("[yellow]run started: %s", evt.Target))
		case api.EventRunFinished:
			if evt.Success != nil && *evt.Success {
				d.setStatus(fmt.Sprintf("[green]run finished: %s", evt.Target))
			} else {
				d.setStatus(fmt.Sprintf("[red]run failed: %s", evt.Error))
			}
		case api.EventTaskState:
			if evt.Task != "" && (evt.State == api.StateMigrationNeeded || looksLikeMigrationNeededStatus(evt.Error)) {
				d.setStatus(fmt.Sprintf("[yellow]%s needs a migration: %s", evt.Task, evt.Error))
			} else if evt.State == api.StateFailed && evt.Task != "" {
				d.setStatus(fmt.Sprintf("[red]%s failed: %s", evt.Task, evt.Error))
			}
		case api.EventInteractionReq:
			d.openPrompt(evt)
		case api.EventInteractionAck, api.EventInteractionStop:
			if evt.PromptID == d.activePromptID {
				d.closePrompt()
			}
		}
	}
}

func (d *dashboard) openPrompt(evt api.Event) {
	if evt.PromptID == "" || d.activePromptID != "" {
		return
	}
	d.activePromptID = evt.PromptID
	d.activeInput = true
	d.renderFooter()
	switch evt.PromptKind {
	case string(process.PromptSelect):
		choices := tview.NewList().ShowSecondaryText(false)
		for index, label := range evt.PromptChoices {
			choices.AddItem(tview.Escape(label), "", 0, func() {
				d.answerPrompt(evt, api.PromptAnswer{Choice: &index})
			})
		}
		choices.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
			if event.Key() == tcell.KeyEscape {
				d.answerPrompt(evt, api.PromptAnswer{Cancel: true})
				return nil
			}
			return event
		})
		question := tview.NewTextView().SetDynamicColors(false).SetText(evt.Prompt)
		panel := tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(question, 3, 0, false).
			AddItem(choices, 0, 1, true)
		panel.SetBorder(true).SetTitle(" Choose an option · ↑/↓ Enter · Esc cancels ")
		d.pages.AddPage("prompt", wideCentered(panel, min(len(evt.PromptChoices)+5, 24)), true, true)
		d.app.SetFocus(choices)
	case string(process.PromptConfirm):
		modal := tview.NewModal().
			SetText(tview.Escape(evt.Prompt)).
			AddButtons([]string{"Yes", "No"}).
			SetDoneFunc(func(_ int, label string) {
				answer := label == "Yes"
				if err := instance.RespondPrompt(context.Background(), d.root, d.instanceID, api.PromptAnswer{
					RunID: evt.RunID, Task: evt.Task, AttemptID: evt.AttemptID, PromptID: evt.PromptID, Confirm: &answer,
				}); err != nil {
					d.setStatus(fmt.Sprintf("[red]failed to answer prompt: %v", err))
					return
				}
				d.setStatus(fmt.Sprintf("[yellow]answered %s prompt", evt.Task))
				d.closePrompt()
			})
		modal.SetFocus(1)
		d.pages.AddPage("prompt", modal, true, true)
		d.app.SetFocus(modal)
	default:
		var input *tview.InputField
		input = tview.NewInputField().
			SetLabel(evt.Prompt + " ").
			SetDoneFunc(func(key tcell.Key) {
				if key == tcell.KeyEscape {
					d.answerPrompt(evt, api.PromptAnswer{Cancel: true})
					return
				}
				if key != tcell.KeyEnter {
					return
				}
				value := input.GetText()
				if err := instance.RespondPrompt(context.Background(), d.root, d.instanceID, api.PromptAnswer{
					RunID: evt.RunID, Task: evt.Task, AttemptID: evt.AttemptID, PromptID: evt.PromptID, Text: &value,
				}); err != nil {
					d.setStatus(fmt.Sprintf("[red]failed to answer prompt: %v", err))
					return
				}
				d.setStatus(fmt.Sprintf("[yellow]answered %s prompt", evt.Task))
				d.closePrompt()
			})
		if evt.PromptSecret {
			input.SetMaskCharacter('•')
		}
		frame := tview.NewFrame(input).
			SetBorders(1, 1, 1, 1, 1, 1).
			AddText("Interactive Prompt", true, tview.AlignCenter, tcell.ColorWhite)
		d.pages.AddPage("prompt", centered(frame, 80, 7), true, true)
		d.app.SetFocus(input)
	}
}

func (d *dashboard) answerPrompt(evt api.Event, answer api.PromptAnswer) {
	answer.RunID, answer.Task, answer.AttemptID, answer.PromptID = evt.RunID, evt.Task, evt.AttemptID, evt.PromptID
	if err := instance.RespondPrompt(context.Background(), d.root, d.instanceID, answer); err != nil {
		d.setStatus(fmt.Sprintf("[red]failed to answer prompt: %v", err))
		return
	}
	d.setStatus(fmt.Sprintf("[yellow]answered %s prompt", evt.Task))
	d.closePrompt()
}

func (d *dashboard) reconcilePrompts(snap snapshot) {
	if snap.state == nil || snap.state.RunID == "" {
		return
	}
	var first *api.Prompt
	for i := range snap.prompts {
		prompt := &snap.prompts[i]
		if prompt.State != api.PromptPending {
			continue
		}
		if prompt.ID == d.activePromptID {
			return
		}
		if first == nil {
			first = prompt
		}
	}
	if d.activePromptID != "" {
		d.closePrompt()
	}
	if first == nil || d.activeInput {
		return
	}
	// Events are advisory. Persisted pending metadata restores prompts after
	// reconnect and queues parallel requests without replacing an open dialog.
	d.openPrompt(api.Event{
		RunID: first.RunID, Task: first.Task, AttemptID: first.AttemptID,
		PromptID: first.ID, PromptKind: first.Kind, Prompt: first.Message, PromptSecret: first.Secret, PromptChoices: first.Choices,
	})
}

func (d *dashboard) closePrompt() {
	d.activePromptID = ""
	d.activeInput = false
	d.pages.RemovePage("prompt")
	d.app.SetFocus(d.tasks)
	d.updateFocusTreatment()
	d.renderFooter()
}

func centered(p tview.Primitive, width, height int) tview.Primitive {
	return tview.NewFlex().
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(nil, 0, 1, false).
			AddItem(p, height, 1, true).
			AddItem(nil, 0, 1, false), width, 1, true).
		AddItem(nil, 0, 1, false)
}

func wideCentered(p tview.Primitive, height int) tview.Primitive {
	// One-cell horizontal margins let the retarget list use the available
	// terminal width, while the bounded height keeps long target sets scrollable.
	return tview.NewFlex().
		AddItem(nil, 1, 0, false).
		AddItem(tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(nil, 0, 1, false).
			AddItem(p, height, 0, true).
			AddItem(nil, 0, 1, false), 0, 1, true).
		AddItem(nil, 1, 0, false)
}

func renderLogPanel(snap snapshot, selectedName string) []string {
	if snap.logTitle == databasePanelTitle {
		return renderDatabasePanel(snap)
	}
	lines := []string{}
	if snap.logTitle == daemonLogTitle {
		lines = append(lines, "selected: daemon")
	} else if node := findSelectedNode(snap.nodes, selectedName); node != nil {
		lines = append(lines, fmt.Sprintf("selected: %s    kind=%s    state=%s", node.Name, node.Kind, node.State))
		if node.PID > 0 {
			lines = append(lines, fmt.Sprintf("pid=%d generation=%d attempt=%d", node.PID, node.Generation, node.Attempt))
		}
		if node.Debug != nil {
			lines = append(lines, fmt.Sprintf("debug=%s://%s:%d port=%s package=%s", node.Debug.Protocol, node.Debug.Host, node.Debug.Port, node.Debug.PortName, node.Debug.Package))
		}
		if node.LastRunKey != "" {
			lines = append(lines, fmt.Sprintf("key=%s", node.LastRunKey))
		}
		if node.LastError != "" {
			lines = append(lines, fmt.Sprintf("error=%s", node.LastError))
		}
		for _, excerpt := range node.FailureExcerpts {
			lines = append(lines, fmt.Sprintf("failure context (%s lines %d-%d):", excerpt.Reason, excerpt.StartLine, excerpt.EndLine))
			for _, line := range excerpt.Lines {
				lines = append(lines, renderTaskLogLine(line))
			}
		}
	}
	if snap.logEndLine > 0 {
		retention := fmt.Sprintf("retained log lines %d-%d", snap.logStartLine, snap.logEndLine)
		if snap.logTruncated {
			retention += " (earlier content truncated; task failure excerpts remain available)"
		}
		lines = append(lines, retention)
	}
	lines = append(lines, "")
	if len(snap.logLines) == 0 {
		lines = append(lines, "no log lines yet")
		return lines
	}
	for _, line := range snap.logLines {
		if snap.logTitle == daemonLogTitle {
			lines = append(lines, tview.Escape(line))
		} else {
			lines = append(lines, renderTaskLogLine(line))
		}
	}
	return lines
}

func renderTaskLogLine(line string) string {
	// Keep the error marker in retained evidence, but use color in the log pane.
	// Escape child markup so it cannot change the chosen color or later lines.
	if text, ok := strings.CutPrefix(line, tasklog.ErrorPrefix); ok {
		return "[red]" + tview.Escape(text) + "[-]"
	}
	return "[-]" + tview.Escape(line)
}

func renderDatabasePanel(snap snapshot) []string {
	lines := []string{"selected: database / prisma", ""}
	if snap.instance == nil {
		lines = append(lines, "managed postgres: not configured")
		return lines
	}
	db := snap.instance.DB
	if db.Name == "" && db.ContainerName == "" && db.SnapshotRoot == "" {
		lines = append(lines, "managed postgres: not configured")
		return lines
	}
	lines = append(lines, "managed postgres:")
	flavor := db.Flavor
	if flavor == "" {
		flavor = database.FlavorPostgres
	}
	image := db.Image
	if image == "" {
		image = "auto"
	}
	databaseRuntime := fmt.Sprintf("flavor=%s", flavor)
	if db.PostgresVersion > 0 {
		databaseRuntime += fmt.Sprintf(" postgres=%d", db.PostgresVersion)
	}
	lines = append(lines, fmt.Sprintf("name=%s host=%s port=%d user=%s %s image=%s", db.Name, db.Host, db.Port, db.User, databaseRuntime, image))
	lines = append(lines, fmt.Sprintf("container=%s volume=%s", db.ContainerName, db.VolumeName))
	if db.SnapshotRoot != "" {
		lines = append(lines, fmt.Sprintf("snapshotRoot=%s", db.SnapshotRoot))
	} else {
		lines = append(lines, "snapshotRoot=not configured")
	}
	lines = append(lines, "")
	if snap.prismaCfg.Available {
		lines = append(lines, fmt.Sprintf("prisma config: schema=%s migrations=%s source=%s", snap.prismaCfg.SchemaPath, snap.prismaCfg.MigrationsDir, snap.prismaCfg.Source))
		if snap.prismaDevErr != "" {
			lines = append(lines, "[red]migration folder/state: error[-] "+snap.prismaDevErr)
		} else if snap.prismaDev != nil && snap.prismaDev.NeedsNewMigration {
			lines = append(lines, fmt.Sprintf("[red]migration folder/state: needs new migration[-] reason=%s", snap.prismaDev.Reason))
			if snap.prismaDev.Message != "" {
				lines = append(lines, snap.prismaDev.Message)
			}
			lines = append(lines, "press m to create a migration for the selected task (F4 also works)")
		} else if snap.prismaDev != nil {
			lines = append(lines, formatPrismaDevelopmentStatus(snap.prismaDev))
		}
	} else {
		lines = append(lines, "prisma config: not detected")
	}
	lines = append(lines, "")
	if snap.prismaErr != "" {
		lines = append(lines, "prisma snapshots: error="+snap.prismaErr)
		return lines
	}
	if len(snap.prisma) == 0 {
		lines = append(lines, "prisma snapshots: none")
		return lines
	}
	latest := snap.prisma[0]
	lines = append(lines, fmt.Sprintf("prisma snapshots: %d cached migration-prefix states", len(snap.prisma)))
	lines = append(lines, fmt.Sprintf("latest=%s migrations=%d created=%s", latest.Key, len(latest.MigrationNames), formatSnapshotTime(latest.CreatedAt)))
	lines = append(lines, "")
	lines = append(lines, "recent prisma snapshots:")
	for _, item := range snap.prisma {
		lines = append(lines, fmt.Sprintf("%s  migrations=%d  latest=%s", item.Key, len(item.MigrationNames), latestMigrationName(item.MigrationNames)))
		lines = append(lines, "  "+formatMigrationNames(item.MigrationNames))
	}
	return lines
}

func formatPrismaDevelopmentStatus(status *database.PrismaDevelopmentStatus) string {
	if status == nil || status.State == nil {
		return "migration folder/state: unknown"
	}
	migrationCount := len(status.State.Migrations)
	switch {
	case status.Plan.ExactMatch:
		return fmt.Sprintf("[green]migration folder/state: in sync[-] migrations=%d snapshot=%s", migrationCount, status.Plan.SnapshotKey)
	case status.Plan.SnapshotKey != "":
		return fmt.Sprintf("[yellow]migration folder/state: pending apply[-] migrations=%d nearest=%s prefix=%d", migrationCount, status.Plan.SnapshotKey, status.Plan.PrefixLength)
	default:
		return fmt.Sprintf("[yellow]migration folder/state: no compatible snapshot[-] migrations=%d", migrationCount)
	}
}

func loadPrismaSnapshotSummaries(root string, limit int) ([]prismaSnapshotSummary, error) {
	if root == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]prismaSnapshotSummary, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		meta, err := database.LoadPrismaSnapshot(root, entry.Name())
		if err != nil {
			continue
		}
		snapshotKey := meta.Key
		if snapshotKey == "" {
			snapshotKey = entry.Name()
		}
		names := make([]string, 0, len(meta.Migrations))
		for _, migration := range meta.Migrations {
			names = append(names, migration.Name)
		}
		out = append(out, prismaSnapshotSummary{
			Key:             snapshotKey,
			CreatedAt:       meta.CreatedAt,
			SchemaHash:      meta.SchemaHash,
			BaseFingerprint: meta.BaseFingerprint,
			MigrationNames:  names,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].Key > out[j].Key
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func formatSnapshotTime(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func latestMigrationName(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return names[len(names)-1]
}

func formatMigrationNames(names []string) string {
	if len(names) == 0 {
		return "migrations=none"
	}
	if len(names) <= 4 {
		return "migrations=" + strings.Join(names, ",")
	}
	return "migrations=" + strings.Join(names[:2], ",") + ",...," + names[len(names)-1]
}

func resolvePrismaConfig(worktree string, inst *api.Instance) (tuiPrismaConfig, error) {
	if _, p, err := resolveRelaunchProject(worktree, inst); err == nil {
		if provider, ok := p.(project.PrismaConfigProvider); ok {
			cfg := normalizePrismaConfig(provider.PrismaConfig())
			if cfg.SchemaPath != "" {
				return tuiPrismaConfig{PrismaConfig: cfg, Source: "adapter", Available: true}, nil
			}
		}
	}
	for _, cfg := range []project.PrismaConfig{
		{SchemaPath: "prisma/schema.prisma", MigrationsDir: "prisma/migrations", CreateOnly: true},
		{SchemaPath: "db/schema.prisma", MigrationsDir: "db/migrations", CreateOnly: true},
	} {
		if _, err := os.Stat(filepath.Join(worktree, cfg.SchemaPath)); err == nil {
			return tuiPrismaConfig{PrismaConfig: normalizePrismaConfig(cfg), Source: "detected", Available: true}, nil
		}
	}
	return tuiPrismaConfig{}, nil
}

func normalizePrismaConfig(cfg project.PrismaConfig) project.PrismaConfig {
	cfg.SchemaPath = filepath.ToSlash(strings.TrimSpace(cfg.SchemaPath))
	cfg.MigrationsDir = filepath.ToSlash(strings.TrimSpace(cfg.MigrationsDir))
	if cfg.SchemaPath != "" && cfg.MigrationsDir == "" {
		cfg.MigrationsDir = filepath.ToSlash(filepath.Join(filepath.Dir(cfg.SchemaPath), "migrations"))
	}
	if cfg.Command.Name == "" {
		cfg.CreateOnly = true
	}
	return cfg
}

func generateMigrationFromTUI(root, actionID, name string, progressFns ...func(string)) error {
	progress := firstTUIProgress(progressFns)
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("migration name is required")
	}
	reportTUIProgress(progress, "connecting to daemon...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	_, err := callDaemonForTUI(ctx, root, daemon.Request{
		Action:       daemon.ActionRunAction,
		Headless:     api.HeadlessWait,
		TimeoutMs:    (10 * time.Minute).Milliseconds(),
		ActionKind:   database.ActionMigrationCreate,
		ActionID:     actionID,
		StreamEvents: true,
		Inputs: map[string]string{
			"name": name,
		},
	}, func(evt api.Event) {
		reportDaemonEventForTUI(evt, progress)
	})
	return err
}

func reportDaemonEventForTUI(evt api.Event, progress func(string)) {
	switch evt.Type {
	case api.EventLogLine:
		if evt.Task == "daemon" && evt.Line != "" {
			reportTUIProgress(progress, "%s", compactTUIStatus(evt.Line, 120))
			return
		}
		if evt.Task != "" && evt.Line != "" {
			reportTUIProgress(progress, "%s %s: %s", evt.Task, evt.Stream, compactTUIStatus(evt.Line, 120))
		}
	case api.EventRunStarted:
		reportTUIProgress(progress, "run started: %s", evt.Target)
	case api.EventRunFinished:
		if evt.Success != nil && *evt.Success {
			reportTUIProgress(progress, "run finished: %s", evt.Target)
		} else if evt.Error != "" {
			reportTUIProgress(progress, "run failed: %s", compactTUIStatus(evt.Error, 120))
		}
	case api.EventTaskState:
		if evt.Task != "" && evt.State != "" {
			reportTUIProgress(progress, "%s: %s", evt.Task, evt.State)
		}
	}
}

func firstTUIProgress(progressFns []func(string)) func(string) {
	for _, progress := range progressFns {
		if progress != nil {
			return progress
		}
	}
	return nil
}

func reportTUIProgress(progress func(string), format string, args ...any) {
	if progress == nil {
		return
	}
	progress(fmt.Sprintf(format, args...))
}

func compactTUIStatus(text string, maxLen int) string {
	text = strings.NewReplacer("[", "(", "]", ")").Replace(strings.Join(strings.Fields(text), " "))
	if maxLen <= 0 || len(text) <= maxLen {
		return text
	}
	if maxLen <= 3 {
		return text[:maxLen]
	}
	return text[:maxLen-3] + "..."
}

func looksLikeMigrationNeededStatus(text string) bool {
	text = strings.ToLower(strings.TrimSpace(text))
	return strings.Contains(text, "generate one with generateprismamigration") ||
		strings.Contains(text, "generate a migration") ||
		strings.Contains(text, "needs new migration") ||
		strings.Contains(text, "migration_needed")
}

func findSelectedNode(nodes []api.NodeStatus, selectedName string) *api.NodeStatus {
	if len(nodes) == 0 {
		return nil
	}
	if selectedName == "" {
		return &nodes[0]
	}
	for i := range nodes {
		if nodes[i].Name == selectedName {
			return &nodes[i]
		}
	}
	return &nodes[0]
}

func resolveInstance(worktreeFlag, instanceID string) (string, string, error) {
	if instanceID != "" {
		items, err := instance.List()
		if err != nil {
			return "", "", err
		}
		for _, item := range items {
			if item.ID == instanceID {
				return item.Worktree, item.ID, nil
			}
		}
		return "", "", fmt.Errorf("unknown instance %q", instanceID)
	}
	worktree, err := resolveWorktree(worktreeFlag)
	if err != nil {
		return "", "", err
	}
	id, real, err := instance.IDForWorktree(worktree)
	if err != nil {
		return "", "", err
	}
	return real, id, nil
}

func resolveWorktree(flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Abs(flagValue)
	}
	return os.Getwd()
}

func readLastLines(path string, limit int) ([]string, error) {
	info, err := readLastLinesInfo(path, limit)
	return info.lines, err
}

type logTailInfo struct {
	lines     []string
	startLine int
	endLine   int
	truncated bool
}

func readLastLinesInfo(path string, limit int) (logTailInfo, error) {
	if path == "" {
		return logTailInfo{}, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return logTailInfo{}, err
	}
	defer file.Close()
	if limit <= 0 {
		return logTailInfo{}, nil
	}
	// Stream the file through a fixed-size reader and a fixed-count ring. The
	// full scan supplies exact retained line numbers without ever loading a
	// large task log (or one pathological line) into memory.
	reader := bufio.NewReaderSize(file, 64*1024)
	ring := make([]string, 0, limit)
	total := 0
	for {
		line, readErr := readBoundedTUILogLine(reader, 16*1024)
		if readErr == io.EOF && line == "" {
			break
		}
		if readErr != nil && readErr != io.EOF {
			return logTailInfo{}, readErr
		}
		total++
		if len(ring) == limit {
			copy(ring, ring[1:])
			ring[len(ring)-1] = line
		} else {
			ring = append(ring, line)
		}
		if readErr == io.EOF {
			break
		}
	}
	start := 0
	if len(ring) > 0 {
		start = total - len(ring) + 1
	}
	return logTailInfo{lines: ring, startLine: start, endLine: total, truncated: total > len(ring)}, nil
}

func readBoundedTUILogLine(reader *bufio.Reader, maxBytes int) (string, error) {
	const suffix = "… [line truncated]"
	kept := make([]byte, 0, min(maxBytes, 1024))
	truncated := false
	sawData := false
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(fragment) > 0 {
			sawData = true
			if fragment[len(fragment)-1] == '\n' {
				fragment = fragment[:len(fragment)-1]
			}
			if len(kept) < maxBytes {
				count := min(len(fragment), maxBytes-len(kept))
				kept = append(kept, fragment[:count]...)
				truncated = truncated || count < len(fragment)
			} else if len(fragment) > 0 {
				truncated = true
			}
		}
		switch err {
		case nil:
			text := strings.TrimSuffix(string(kept), "\r")
			if truncated {
				text = truncateTUILogLine(text, maxBytes-len(suffix)) + suffix
			}
			return text, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if !sawData {
				return "", io.EOF
			}
			text := strings.TrimSuffix(string(kept), "\r")
			if truncated {
				text = truncateTUILogLine(text, maxBytes-len(suffix)) + suffix
			}
			return text, io.EOF
		default:
			return "", err
		}
	}
}

func truncateTUILogLine(value string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(value) <= maxBytes {
		return value
	}
	value = value[:maxBytes]
	for value != "" && !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}

func daemonStatus(inst *api.Instance) *api.DaemonStatus {
	if inst == nil || inst.Daemon.PID <= 0 {
		return nil
	}
	return &api.DaemonStatus{
		PID:       inst.Daemon.PID,
		Alive:     instance.ProcessAlive(inst.Daemon.PID),
		StartedAt: inst.Daemon.StartedAt,
		LogPath:   inst.Daemon.LogPath,
	}
}

func instanceURLs(inst *api.Instance) map[string]string {
	if inst == nil {
		return nil
	}
	urls := map[string]string{}
	if port := inst.Ports["backend"]; port > 0 {
		urls["backend"] = fmt.Sprintf("http://localhost:%d", port)
	}
	if port := inst.Ports["frontend"]; port > 0 {
		urls["frontend"] = fmt.Sprintf("http://localhost:%d", port)
	}
	return urls
}

func stringSliceContains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func invalidateAndRerunDownstream(root, instanceID, task string, onTransition func()) error {
	_ = instanceID
	if onTransition != nil {
		onTransition()
	}
	_, err := callDaemonForTUI(context.Background(), root, daemon.Request{Action: daemon.ActionInvalidate, Task: task, Headless: api.HeadlessWait}, nil)
	return err
}

func previewLifecycleForTUI(root string, req daemon.Request) (api.LifecyclePlan, error) {
	req.Preview = true
	resp, err := callDaemonForTUI(context.Background(), root, req, nil)
	if err != nil {
		return api.LifecyclePlan{}, err
	}
	if resp.Lifecycle == nil {
		return api.LifecyclePlan{}, fmt.Errorf("daemon returned no lifecycle plan")
	}
	return resp.Lifecycle.Plan, nil
}

func retargetAndRelaunch(root, instanceID, task string) error {
	_ = instanceID
	_, err := callDaemonForTUI(context.Background(), root, daemon.Request{Action: daemon.ActionRetarget, Target: task, Headless: api.HeadlessWait}, nil)
	return err
}

func resolveRelaunchProject(worktree string, inst *api.Instance) (string, project.Project, error) {
	if inst != nil {
		name := strings.TrimSpace(inst.LastRun.Project)
		if name != "" {
			if p, err := project.Lookup(name); err == nil {
				return name, p, nil
			}
		}
	}
	names := project.Names()
	if len(names) == 1 {
		p, err := project.Lookup(names[0])
		if err != nil {
			return "", nil, err
		}
		return names[0], p, nil
	}
	if strings.TrimSpace(worktree) != "" {
		p, err := project.Detect(worktree)
		if err == nil {
			return p.Name(), p, nil
		}
	}
	if inst != nil && strings.TrimSpace(inst.LastRun.Project) != "" {
		return "", nil, fmt.Errorf("instance recorded project %q is no longer registered", inst.LastRun.Project)
	}
	return "", nil, fmt.Errorf("unable to resolve project for relaunch")
}

func stateBadge(state api.NodeState) string {
	switch state {
	case api.StatePending:
		return "WAIT"
	case api.StateStarting:
		return "START"
	case api.StateReady:
		return "READY"
	case api.StateRunning:
		return "RUN"
	case api.StateRestarting:
		return "RSTR"
	case api.StateDirty:
		return "DIRTY"
	case api.StateCached:
		return "CACHE"
	case api.StateDone:
		return "DONE"
	case api.StateFailed:
		return "FAIL"
	case api.StateMigrationNeeded:
		return "MIGR"
	case api.StateCanceled:
		return "CANC"
	case api.StateStopped:
		return "STOP"
	case api.StateBlocked:
		return "BLOCK"
	case api.StateDegraded:
		return "DEGR"
	case api.StateSkipped:
		return "SKIP"
	default:
		return string(state)
	}
}

func stateColor(state api.NodeState) tcell.Color {
	switch state {
	case api.StateRunning, api.StateReady:
		return tcell.ColorLightGreen
	case api.StateStarting, api.StateRestarting:
		return tcell.ColorLightCyan
	case api.StatePending, api.StateDirty:
		return tcell.ColorYellow
	case api.StateCached:
		return tcell.ColorLightBlue
	case api.StateDone:
		return tcell.ColorWhite
	case api.StateFailed, api.StateDegraded, api.StateBlocked:
		return tcell.ColorIndianRed
	case api.StateMigrationNeeded:
		return tcell.ColorLightYellow
	case api.StateCanceled:
		return tcell.ColorOrange
	case api.StateStopped:
		return tcell.ColorGray
	case api.StateSkipped:
		return tcell.ColorDarkGray
	default:
		return tcell.ColorWhite
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
