package tui

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gdamore/tcell/v2"

	"github.com/benjaco/devflow/pkg/daemon"
)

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
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Exercise the pinned upstream decoder and its real timer under a
			// virtual clock, without reimplementing its escape state machine.
			var decoded []tcell.Event
			synctest.Test(t, func(t *testing.T) {
				events := make(chan tcell.Event, 128)
				input := tcell.NewInputProcessor(events)
				for _, fragment := range tc.fragments {
					input.ScanUTF8([]byte(fragment))
					time.Sleep(100 * time.Millisecond)
				}
				for len(events) > 0 {
					decoded = append(decoded, <-events)
				}
			})
			escapes := 0
			for _, event := range decoded {
				if key, ok := event.(*tcell.EventKey); ok && key.Key() == tcell.KeyEsc {
					escapes++
				}
			}
			if (escapes > 0) != tc.wantEsc {
				t.Fatalf("upstream decoder emitted %d Escapes; want any=%t", escapes, tc.wantEsc)
			}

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
			stopDaemonForTUI = func(_ context.Context, _ *daemon.Client, req daemon.Request) error {
				if req.Action == daemon.ActionStop && req.All {
					stops.Add(1)
				}
				return nil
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
			for _, event := range decoded {
				d.app.QueueEvent(event)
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
				t.Fatal("Escape finalized the terminal or stopped the environment")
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
	}
}
