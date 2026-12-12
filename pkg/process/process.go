package process

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/benjaco/devflow/internal/shutdown"
	"github.com/benjaco/devflow/internal/tasklog"
)

type PromptKind string

const (
	PromptConfirm PromptKind = "confirm"
	PromptText    PromptKind = "text"
	PromptSelect  PromptKind = "select"
)

type PromptSpec struct {
	Pattern  string
	Patterns []string
	Prompt   string
	Kind     PromptKind
	Repeat   bool
	Secret   bool
}

type PromptRequest struct {
	Prompt  string
	Kind    PromptKind
	Secret  bool
	Choices []string
}

// PromptMatch describes a rendered question and translates an explicit answer
// into the child's input protocol. Input returns exact bytes, without an added newline.
type PromptMatch struct {
	Request PromptRequest
	Input   func(PromptResponse) (string, error)
}

// PromptParser recognizes tool-specific questions in bounded, settled output.
// It must return nil for incomplete output and completed prompt redraws.
type PromptParser func(string) *PromptMatch

type PromptResponse struct {
	Value string
}

type CommandSpec struct {
	Name        string
	Args        []string
	Dir         string
	Env         map[string]string
	LogPath     string
	AppendLog   bool
	OnLine      func(stream, line string)
	Grace       time.Duration
	ReadyWait   time.Duration
	Interactive bool
	// Terminal gives a prompting child its own terminal; output streams are merged.
	Terminal    bool
	Prompts     []PromptSpec
	OnPrompt    func(PromptRequest) (PromptResponse, error)
	ParsePrompt PromptParser

	// GracefulStop replaces the initial termination signal with a protocol-specific
	// shutdown request. It must honor its context; request and exit share Grace.
	// Failure or expiry still escalates to an OS process-tree kill.
	GracefulStop func(context.Context) error
}

type Result struct {
	ExitCode int
}

const MaxOutputLineBytes = 4 << 20

type Handle struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan struct{}
	grace time.Duration
	mu    sync.Mutex
	err   error

	stopOnce      sync.Once
	stopRequested bool
	gracefulStop  func(context.Context) error
}

func NowRFC3339Nano() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func Run(ctx context.Context, spec CommandSpec) (Result, error) {
	if spec.Interactive || spec.Terminal {
		return runInteractive(ctx, spec)
	}
	cmd := CommandContext(ctx, spec.Name, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = mergeEnv(spec.Env)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return Result{}, err
	}
	writer, closeWriter, err := logWriter(spec.LogPath, spec.AppendLog)
	if err != nil {
		return Result{}, err
	}
	defer closeWriter()

	if err := cmd.Start(); err != nil {
		return Result{}, err
	}

	var wg sync.WaitGroup
	var scanErrs [2]error
	wg.Add(2)
	go func() {
		defer wg.Done()
		scanErrs[0] = scanStream(stdout, "stdout", writer, spec.OnLine)
	}()
	go func() {
		defer wg.Done()
		scanErrs[1] = scanStream(stderr, "stderr", writer, spec.OnLine)
	}()

	wg.Wait()
	waitErr := cmd.Wait()
	streamErr := errors.Join(scanErrs[0], scanErrs[1])
	err = waitErr
	if err != nil {
		if ctx.Err() != nil {
			return Result{ExitCode: -1}, ctx.Err()
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			return Result{ExitCode: exitErr.ExitCode()}, errors.Join(fmt.Errorf("%s exited with code %d", spec.Name, exitErr.ExitCode()), streamErr)
		}
		return Result{}, errors.Join(err, streamErr)
	}
	if streamErr != nil {
		return Result{}, streamErr
	}
	return Result{}, nil
}

func Start(ctx context.Context, spec CommandSpec) (*Handle, error) {
	if spec.Interactive || spec.Terminal {
		return startInteractive(ctx, spec)
	}
	cmd := exec.Command(spec.Name, spec.Args...)
	prepareCmd(cmd)
	cmd.Dir = spec.Dir
	cmd.Env = mergeEnv(spec.Env)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	writer, closeWriter, err := logWriter(spec.LogPath, spec.AppendLog)
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = closeWriter()
		return nil, err
	}

	waitCh := make(chan error, 1)
	var wg sync.WaitGroup
	var scanErrs [2]error
	wg.Add(2)
	go func() {
		defer wg.Done()
		scanErrs[0] = scanStream(stdout, "stdout", writer, spec.OnLine)
	}()
	go func() {
		defer wg.Done()
		scanErrs[1] = scanStream(stderr, "stderr", writer, spec.OnLine)
	}()

	handle := &Handle{
		cmd:          cmd,
		done:         make(chan struct{}),
		grace:        defaultGrace(spec.Grace),
		gracefulStop: spec.GracefulStop,
	}
	go func() {
		wg.Wait()
		// A service can close both pipes long before Stop signals it.
		waitErr := cmd.Wait()
		waitErr = normalizeStopError(handle.stopRequestedValue(), waitErr)
		err := errors.Join(waitErr, scanErrs[0], scanErrs[1])
		_ = closeWriter()
		waitCh <- err
		close(waitCh)
	}()

	go func() {
		err := <-waitCh
		handle.setWaitError(err)
	}()
	go func() {
		select {
		case <-ctx.Done():
			_ = handle.Stop()
		case <-handle.done:
		}
	}()

	return handle, nil
}

func (h *Handle) PID() int {
	if h == nil || h.cmd == nil || h.cmd.Process == nil {
		return 0
	}
	return h.cmd.Process.Pid
}

func (h *Handle) Alive() bool {
	if h == nil || h.cmd == nil || h.cmd.Process == nil {
		return false
	}
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

func (h *Handle) Wait() error {
	if h == nil {
		return nil
	}
	<-h.done
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}

func (h *Handle) Stop() error {
	if h == nil || h.cmd == nil {
		return nil
	}
	// The process context watcher and the engine cleanup path can call Stop at
	// the same time. sync.Once blocks later callers until the first caller has
	// completed the bounded terminate/kill wait, so engine shutdown cannot
	// report completion while another goroutine is still reaping the service.
	h.stopOnce.Do(func() {
		if !h.Alive() {
			return
		}
		h.mu.Lock()
		h.stopRequested = true
		h.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), h.grace)
		defer cancel()
		var err error
		if h.gracefulStop != nil {
			err = h.gracefulStop(ctx)
		} else {
			err = terminateCmd(h.cmd)
		}
		if err == nil {
			select {
			case <-h.done:
				return
			case <-ctx.Done():
			}
		}
		_ = killCmd(h.cmd)
		h.waitForStop(shutdown.KillWait)
	})
	return nil
}

func (h *Handle) waitForStop(timeout time.Duration) bool {
	if timeout <= 0 {
		select {
		case <-h.done:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-h.done:
		return true
	case <-timer.C:
		return false
	}
}

func (h *Handle) WriteString(value string) error {
	if h == nil || h.stdin == nil {
		return errors.New("process is not interactive")
	}
	_, err := io.WriteString(h.stdin, value)
	return err
}

func scanStream(input io.Reader, stream string, writer io.Writer, onLine func(string, string)) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64*1024), MaxOutputLineBytes)
	for scanner.Scan() {
		line := scanner.Text()
		if onLine != nil {
			onLine(stream, line)
		}
		if writer != nil {
			_, _ = io.WriteString(writer, tasklog.FormatLine(stream, line)+"\n")
		}
	}
	if err := scanner.Err(); err != nil {
		// Scanner stops consuming after an oversized token. Drain the pipe so a
		// verbose child cannot block forever while its parent waits for exit.
		_, _ = io.Copy(io.Discard, input)
		return fmt.Errorf("scan %s output: %w", stream, err)
	}
	return nil
}

func runInteractive(ctx context.Context, spec CommandSpec) (Result, error) {
	handle, err := startInteractive(ctx, spec)
	if err != nil {
		return Result{}, err
	}
	err = handle.Wait()
	// Stopping the owned process can normalize its exit; cancellation still failed the run.
	if ctx.Err() != nil {
		return Result{ExitCode: -1}, ctx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return Result{ExitCode: exitErr.ExitCode()}, fmt.Errorf("%s exited with code %d: %w", spec.Name, exitErr.ExitCode(), err)
		}
		return Result{}, err
	}
	return Result{}, nil
}

func startInteractive(ctx context.Context, spec CommandSpec) (*Handle, error) {
	if spec.Terminal {
		return startTerminal(ctx, spec)
	}
	cmd := exec.Command(spec.Name, spec.Args...)
	prepareCmd(cmd)
	cmd.Dir = spec.Dir
	cmd.Env = mergeEnv(spec.Env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	writer, closeWriter, err := logWriter(spec.LogPath, spec.AppendLog)
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = closeWriter()
		return nil, err
	}

	waitCh := make(chan error, 1)
	var readWG sync.WaitGroup
	reader := &interactiveReader{
		stdin:       stdin,
		writer:      writer,
		onLine:      spec.OnLine,
		onPrompt:    spec.OnPrompt,
		prompts:     spec.Prompts,
		parsePrompt: spec.ParsePrompt,
		failed:      make(chan struct{}),
	}
	readWG.Add(2)
	go func() {
		defer readWG.Done()
		reader.read(stdout, "stdout")
	}()
	go func() {
		defer readWG.Done()
		reader.read(stderr, "stderr")
	}()

	handle := &Handle{
		cmd:          cmd,
		stdin:        stdin,
		done:         make(chan struct{}),
		grace:        defaultGrace(spec.Grace),
		gracefulStop: spec.GracefulStop,
	}
	go func() {
		readWG.Wait()
		reader.finish()
		// Another command or callback may append to this attempt next. Close
		// the retained line only after both readers finish, without a live event.
		if reader.logPartial {
			reader.writeLogChunk(reader.logStream, "\n")
		}
		err := cmd.Wait()
		_ = stdin.Close()
		_ = closeWriter()
		waitCh <- combineInteractiveErrors(normalizeStopError(handle.stopRequestedValue(), err), reader.err())
		close(waitCh)
	}()

	go func() {
		err := <-waitCh
		handle.setWaitError(err)
	}()
	go func() {
		select {
		case <-ctx.Done():
		case <-reader.failed:
			// Stop outside the reader: Stop waits for pipe readers to finish.
		case <-handle.done:
			return
		}
		_ = handle.Stop()
	}()

	return handle, nil
}

type interactiveReader struct {
	stdin            io.Writer
	writer           io.Writer
	onLine           func(string, string)
	onPrompt         func(PromptRequest) (PromptResponse, error)
	prompts          []PromptSpec
	parsePrompt      PromptParser
	promptTimer      *time.Timer
	finished         bool
	promptGeneration uint64
	promptIndex      int
	failed           chan struct{}
	outputSuppressed bool
	lineBuffers      [2]string
	logStream        string
	logPartial       bool
	recentBuf        string
	mu               sync.Mutex
	errMu            sync.Mutex
	readErr          error
}

func (r *interactiveReader) read(input io.Reader, stream string) {
	buf := make([]byte, 1024)
	for {
		n, err := input.Read(buf)
		if n > 0 {
			chunk := string(buf[:n])
			r.consumeChunk(stream, chunk)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				r.setErr(err)
			}
			return
		}
	}
}

func (r *interactiveReader) consumeChunk(stream, chunk string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recentBuf += chunk
	if len(r.recentBuf) > 64<<10 {
		r.recentBuf = r.recentBuf[len(r.recentBuf)-(64<<10):]
	}
	if !r.outputSuppressed {
		r.writeLogChunk(stream, chunk)
		// A partial stdout prompt must not become part of a later stderr event.
		streamIndex := 0
		if stream == "stderr" {
			streamIndex = 1
		}
		lineBuf := &r.lineBuffers[streamIndex]
		*lineBuf += chunk
		for {
			idx := indexNewline(*lineBuf)
			if idx < 0 {
				break
			}
			line := trimLineEnding((*lineBuf)[:idx])
			if r.onLine != nil {
				r.onLine(stream, line)
			}
			*lineBuf = (*lineBuf)[idx+1:]
		}
	}
	if r.parsePrompt != nil {
		// Menus have no trailing delimiter and can span many pipe/PTY reads.
		// Wait for the render to settle before publishing its complete choices.
		if r.promptTimer != nil {
			r.promptTimer.Stop()
		}
		r.promptGeneration++
		generation := r.promptGeneration
		r.promptTimer = time.AfterFunc(100*time.Millisecond, func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if !r.finished && generation == r.promptGeneration {
				r.maybePrompt()
			}
		})
	} else {
		r.maybePrompt()
	}
}

func (r *interactiveReader) finish() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finished = true
	if r.promptTimer != nil {
		r.promptTimer.Stop()
	}
}

func (r *interactiveReader) writeLogChunk(stream, chunk string) {
	if r.writer == nil || chunk == "" {
		return
	}
	if r.logPartial && r.logStream != stream {
		// Keep partial prompts visible immediately, but separate another stream
		// onto its own retained line so the E: marker still identifies stderr.
		_, _ = io.WriteString(r.writer, "\n")
		r.logPartial = false
	}
	r.logStream = stream
	for chunk != "" {
		line, rest, newline := strings.Cut(chunk, "\n")
		if !r.logPartial {
			line = tasklog.FormatLine(stream, line)
		}
		if newline {
			line += "\n"
		}
		_, _ = io.WriteString(r.writer, line)
		r.logPartial = !newline
		chunk = rest
	}
}

func (r *interactiveReader) maybePrompt() {
	// Retain teardown output without reopening an interaction that already failed.
	if r.err() != nil {
		return
	}
	if r.parsePrompt != nil {
		if match := r.parsePrompt(r.recentBuf); match != nil {
			if r.onPrompt == nil {
				r.setErr(fmt.Errorf("interactive prompt encountered without handler: %s", match.Request.Prompt))
				return
			}
			response, err := r.onPrompt(match.Request)
			if err == nil {
				var input string
				if match.Input == nil {
					err = fmt.Errorf("prompt parser returned no input encoder")
				} else {
					input, err = match.Input(response)
				}
				if err == nil {
					r.hideSecretOutput(match.Request.Secret)
					_, err = io.WriteString(r.stdin, input)
				}
			}
			if err != nil {
				r.setErr(err)
			}
			r.recentBuf = ""
			return
		}
	}
	if r.promptIndex >= len(r.prompts) {
		return
	}
	spec := r.prompts[r.promptIndex]
	pattern := spec.match(r.recentBuf)
	if pattern == "" {
		return
	}
	if r.onPrompt == nil {
		r.setErr(fmt.Errorf("interactive prompt encountered without handler: %s", pattern))
		return
	}
	req := PromptRequest{
		Prompt: firstNonEmpty(spec.Prompt, pattern),
		Kind:   spec.Kind,
		Secret: spec.Secret,
	}
	resp, err := r.onPrompt(req)
	if err != nil {
		r.setErr(err)
		return
	}
	r.hideSecretOutput(spec.Secret)
	if _, err := io.WriteString(r.stdin, resp.Value+"\n"); err != nil {
		r.setErr(err)
		return
	}
	if !spec.Repeat {
		r.promptIndex++
	}
	r.recentBuf = ""
}

func (r *interactiveReader) hideSecretOutput(secret bool) {
	if secret && !r.outputSuppressed {
		// A child can transform or split an echoed answer. Suppress subsequent
		// output before writing the secret, while still detecting later prompts.
		r.outputSuppressed = true
		r.lineBuffers = [2]string{}
		const marker = "[output hidden after secret response]"
		if r.logPartial {
			r.writeLogChunk(r.logStream, "\n")
		}
		r.writeLogChunk("stderr", marker+"\n")
		if r.onLine != nil {
			r.onLine("stderr", marker)
		}
	}
}

func (p PromptSpec) match(value string) string {
	for _, pattern := range p.patterns() {
		if pattern != "" && strings.Contains(value, pattern) {
			return pattern
		}
	}
	return ""
}

func (p PromptSpec) patterns() []string {
	if len(p.Patterns) == 0 {
		if p.Pattern == "" {
			return nil
		}
		return []string{p.Pattern}
	}
	out := make([]string, 0, len(p.Patterns)+1)
	if p.Pattern != "" {
		out = append(out, p.Pattern)
	}
	out = append(out, p.Patterns...)
	return out
}

func (r *interactiveReader) setErr(err error) {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	if r.readErr == nil {
		r.readErr = err
		if r.failed != nil {
			close(r.failed)
		}
	}
}

func (r *interactiveReader) err() error {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	return r.readErr
}

func combineInteractiveErrors(waitErr, readErr error) error {
	if readErr == nil {
		return waitErr
	}
	if waitErr == nil {
		return readErr
	}
	return errors.Join(waitErr, readErr)
}

func trimLineEnding(line string) string {
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return line
}

func indexNewline(value string) int {
	for i := 0; i < len(value); i++ {
		if value[i] == '\n' {
			return i
		}
	}
	return -1
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func mergeEnv(overrides map[string]string) []string {
	base := map[string]string{}
	for _, item := range os.Environ() {
		for i := 0; i < len(item); i++ {
			if item[i] == '=' {
				base[item[:i]] = item[i+1:]
				break
			}
		}
	}
	for key, value := range overrides {
		base[key] = value
	}
	env := make([]string, 0, len(base))
	for key, value := range base {
		env = append(env, key+"="+value)
	}
	return env
}

func logWriter(path string, appendLog bool) (io.Writer, func() error, error) {
	if path == "" {
		return io.Discard, func() error { return nil }, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, nil, err
	}
	flags := os.O_CREATE | os.O_WRONLY
	if appendLog {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, nil, err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	return &lockedWriter{w: file}, file.Close, nil
}

func defaultGrace(d time.Duration) time.Duration {
	if d <= 0 {
		return shutdown.DefaultGrace
	}
	return d
}

func (h *Handle) setWaitError(err error) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.err = err
	h.mu.Unlock()
	close(h.done)
}

func (h *Handle) stopRequestedValue() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopRequested
}

func normalizeStopError(stopRequested bool, err error) error {
	if !stopRequested || err == nil {
		return err
	}
	if _, ok := err.(*exec.ExitError); ok {
		return nil
	}
	return err
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}
