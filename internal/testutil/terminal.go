package testutil

import (
	"context"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/charmbracelet/x/xpty"
)

type Terminal struct {
	pty  xpty.Pty
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func StartTerminal(t *testing.T, ctx context.Context, binary, root, log string, env map[string]string) *Terminal {
	t.Helper()
	pty, err := xpty.NewPty(120, 30)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(log)
	if err != nil {
		_ = pty.Close()
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = root
	cmd.Env = os.Environ()
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	// A full-screen TUI needs a controlling terminal, as provided by a shell.
	// Merely connecting its stdin/stdout to a PTY does not supply /dev/tty.
	prepareTerminal(cmd)
	if err := pty.Start(cmd); err != nil {
		_ = pty.Close()
		_ = out.Close()
		t.Fatal(err)
	}
	if unix, ok := pty.(*xpty.UnixPty); ok {
		_ = unix.Slave().Close()
	}
	terminal := &Terminal{pty: pty, cmd: cmd, done: make(chan struct{})}
	readDone := make(chan struct{})
	go func() {
		// A Unix PTY ends with EIO after the child closes its slave.
		_, _ = io.Copy(out, pty)
		close(readDone)
	}()
	go func() {
		terminal.err = xpty.WaitProcess(ctx, cmd)
		if _, unix := pty.(*xpty.UnixPty); !unix {
			_ = pty.Close()
		}
		<-readDone
		_ = pty.Close()
		_ = out.Close()
		close(terminal.done)
	}()
	return terminal
}

func (p *Terminal) WriteString(keys string) error {
	_, err := io.WriteString(p.pty, keys)
	return err
}

func (p *Terminal) Alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *Terminal) Wait() error {
	<-p.done
	return p.err
}

func (p *Terminal) Stop(t *testing.T) {
	t.Helper()
	if p.Alive() {
		_ = p.cmd.Process.Kill()
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Error("terminal process/output did not join")
	}
}
