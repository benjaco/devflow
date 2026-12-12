package instance

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benjaco/devflow/internal/testutil"
	"github.com/benjaco/devflow/pkg/api"
)

func TestResolveSameWorktreeSameInstance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	worktree := t.TempDir()

	first, err := Resolve(worktree, "test")
	if err != nil {
		t.Fatal(err)
	}
	second, err := Resolve(worktree, "test")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("instance ids differ: %s != %s", first.ID, second.ID)
	}
}

func TestResolveRepairsMissingRegistrationWithoutLosingOtherWorktrees(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("HOME", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LOCALAPPDATA", cache)
	first, err := Resolve(t.TempDir(), "first")
	if err != nil {
		t.Fatal(err)
	}
	global, err := GlobalStateRoot()
	if err != nil {
		t.Fatal(err)
	}
	// A canceled first registration can leave only the worktree-local state.
	if err := os.Remove(filepath.Join(global, "instance-index.json")); err != nil {
		t.Fatal(err)
	}
	second, err := Resolve(t.TempDir(), "second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveContext(t.Context(), first.Worktree, "first"); err != nil {
		t.Fatal(err)
	}
	index, err := readIndex()
	if err != nil || index[first.ID] != first.Worktree || index[second.ID] != second.Worktree {
		t.Fatalf("repaired index=%v err=%v", index, err)
	}
}

func TestRelativeWorktreesKeepDistinctAbsoluteIdentities(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("HOME", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LOCALAPPDATA", cache)
	var previousID string
	for _, root := range []string{t.TempDir(), t.TempDir()} {
		t.Chdir(root)
		id, canonical, err := IDForWorktree(root)
		if err != nil {
			t.Fatal(err)
		}
		inst, err := Resolve(".", "relative")
		if err != nil {
			t.Fatal(err)
		}
		if inst.ID != id || inst.Worktree != canonical || !filepath.IsAbs(inst.Worktree) {
			t.Fatalf("Resolve(.) = %q in %q, want %q in %q", inst.ID, inst.Worktree, id, canonical)
		}
		if previousID == id {
			t.Fatal("distinct worktrees shared an instance")
		}
		previousID = id
	}
	items, err := List()
	if err != nil || len(items) != 2 {
		t.Fatalf("indexed worktrees: %+v, %v", items, err)
	}
}

func TestWorktreeIdentityBeforeCreationResolvesParentAlias(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	testutil.Symlink(t, root, alias)
	path := filepath.Join(alias, "new", "worktree")
	before, beforePath, err := IDForWorktree(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	after, afterPath, err := IDForWorktree(filepath.Join(root, "new", "worktree"))
	if err != nil || after != before || afterPath != beforePath {
		t.Fatalf("identity changed after creation: %s (%s) -> %s (%s), %v", before, beforePath, after, afterPath, err)
	}
}

func TestResolvePreservesUnreadableState(t *testing.T) {
	for _, contents := range []string{`{"id":`, `{"ports":"invalid"}`} {
		t.Run(contents, func(t *testing.T) {
			cacheRoot := t.TempDir()
			t.Setenv("HOME", cacheRoot)
			t.Setenv("XDG_CACHE_HOME", cacheRoot)
			t.Setenv("LOCALAPPDATA", cacheRoot)
			worktree := t.TempDir()
			inst, err := Resolve(worktree, "test")
			if err != nil {
				t.Fatal(err)
			}
			inst.Env["RECOVERY_VALUE"] = "keep-me"
			if err := Save(inst); err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(instancePath(inst.Worktree, inst.ID), "instance.json")
			envPath := filepath.Join(instancePath(inst.Worktree, inst.ID), "runtime.env")
			if err := os.WriteFile(statePath, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Resolve(worktree, "replacement"); err == nil {
				t.Error("Resolve silently replaced invalid persisted state")
			}
			state, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if string(state) != contents {
				t.Errorf("invalid persisted state was overwritten: %q", state)
			}
			env, err := os.ReadFile(envPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(env) != "RECOVERY_VALUE=keep-me\n" {
				t.Errorf("recovery environment was overwritten: %q", env)
			}
		})
	}
}

func TestStopDaemonWorkDoesNotReportAbsentProcess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	worktree := t.TempDir()
	inst, err := Resolve(worktree, "test")
	if err != nil {
		t.Fatal(err)
	}
	inst.Processes["already-stopped"] = api.ProcessRef{PID: 1 << 30, StartedAt: time.Now().UTC()}
	if err := Save(inst); err != nil {
		t.Fatal(err)
	}
	stopped, err := StopDaemonWork(inst, nil, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if len(stopped) != 0 {
		t.Fatalf("absent process was reported as stopped: %v", stopped)
	}
	loaded, err := Load(worktree, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Processes) != 0 {
		t.Fatalf("stale process reference was not removed: %+v", loaded.Processes)
	}
}

func TestSaveWritesRuntimeEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	worktree := t.TempDir()
	inst := &api.Instance{
		ID:       "abc123",
		Label:    "test",
		Worktree: worktree,
		Env:      map[string]string{"FOO": "bar"},
		Ports:    map[string]int{},
	}
	if err := Save(inst); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(worktree, ".devflow", "state", "instances", "abc123", "runtime.env"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "FOO=bar\n" {
		t.Fatalf("runtime env contents = %q", string(data))
	}
}

func TestFlushRequestAndAckRoundTrip(t *testing.T) {
	worktree := t.TempDir()
	instanceID := "abc123"
	requestID := "flush-1"
	syncPath := FlushSyncPath(worktree, instanceID, requestID)
	req := api.FlushRequest{
		ID:        requestID,
		CreatedAt: time.Date(2026, 4, 26, 12, 0, 0, 0, time.UTC),
		SyncPath:  syncPath,
	}
	if err := WriteFlushRequest(worktree, instanceID, req); err != nil {
		t.Fatal(err)
	}
	loadedReq, err := LoadFlushRequest(worktree, instanceID, requestID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedReq.ID != req.ID || loadedReq.SyncPath != req.SyncPath || !loadedReq.CreatedAt.Equal(req.CreatedAt) {
		t.Fatalf("unexpected loaded request: %+v", loadedReq)
	}

	result := api.FlushResult{
		RequestID:  requestID,
		InstanceID: instanceID,
		Worktree:   worktree,
		Target:     "dev",
		Mode:       api.ModeWatch,
		Synced:     true,
		Success:    true,
		UpdatedAt:  req.CreatedAt,
	}
	if err := WriteFlushAck(worktree, instanceID, result); err != nil {
		t.Fatal(err)
	}
	loadedAck, err := LoadFlushAck(worktree, instanceID, requestID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedAck.RequestID != result.RequestID || !loadedAck.Success || !loadedAck.Synced {
		t.Fatalf("unexpected loaded ack: %+v", loadedAck)
	}
	if got, want := FlushRequestPath(worktree, instanceID, requestID), filepath.Join(worktree, ".devflow", "state", "instances", instanceID, "flush", "requests", requestID+".json"); got != want {
		t.Fatalf("unexpected request path: got %q want %q", got, want)
	}
	if got, want := FlushAckPath(worktree, instanceID, requestID), filepath.Join(worktree, ".devflow", "state", "instances", instanceID, "flush", "acks", requestID+".json"); got != want {
		t.Fatalf("unexpected ack path: got %q want %q", got, want)
	}
	if got, want := FlushSyncPath(worktree, instanceID, requestID), filepath.Join(worktree, ".devflow", "state", "instances", instanceID, "flush", "sync", requestID+".sync"); got != want {
		t.Fatalf("unexpected sync path: got %q want %q", got, want)
	}
	if got, want := FlushWatchReadyPath(worktree, instanceID), filepath.Join(worktree, ".devflow", "state", "instances", instanceID, "flush", "watch.ready"); got != want {
		t.Fatalf("unexpected watch ready path: got %q want %q", got, want)
	}
}

func TestTaskStampRoundTripAndRemove(t *testing.T) {
	worktree := t.TempDir()
	instanceID := "abc123"
	task := "npm/install"
	key := "key-1"
	if err := WriteTaskStamp(worktree, instanceID, task, key); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := LoadTaskStamp(worktree, instanceID, task)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected task stamp to exist")
	}
	if loaded.Task != task || loaded.Key != key || loaded.UpdatedAt.IsZero() {
		t.Fatalf("unexpected task stamp: %+v", loaded)
	}
	if path := TaskStampPath(worktree, instanceID, task); !strings.HasPrefix(path, filepath.Join(worktree, ".devflow", "state", "instances", instanceID, "task-stamps")) {
		t.Fatalf("unexpected task stamp path %q", path)
	}
	if err := RemoveTaskStamp(worktree, instanceID, task); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := LoadTaskStamp(worktree, instanceID, task); err != nil || ok {
		t.Fatalf("expected removed task stamp, ok=%v err=%v", ok, err)
	}
	if err := WriteTaskStamp(worktree, instanceID, task, key); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTaskStamps(worktree, instanceID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := LoadTaskStamp(worktree, instanceID, task); err != nil || ok {
		t.Fatalf("expected all task stamps removed, ok=%v err=%v", ok, err)
	}
}

func TestDaemonSocketPathUsesShortTempDirectory(t *testing.T) {
	path, err := DaemonSocketPath("abc123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "devflow-daemon") || !strings.HasSuffix(path, "abc123.sock") {
		t.Fatalf("unexpected daemon socket path %q", path)
	}
	if strings.Contains(path, ".devflow") {
		t.Fatalf("daemon socket path should not live under worktree state: %q", path)
	}
}

func TestCacheRootUsesSingleUserCacheAcrossWorktrees(t *testing.T) {
	mainRepo, sibling := setupGitWorktrees(t)
	first := CacheRoot()
	second := CacheRoot()
	if first != second {
		t.Fatalf("expected single cache root, got %q and %q", first, second)
	}
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(base, "devflow", "cache")
	if first != want {
		t.Fatalf("unexpected cache root: got %q want %q", first, want)
	}
	for _, worktree := range []string{mainRepo, sibling} {
		if strings.Contains(first, worktree) {
			t.Fatalf("cache root %q should not live under worktree %q", first, worktree)
		}
	}
}

func TestCacheRootDoesNotUseLocalDevflowCacheOutsideGitRepo(t *testing.T) {
	worktree := t.TempDir()
	got := CacheRoot()
	if got == filepath.Join(worktree, ".devflow", "cache") {
		t.Fatalf("cache root should be global, got local worktree cache %q", got)
	}
}

func TestRepoSharedStateRootFallsBackOutsideGitRepo(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	worktree := t.TempDir()

	got, err := RepoSharedStateRoot(worktree)
	if err != nil {
		t.Fatal(err)
	}
	want, err := GlobalStateRoot()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("unexpected shared state fallback: got %q want %q", got, want)
	}
}

func setupGitWorktrees(t *testing.T) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	mainRepo := filepath.Join(base, "repo")
	sibling := filepath.Join(base, "repo-wt")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, mainRepo, "init")
	runGit(t, mainRepo, "config", "user.email", "devflow@example.com")
	runGit(t, mainRepo, "config", "user.name", "Devflow Test")
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, mainRepo, "add", "README.md")
	runGit(t, mainRepo, "commit", "-m", "init")
	runGit(t, mainRepo, "worktree", "add", "-b", "feature", sibling, "HEAD")
	return mainRepo, sibling
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}
