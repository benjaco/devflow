package tui

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/benjaco/devflow/pkg/api"
	"github.com/benjaco/devflow/pkg/daemon"
)

func TestApplicationPromptKeepsPastedTextOutOfShortcuts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := prepareRunningDashboard(t)
		screen := newObservedSimulationScreen(80, 24)
		d.app.SetScreen(screen)
		d.openPrompt(api.Event{PromptID: "test", PromptKind: "text", PromptSecret: true})
		go func() { _ = runTUIApplication(d.app) }()
		t.Cleanup(d.app.Stop)
		screen.waitForFrame(t)

		d.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone))
		d.app.QueueEvent(tcell.NewEventPaste(true))
		d.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, 'r', tcell.ModNone))
		d.app.QueueEvent(tcell.NewEventKey(tcell.KeyCtrlC, 0, tcell.ModCtrl))
		d.app.QueueEvent(tcell.NewEventPaste(false))
		synctest.Wait()
		if screen.finalized.Load() || !d.activeInput {
			t.Fatal("pasted shortcut closed the prompt or dashboard")
		}
		if field, ok := d.app.GetFocus().(*tview.InputField); !ok || field.GetText() != "qr" {
			t.Fatal("typed and pasted text did not reach the input field")
		}
	})
}

func TestApplicationEscapeDoesNotStopOwnedEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fragments []string
		wantEsc   bool
	}{
		{"bare_escape", []string{"\x1b"}, true},
		{"delayed_focus_prefix", []string{"\x1b", "[I"}, true},
		{"delayed_ss3_prefix", []string{"\x1b", "OP"}, true},
		{"delayed_csi_body", []string{"\x1b[", "I"}, false},
		{"delayed_ss3_body", []string{"\x1bO", "P"}, false},
		{"win32_escape_report", []string{"\x1b[27;1;27;1;0;1_"}, true},
		{"fragmented_win32_report", []string{"\x1b[27;1;", "27;1;0;1_"}, true},
		{"delayed_win32_prefix", []string{"\x1b", "[27;1;27;1;0;1_"}, true},
		{"nested_win32_escape", []string{"\x1b[0;0;27;1;0;1_"}, true},
		{"alt_q", []string{"\x1bq"}, false},
		{"win32_alt_q", []string{"\x1b[81;16;113;", "1;2;1_"}, false},
		{"nested_win32_alt_q", []string{"\x1b[0;0;27;1;0;1_\x1b[0;0;113;1;0;1_"}, false},
		{"pasted_q", []string{"\x1b[200~", "q", "\x1b[201~"}, false},
		{"pasted_ctrl_c", []string{"\x1b[200~\x03\x1b[201~"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := prepareRunningDashboard(t)
				screen := newObservedSimulationScreen(80, 24)
				d.app.SetScreen(screen)
				continued := make(chan struct{}, 1)
				capture := d.app.GetInputCapture()
				d.app.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
					if event.Key() == tcell.KeyF12 {
						continued <- struct{}{}
						return nil
					}
					return capture(event)
				})
				var stops atomic.Int32
				previousStop := stopDaemonForTUI
				stopDaemonForTUI = func(*daemon.Client, context.Context, string) (bool, error) {
					stops.Add(1)
					return true, nil
				}
				t.Cleanup(func() { stopDaemonForTUI = previousStop })
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = runTUIApplication(d.app)
					_ = maybeStopDaemonForTUI(nil, true, nil)
				}()
				t.Cleanup(func() {
					d.app.Stop()
					select {
					case <-done:
					case <-time.After(3 * time.Second):
						t.Error("dashboard did not stop during cleanup")
					}
				})
				screen.waitForFrame(t)
				events := make(chan tcell.Event, 128)
				input := tcell.NewInputProcessor(events)
				// Let the dashboard and upstream decoder idle past the reported
				// interval on the same virtual clock as the decoder's ESC timer.
				time.Sleep(5 * time.Minute)
				if stops.Load() != 0 || screen.finalized.Load() {
					t.Fatal("dashboard stopped while idle before input")
				}
				for _, fragment := range tc.fragments {
					input.ScanUTF8([]byte(fragment))
					time.Sleep(100 * time.Millisecond)
				}
				escapes := 0
				for len(events) > 0 {
					event := <-events
					if key, ok := event.(*tcell.EventKey); ok && key.Key() == tcell.KeyEsc {
						escapes++
					}
					d.app.QueueEvent(event)
				}
				if (escapes > 0) != tc.wantEsc {
					t.Fatalf("upstream decoder emitted %d Escapes; want any=%t", escapes, tc.wantEsc)
				}

				// Input events share a FIFO. This marker proves every decoded event
				// was handled, including any late sequence suffix, without quitting.
				d.app.QueueEvent(tcell.NewEventKey(tcell.KeyF12, 0, tcell.ModNone))
				select {
				case <-continued:
				case <-done:
					t.Fatal("decoded terminal input exited the dashboard and reached owned cleanup")
				case <-time.After(3 * time.Second):
					t.Fatal("dashboard stopped handling input")
				}
				if stops.Load() != 0 || screen.finalized.Load() {
					t.Fatal("decoded input finalized the terminal or stopped the environment")
				}
				// Repeated Escape must not arm a later shutdown either.
				screen.postKey(t, tcell.KeyEsc, 0)
				screen.postKey(t, tcell.KeyEsc, 0)
				d.app.QueueEvent(tcell.NewEventKey(tcell.KeyEsc, 0, tcell.ModAlt))
				d.app.QueueEvent(tcell.NewEventKey(tcell.KeyF12, 0, tcell.ModNone))
				select {
				case <-continued:
				case <-done:
					t.Fatal("modified Escape exited the dashboard")
				case <-time.After(3 * time.Second):
					t.Fatal("modified Escape blocked input")
				}
				if stops.Load() != 0 || screen.finalized.Load() {
					t.Fatal("repeated or modified Escape triggered cleanup")
				}
				d.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, 'q', tcell.ModNone))
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("explicit quit did not stop the dashboard")
				}
				if stops.Load() != 1 || !screen.finalized.Load() {
					t.Fatal("explicit quit did not finalize the terminal and clean up once")
				}
			})
		})
	}
}
