# Testing

Devflow uses three testing layers:

For PowerShell commands, Windows prerequisites, native Payload/TUI evidence and
the disposition of platform skips, see [Native Windows verification](windows-verification.md).
Both E2E opt-ins must be explicit: `DEVFLOW_E2E_PAYLOAD=1` and
`DEVFLOW_E2E_DOCKER=1`. An explicitly requested Docker run fails on unavailable
Engine/client prerequisites; `-short` still excludes the Docker integration layer.

GitHub Actions treats Go 1.27.5 as the supported minimum. Push and pull-request validation runs `go test ./...` plus `go build ./cmd/devflow` on exactly Go 1.27.5 across Linux amd64, macOS 15 arm64, and Windows amd64, and also retains a rolling current-stable compatibility lane on Linux. Each matrix entry asserts its native Go host architecture so the macOS job remains a real Apple Silicon gate rather than silently becoming an Intel/emulated check. The matrix installs Delve with `go install github.com/go-delve/delve/cmd/dlv@v1.27.1`; this release supports Go 1.27, includes additional Go 1.27 and Windows fixes, and retains the earlier macOS DWARFv5 fix. Real Go debug-service smoke coverage runs on each OS. A separate Linux job runs `go test -race ./...`. A Docker database job installs PostgreSQL 16 clients to match the clone fixture, asserts the Docker engine architecture, verifies PID-less managed-container log/watch/stop supervision plus Engine-API SQL execution, runs the real remote schema/data clone across distinct non-default ports, and exercises PostGIS spatial queries plus persistence for PostgreSQL 16, 17, and 18 on native Ubuntu amd64 and Ubuntu arm64 runners. GitHub-hosted macOS arm64 runners do not support the nested virtualization needed for Docker Desktop, so the macOS matrix runs all deterministic PostGIS selection/build-planning tests while real Docker-on-Mac coverage remains a local/self-hosted check.

The Linux quality job enforces `gofmt`, clean `go mod tidy -diff` output, `go vet`, Staticcheck `v0.8.2`, and govulncheck `v1.10.0`. Staticcheck v0.8.2 is the pinned line that understands Go 1.27 export data and language features. Dependency and GitHub Actions update checks are scheduled monthly through Dependabot. Tag verification repeats the Go 1.27.5 test/build matrix on Linux, macOS, and Windows.

Cross-platform tests should avoid Unix-only assumptions unless the test is guarded by build tags or an explicit platform skip. Prefer generated Go helper binaries over shell-script fake tools, add `.exe` to built helper paths on Windows, and use Go encoders for JSON fixtures so Windows paths are escaped correctly. Long-running process tests should verify process-tree cleanup on Windows because orphaned children can keep task log files locked after the parent exits. Daemon protocol tests must cover immediate structured error responses and the terminal response acknowledgment; without the bounded delivery handshake, Windows Unix-domain sockets can close before the client retains the response body.

Daemon-backed CLI fixtures must wait for disconnection before removing their temporary worktree; use the existing `stopJSONContractDaemon` cleanup helper. A stop response arrives before the daemon writes its final shutdown log, so immediate `TempDir` cleanup can race directory recreation. PID checks cannot join the CLI harness's in-process daemon. See [the PR #15 reproduction](github-presentation-verification.md#pr-15-fixture-cleanup).

Watch fixtures must register cancellation and joining immediately after launch,
before any startup assertion can fail. Otherwise a failed setup can leave the
execution lease open during temporary-worktree removal and restore process env
around a still-running watcher. Allow native helper/debugger startup separately
from assertions about cancellation latency or output drainage. Readiness markers
that carry data must be read successfully once; reuse those bytes instead of
checking existence and reopening across a Windows sharing race.

Fixtures that call `daemon.Serve` directly must cancel and join that goroutine
before `TempDir` cleanup. Cancellation alone can leave the final diagnostic
recreating the log directory during removal. The missing-log regression checks
that the cancellation diagnostic exists before temporary-worktree cleanup; it
runs on every platform.

Execution ownership regressions must prove rejection before configuration/callbacks and byte-for-byte preservation of the active execution's task status, logs, env and outputs. Cover CI/CI and CI/watch contention, canonical aliases and distinct worktrees, real child-process leases, stop timeouts, incomplete cleanup, owner death/recovery, daemon control separation, and action completion racing newer intent. Use channel barriers for engine transitions and subprocess handshakes for OS locking. Failed `Stop` or `Alive()==true` must prevent replacement, and terminal events must include cleanup failures. See [recorded red/green ownership cases](execution-ownership-verification.md).

The ownership contender's timeout is an external test watchdog. Keep its
execution context cancelable without a short deadline: run-record I/O can exceed
150 ms on a busy runner before ownership admission is checked. On watchdog
failure, cancel and join the contender before releasing the owner's barrier.

Daemon request-deadline propagation uses `testing/synctest` so native filesystem
setup does not spend a short wall-clock execution budget before the callback
starts. Check the task's exact deadline, absence of early cancellation, the
`context.DeadlineExceeded` cause at expiry, and the persisted canceled result for
attached and detached runs. Join detached execution beyond its admission response
and allow bounded final evidence writes. Queued expiry remains separate coverage. Initial
watch readiness is setup; keep its watchdog separate from flush deadlines and
exact rebuild/restart counts, and include the last marker error and task status
when readiness fails.

Repository-repair tests use the real Git executable through argument-vector subprocesses on every supported OS. Test repositories isolate system/global Git configuration, use Git environment identity only for the baseline commit, then clear it to prove HEAD-derived attribution. Line-ending coverage writes exact LF/CRLF bytes through Go, including a DAG-prestaged path, and must prove default exclusion from both permitted and unexpected sets, mixed-commit membership, substantive-content preservation, and `--pedantic` opt-in. Use native temporary paths and Git pathspec magic directly; do not replace the coverage with shell scripts or a fake Git parser.

Dirty-preflight coverage checks quoted, sorted console paths for staged, unstaged and untracked files in plain and GitHub presentation with full and issues JSON details. Keep stdout as one JSON result, preserve the Git index/HEAD and worktree, and verify that a bounded console sample reports exact displayed/total counts with the full-list Git command.

TUI tests render simulation screens at 60x24, 80x24, 100x12, 100x30, the 119/120-column desktop-layout boundary, 140x40, and 180x50. They cover help/modal key routing, focus, persistent action errors, stable ordering, every lifecycle badge, bounded log tails, pause/resume/task-switch following, detached quit guidance, compact vertical layout, and wide left-task/right-log geometry. The first-draw, lifecycle-overlay, durable paused-log, and recovered-background-panic regressions must call `tview.Application.Run` on a simulation screen, wait with a bounded timeout, exercise real application events/queued refreshes, and assert screen finalization; calling layout or key helpers directly is not lock-faithful. Panic coverage must also assert the owner-only per-instance TUI diagnostic contains the panic, and a subprocess test must prove an unrecovered dependency-goroutine panic is duplicated by the Go runtime crash hook. Preview tests prove Escape is consumed without exiting, the prior pane/selection/viewport is restored, Enter executes once, and dashboard navigation resumes. Retarget tests exercise the real vertical list with enough targets to scroll and a long selected name. The paused-log event-loop fixture uses 500 numbered lines, multiple full and temporarily incomplete refreshes, older/no-older `o` paths, and f/End/G resume; it asserts the absolute logical top line remains visible and the title remains PAUSED. Keep lifecycle execution tests below the TUI layer as well; a presentation test alone cannot prove that an unrelated service survives.

Real Delve app-readiness tests on macOS require the normal Delve prerequisites, including enabled Developer Tools security. Check `DevToolsSecurity -status`; if it is disabled, follow Delve's installation guidance before interpreting `stub exited while waiting for connection` as a Devflow regression. Do not change machine security settings automatically from tests.

Delve startup/stop regressions must distinguish a listening socket from an initialized debugger. Keep the portable fixture's initialization barrier and assert nonblocking state readiness, RPC cancellation, halt/kill-detach on explicit stop and cancellation, concurrent stop joining, a resume between halt and detach, and OS fallback when RPC stays unavailable. Real CI probes exercise immediate debugger readiness and a running debuggee that publishes its PID; assert that PID is gone after cleanup, in addition to cleared service status. Do not mask shutdown failures by extending test deadlines or removing the engine's liveness check.

For a task-log presentation check, emit stdout, stderr, then stdout again: all three lines should be prefix-free, only stderr should be red, and literal bracketed text should remain visible. Check blank lines and failure excerpts too; retained stdout must be plain and stderr marked `E: `. Producer checks must cover callback/process output, multiline and partial interactive stderr, prompt responsiveness, stream switches and unchanged event payloads. CLI JSONL and cursor pages expose compact retained text; GitHub replay must still neutralize workflow markers.

For a manual attention-view copy check, press `a` in both compact and wide terminals and select several log lines using the terminal's native text selection. The compact instance box and state/name task list should share a short top strip, while logs span the width below without border or neighboring task cells. Resize down to 40×10: keep at least one selectable task, visible logs and footer action status. The log source/follow/focus context remains in the footer title. Check selection, paused-log scrolling and Tab focus across resizing and mode changes. Toggle back to restore the normal border and layout. Clipboard selection modifiers depend on the terminal, and simulation screens do not exercise the host clipboard.

Tests that assert exact cache hit/miss or watch-rerun counts must isolate the OS user cache root. Set `HOME`, `XDG_CACHE_HOME`, and `LOCALAPPDATA`; Windows uses `LOCALAPPDATA` for `os.UserCacheDir()`, so `HOME` alone is not enough.

Cache manifest output paths use native separators after normalization. Keep slash-form adapter declarations in fixtures, but build native expected paths with `filepath.Join`; continue verifying restored bytes. Cross-compilation alone cannot catch a Windows path assertion mismatch.

Git-resolved diagnostic paths can use a different spelling from fixture paths,
including Windows short/long path aliases. When the contract identifies an
existing file, assert its identity with `os.Stat`/`os.SameFile` after checking the
diagnostic format. The malformed-main-dotenv regression retains a dot segment in
its fixture filename to exercise equivalent path spellings on every platform.

Logical task names are not filesystem components. Cache tests must exercise
colon names, case/punctuation distinctions, Windows device names, trailing dots,
and long names through snapshot, restore, listing, GC and invalidation on every
OS. Keep platform-specific output-filename tests separate: a colon in a task name
is portable, while a colon in a declared output filename is not.

## Unit Tests

Keep scenario-defining setup, execution and assertions visible in tests. Helpers
should have one responsibility, such as running one Git command or writing one
file. In worktree dotenv tests, repository/worktree creation, the location and
contents of each `.env`, the loader/engine call and expected values stay inline.
The engine cases separately cover first startup, a local override on the next
run, and persisted/process/managed environment precedence.

- graph validation and closures
- exhaustive topological-order enumeration with explicit combinatorial bounds
- pathspec glob expansion equivalence, longest-literal-prefix scan scope, root-level fallback, native separator normalization, deterministic ordering, missing-prefix behavior, relevant-subtree errors, directory-symlink no-follow behavior, and absolute/volume/parent traversal rejection; retain a benchmark proving a prefixed glob is insensitive to a large irrelevant sibling tree
- fingerprint determinism, including custom callback fingerprints that remain executable rather than being JSON-serialized and task-signature normalization that does not mutate adapter task definitions
- filtered file-content fingerprints, including semantic no-op edits, Go `@` comments, Go struct declarations with doc comments, in-memory filtered-hash reuse for unchanged files, and engine-level cache behavior where irrelevant edits restore cache while relevant filtered edits rerun the task
- cache snapshot and restore semantics, including read-only directory modes, preserved pnpm-style internal relative symlinks, external-link rejection, bounded entry/byte limits, progress callbacks, and writable cleanup
- cache restore output preservation for missing/corrupt artifacts and cancellation, invalid manifest/path rejection, file/directory declaration checks, duplicate/ancestor normalization, and rollback/retry after a later output replacement fails
- cache-key override stability and correctness
- rejection of outputless cached tasks before execution, while retaining outputless local stamps and the validator's structured `missing_output_declaration` issue
- CI engine-preflight JSON failures with exactly one failed result, no repository-repair metadata unless requested, and no instance configuration, task execution, or worktree mutation
- instance identity and env persistence
- malformed persisted-instance rejection without rewriting state or runtime env; concurrent project registration/detection and direct-task cache-namespace preservation
- port allocation and reuse
- atomic JSON/runtime-env replacement under repeated concurrent writes, failed-marshalling preservation, owner-only Unix permissions, bounded Windows destination-sharing retry for both writers and concurrent JSON readers, cross-platform file-lock serialization, and non-blocking concurrent event fanout

## Integration Tests

- subprocess stdout/stderr capture, 256 KiB output lines, propagated scanner errors for lines above the bounded 4 MiB maximum, and pipe draining so oversized lines cannot stall child exit
- per-task log truncation at task-attempt start so custom adapter progress and subprocess output both reflect the current run attempt, with owner-only Unix log permissions
- interactive prompt detection and answer forwarding with a real prompt CLI fixture, including alternate/repeated prompt patterns
- service lifecycle management for both process-backed and PID-less managed-resource handles, including concurrent stop callers joining completed process shutdown, CI shutdown, and flush health
- daemon/engine lifecycle-controller coverage with two independent services: selected restart changes PID/generation only after readiness, selected stop leaves the other identity alive, stopped services restart without a phantom stopped result or previous identity, stop-all previews/actuals agree for confirmed resources, previews do not mutate or stop the daemon, repeated commands serialize, and cancellation removes every process tree on Unix and Windows
- detached watch debug failures, including recognized broken-pipe output and generic early-exit tails that become terminal failed status with bounded, secret-redacted excerpts instead of remaining pending/running
- CI-mode service targets act as readiness probes and stop services before returning
- Go debug-service coverage includes builder API metadata, external debug binary build planning, status attach metadata, stable debug-port readiness, watch restart sequencing, and process-tree cleanup through fake `go`/`dlv` helper binaries. CI also installs real Delve and runs real `dlv exec` coverage on Linux, macOS, and Windows for both CI-mode readiness/stop and watch-mode source-edit restart back into a debug service. The real watch restart test starts an HTTP app under Delve, verifies the first response body, edits the source constant, waits for the restart, and verifies the endpoint returns the new body. Real editor attach coverage remains opt-in until the debug-service contract is proven in real projects.
- daemon lifecycle coverage for per-worktree daemon startup locking, CLI connection, daemon event persistence/fanout, daemon executable refresh after source/local binary changes, daemon log path creation, and `daemon.json` control metadata independent of execution snapshots
- daemon transport cancellation without a deadline, canceled handlers blocked on request reads, and idle subscription cleanup after client disconnect
- task-scoped stop JSON/preview coverage proving the exact affected set and no mutation during preview
- stop cleanup for daemon-owned handles, daemon shutdown after `stop --all`, explicitly recorded process refs and their descendants, tracked services, and PID-bearing status process groups
- read-only `status` and `action list` coverage proving inspection does not start a daemon; compiled action inspection must preserve daemon/service PIDs, running/readiness state, run/attempt IDs and the held execution lease after comment-only and action-metadata adapter rebuilds while returning the updated declarations
- `stop --all` cleanup for the instance-managed database container while preserving the volume
- service readiness success and timeout behavior
- service startup/dependent-task failure cleanup for PID-less handles, rejecting dead-service readiness before `AfterReady`, prompt exit detection and enforced callback deadlines during flush, and immediate-exit lifecycle restart diagnostics while preserving independent services
- built-binary helper build/run/start coverage and cache-restore coverage
- database runtime command planning and snapshot-manifest coverage, including cold-image pull ordering, configured image/volume reconciliation, custom container ports, custom snapshot sidecars, escaped DSNs, PostgreSQL 16/17/18 PostGIS amd64 pull/arm64 build selection, version-specific volume destinations, extension readiness, unsupported-version rejection, default configuration resolution, and pre-destructive cache misses for physical snapshots with missing metadata or a different architecture/image
- builder API coverage for command tasks, services, target definitions, automatic cacheability from outputs, port env references, dotenv loading, path inputs, glob inputs, and filtered inputs
- output-converging command tasklet coverage for zero-exit/no-file retries, exact and glob requirements, new-file semantics, delayed writes, bounded exhaustion, cancellation, immediate command failures, one-time output-plus-hash cleanup, cleanup ordering/prevalidation, and traversal/symlink rejection
- local stamped task coverage for install/setup commands that skip on matching input keys, rerun when declared local outputs are missing, stay isolated per worktree, ignore matching global cache entries, and avoid watch loops when commands touch unchanged input mtimes
- database component coverage for common Postgres/Prisma/PayloadCMS task generation, optional snapshot-root defaults, instance DB/env finalization, explicit non-cacheable migration authoring, Payload schema-push fingerprints across schema/lockfile/database changes without credential persistence, and containerized remote-clone selection without host libpq CLI requirements
- database runtime host-port and exact-database SQL readiness, stale published-port reconciliation, bounded Engine API calls, exec stdin/env support and cancellation, deterministic parsing of exec-start JSON before stdin on the hijacked stream, stdout/stderr log demultiplexing, normal-exit log-stream draining, structured container-create requests, Docker-context precedence, Windows named-pipe client construction, and managed-container service shutdown
- managed migration workflow coverage for exact snapshot reuse, nearest-prefix restore, incompatible base fingerprint misses, changed-latest tail replay, per-migration prefix snapshots, Prisma default milestone snapshots based on uncommitted migration folders, direct Git-status parsing for modified/untracked Prisma migration folders, final-only snapshotting for committed Prisma tails, checked remote Postgres clone policy failures, owner-only `PGPASSFILE` credentials with sanitized process metadata, userinfo/query-password precedence and percent-decoding, ambient PostgreSQL URL/`PGPASSWORD`/`PGPASSFILE` sanitization, rejected unsupported credential query channels, containerized-client stdin-only credential transport, Prisma directory-only migration inspection, Prisma lock-file churn, model-free schemas without migrations, added/deleted Prisma migrations, changed older Prisma migration rebuilds, failed Prisma migration apply without snapshotting, Prisma prefix deploy snapshots, fresh/no-migration migration-needed errors, schema-without-migration migration-needed errors, Prisma authoring database reconciliation, database prep progress logs before Docker/Prisma subprocess output, no duplicated runtime subprocess log lines, and Prisma generate helpers
- Prisma schema/migration inspection and nearest-prefix snapshot planning coverage
- Real Payload 3.88.0 / Next 15.4.11 / Postgres coverage runs with `DEVFLOW_E2E_PAYLOAD=1 go test ./examples/payloadcms-postgres -run 'TestPayload(TUI)?WorkflowE2E' -v -timeout 25m`. The engine workflow covers dev startup/watch edits, blocks and fields, rename/create SQL, data-preserving replay, unchanged restart, blank migration choices, headless/cancel, mixed-mode warning and destructive push decline/retry. The TUI workflow compiles the CLI, bootstraps a fresh project in a real terminal, installs dependencies, creates/seeds a Payload table, edits the collection module, creates migrations with `m`, answers both UP and DOWN rename menus, and confirms a later destructive warning exclusively with terminal keys. The later prompt verifies that migration authoring preserves the resumed watcher's interaction policy. Verify database values/schema, answered prompt identity, restarted readiness, and TUI-owned daemon/service shutdown. Both tests run in the native Linux Docker matrix; see [Payload workflow verification](payload-workflow-verification.md).
- Portable terminal fixtures cover repeated multi-option menus with coalesced cursor visibility, positioned rows, compressed spaces, selection redraws, fragmented UTF-8/ANSI, asynchronous logger suffixes, actual keystroke forwarding, declined/failed prompt cleanup and no retries after decline. Replay captured OSC titles inside words; cover BEL/ST terminators, partial strings, preserved choices and prompt cancellation. Keep synthetic rendering regressions distinct from captured native output; retain escaped output on failure for Windows diagnosis. CLI/store/TUI tests cover choice zero, typed/range validation, reconnect, arrow/Enter/Escape, plus virtual-time readiness pause, attempt isolation and operation deadlines.
- PayloadCMS/Postgres example coverage for project detection, graph shape, migration apply command wiring, watch pickup for collection/global module edits, app restarts with schema push enabled only for the initial/schema-changing starts, deleted-field schema edits that create a migration only after a confirmation prompt, and retry after a fake Payload/npm zero exit that writes no migration
- dotenv parsing and merged runtime-env coverage proving declared invoking-process values override defaults while devflow-managed ports/database URLs win last
- real-Git dotenv fallback coverage for missing linked-worktree files, existing/empty/malformed local files, nested paths and declaration order, absolute/outside-root paths, missing Git/files, bare and separate-metadata layouts, Git routing env, and symlink/newline paths where supported; engine coverage must prove runtime/persisted values, env precedence, linked instance ownership and no copied or modified dotenv files
- CLI JSON output shape, including detached `accepted`/`daemonStarted`/`daemonPid`/`ready`/`state` fields and `daemon` status metadata, command-level lifecycle coverage for `run`, lossless burst CI stderr progress with stdout-only final failure diagnostics, bounded early-marker and generic process-exit excerpts, Go test/compiler classification, non-overlapping windows, trigger retention under aggregate caps, and atomic repository repair with clean/no-change runs, exact literal/magic-pathspec commits and committed blob contents, out-of-pathspec untracked files left uncommitted, default CRLF/LF-only exclusion from permitted and unexpected paths, pre-staged line-ending cleanup, mixed substantive commits, pedantic byte-sensitive opt-in, HEAD-derived identity, DAG failure, dirty preflight, unexpected tracked paths, push partial failure, and deliberate fail-after-commit, plus `status`, task/`daemon`/`tui` logs, `instances`, target-scoped required-env doctor/strict exits, cache key/path/manifest handoff, and `stop`
- published-module CLI coverage materializes embedded `.txt` fixture templates into `t.TempDir`; nested `go.mod` files must never be read from repository-relative example directories because the module-zip format excludes nested modules
- validation sandbox coverage for declared-input sufficiency, transitive dependency-output transfer without a second expanded copy, read-only Go-module-like trees, large preserved pnpm symlink layouts, external symlink rejection, undeclared/missing outputs, bounded summary/issues JSON with exact counts and exhaustive full mode, stderr phase/counter progress, shared multi-phase budget exhaustion, disk reserve reporting, cancellation and writable cleanup, source/cache immutability, output-owner collisions, service rejection, every dependency-valid sequential order, missing dependency edges, cross-order artifact mismatches, order-limit refusal, real-worktree non-mutation, and stable stdout-only final JSON; the compiled-CLI bootstrap test must also load a project-local adapter and prove both artifact and missing-order-dependency findings end to end
- shared engine/validation callback coverage for task-local `BeforeRun` environment, hook-only producers and dependency artifact transfer, hook failure preventing `Run`, hook logs and final undeclared writes on success/failure, hook reads exposing missing order dependencies, immediate prompt rejection, cancellation, service-kind preflight, and stopping every registered PID-less handle while retaining callback and cleanup failures; engine coverage must preserve cache/stamp skips and pass hook values into service readiness, and CLI lifecycle fixtures must prove hook behavior through stdout-only JSON; the existing compiled-bootstrap fixture retains adapter-loading coverage
- scoped docs command coverage for `devflow docs setup`, `devflow docs development`, and the bare `devflow docs` usage error
- CLI help coverage for important `run` flags such as `--ci`, `--detach`, and `--watch`
- Go-first release command coverage for `version` and `upgrade`, with `upgrade` tested through a delayed fake `go` executable on `PATH` to prove child output is observable before completion and JSON stdout stays machine-clean; successful installation clears the isolated task cache and reports `cacheCleared`, failed installation preserves the cache, and cleanup failure returns an error
- optional project-upgrade coverage for terminal-only prompting before installation, affirmative/declined/EOF/canceled input, explicit `--project` and `--project=false`, noninteractive JSON, worktree selection, installed-binary version evidence rather than a second latest lookup, retained global success on project failure, staged module updates preserving application dependencies, and active/newly activated Devflow replacement rejection
- current API contracts: process and PID-less services register through the same `OnServiceHandle` callback; only typed `MigrationNeeded()` errors change a failure into migration-needed state; omitted validation details use `issues`, and tests inspecting exhaustive arrays request `full`
- installed/source bootstrap coverage for generated local modules, source `replace` directives, single- and multi-file project adapters, deterministic companion discovery/copying, add/edit/remove/rename build-key invalidation, timestamp/test/unrelated-file exclusions, rejected non-regular matches, failed-build binary preservation, external-worktree/Windows paths, and portable concurrent localbuild serialization
- project-version startup coverage for root-module requirements, versioned/local replacements, absent pins, explicit source override and ignored `go.work`; require early handoff of unknown commands/flags, coherent launcher/effective version evidence, selected bundled docs, adapter-independent recovery, checksum failures without tracked module writes, cache reuse/invalidation and cancellable serialized preparation
- global cache coverage for the single OS user cache root and project cache namespaces
- required CLI detection, target-scoped required CLI selection, project/task required-env selection, doctor source reporting/strict failure, and platform-script install coverage in `pkg/project` and `internal/cli`
- engine-level interactive prompt event plus answer-file integration coverage
- TUI database/Prisma panel rendering, drift warning, Prisma snapshot-summary loading, daemon-backed migration-create action, detached-target relaunch, selected-task invalidate/rerun forced relaunch behavior, real-event-loop proof that `r` dispatches exactly once without opening a confirmation overlay, log scroll preservation across same-log reloads, default startup waiting for a matching non-empty status snapshot instead of stale blank state, and progress/footer status coverage
- TUI migration selection with Prisma and PayloadCMS together: exact task/invalidates matching, provider-specific prompt labels, a captured action ID across selection changes, Escape/empty-name handling, single-action availability and rejection of unmatched or overlapping actions without provider-name heuristics
- terminal-backed migration confirmation: real stdin terminal detection on every platform, warning retention before asking, accept/decline/handler-rejection/cancellation/no-handler outcomes, process-tree cleanup, large/final partial output and secret-echo suppression. Replay captured ConPTY controls across chunk boundaries, forbid callbacks after prompt failure, and verify cancellation cannot report success after cleanup. Failed TUI actions must leave task logs visible. See [Prisma confirmation verification](prisma-confirmation-verification.md)
- TUI daemon ownership coverage proving a daemon created for the TUI session is stopped on exit while an already-running daemon is left alone
- sequential engine execution with cache hits/misses, per-node duration/cache timings including completed zero-tick measurements on coarse platform clocks, bounded failure log tails/excerpts, planned target-cache keys that match execution keys, and cache-key manifest creation/reuse/rejection including local/generated-input changes and one total semantic-callback invocation
- distinct canceled-vs-failed task-state behavior when sibling task failure cancels in-flight work, plus explicit `migration_needed` task-state classification for database migration authoring guards
- scheduler error preservation so a canceled sibling does not replace the first actionable task failure with `context canceled`
- real-watch prerequisite recovery with converging branches and separate schema/migration inputs: barriers plus `synctest.Wait` force a migration-needed failure before sibling generation starts, then migration-only repair must execute canceled prerequisites and groups before consumers in the same run. Verify retained states, event ordering, flush success, recursive recovery, continued failure without sync-only retries, cached/healthy prerequisite reuse, manual service stops, restart/warmup barriers and preservation of completed historical attempts when a later cycle cancels their tasks
- polling watch batching, declared-input watch scoping including filtered-input glob bases, default `node_modules` ignore behavior, repeated writes without indefinite debounce postponement, and selective watch reruns. Ordinary post-startup tests wait for `watch.ready`, which now follows initial execution and reconciliation. Startup-freshness regressions deliberately pause task execution and edit before that marker; the observer baseline must already exist.
- root-level glob and explicit `.` watch inputs, preserved default ignores plus explicitly selected ignored subtrees, cancellation while the batch queue is full, and `Runner.Sync` draining queued, pending, and unpolled changes without losses. Use virtual time for queue regressions. A failed fresh scan preserves outstanding changes; a background scan failure cancels the engine and cleans up registered resources.
- Inject portable error categories (`os.ErrNotExist`, `os.ErrPermission`, `os.ErrInvalid`) into scanner tests. Windows aliases `syscall.ENOTDIR` to `ERROR_PATH_NOT_FOUND`, so its name does not imply a distinct non-directory classification. Test a blocked ancestor with an actual regular-file parent, as in `TestRunnerRejectsInputUnderNonDirectoryAncestor`.
- graph affected explanations for path, file, directory, glob, filtered, ignored, and unmatched paths
- watch cascade pruning so downstream tasks do not run past warmups or services that are blocked from watch execution, including mixed blocked/allowed branches and repeated flushes reporting `watch_restart_required` while old task/service state remains successful
- watch service restart policies, including `RestartAlways` selection and full watch execution behavior
- flush coordination coverage for request/ack paths, watcher inclusion of the flush sync directory under `.devflow`, startup and rebuild edits, a fresh scan after health probes, sync-only acknowledgements, task/readiness failure issues, and structured low-level daemon failures. Daemon tests require observer readiness before publication, bind both project and target to the captured active watch, reject same-target replacements, honor cancellation/deadlines, and verify that ACK waiting leaves the sentinel unchanged.
- generated-output suppression requires current metadata to match the producer's completion record, covering explicit files, directory trees, and `Outputs.Paths` without duplicate service restarts. Sibling source edits and edits to input/output paths after producer completion must still rerun while downstream work is paused. Ancestor suppression applies only to directories missing before the attempt and created afterward. Directory child-induced mtime/size changes do not produce parent events; structural directory changes remain observable.
- opt-in real Docker-backed database runtime snapshot/restore coverage in `pkg/database`
- opt-in real Docker-backed managed-service coverage that follows Postgres logs, verifies the PID-less handle, executes SQL, and stops the container through the Engine API
- opt-in real remote Postgres clone coverage using separate non-default source and destination host ports, the production `pg_dump`/`psql` source policy, and assertions over cloned schema plus row data
- opt-in real PostGIS runtime coverage for PostgreSQL 16, 17, and 18 that verifies the server major, expected PostGIS line, geometry/geography functions, and persistence after container recreation
- opt-in real Docker-backed Prisma snapshot metadata + restore coverage in `pkg/database`


The [freshness verification note](watch-freshness-verification.md) records observed red failures, including edits during cache snapshots and disappearing directory entries. Watch freshness regressions can be run independently:

```bash
go test ./pkg/engine -run 'TestWatch(FlushIncludesChanges|ConcurrentFlushes|FlushRechecksInputs|FlushPreservesInPlace|FlushReportsChangesBlocked|GeneratedOutput|Output|PreservesInterrupted)' -count=1
go test ./pkg/watch -run 'TestRunnerSync|TestDirectory|TestScanEntry|TestRunnerRejects|TestRunnerAllows' -count=1
go test ./pkg/daemon -run 'Test.*Flush' -count=1
```

`TestWatchFlushIncludesChangesDuringInitialRun` and `TestWatchFlushIncludesChangesDuringRebuild` pause execution after it reads input, change that input, then require the flushed artifact to contain the update. Initial baseline setup or passing old node state is insufficient evidence. `TestFlushRejectsReplacementWatchAcknowledgement` deliberately uses an unchanged target to prove that a different watch cannot supply the result. These tests verify declared, polling-visible inputs; they do not claim complete history of transient filesystem changes or coverage of undeclared sources.

## CLI reliability regressions

Automatic GitHub presentation tests explicitly select literal true/false/empty/
unset invocation environments, JSON/text, quiet/states/logs and project-local
bootstrap. CLI `TestMain` unsets inherited GitHub presentation/summary/debug variables
so ordinary hosted fixtures retain their intended plain output. GitHub fixtures
set their own environment; non-CI and machine log/watch stream contracts remain
separate. The environment must never override selected mode or parallelism.

Debug regressions cover exact `RUNNER_DEBUG=1`, unset/empty/false/noncanonical
values, conflicting raw `ACTIONS_*_DEBUG` inputs and adapter env, text/JSON,
compact details and quiet/states/logs. Compare diagnostic cache keys and attempt
identities with real miss/hit retained evidence. Exercise debug during compiled
bootstrap, parallel execution, blocked replay and queue-overflow reconciliation;
it must preserve whole groups, single replay and raw machine streams. Debug
metadata must exclude secret prompt payloads, neutralize both workflow-command
syntaxes and remain bounded UTF-8 after oversized input.

Use task barriers to prove overlap/shared-dependency execution and block the
presentation writer while a sibling emits beyond the lossless event capacity.
Queue-overflow tests reconcile every attempt from retained evidence, including
retries of the same task and duplicate terminal notifications. Check whole group
boundaries, exact attribution, real recorded timings, cache/skipped/blocked/failed/
canceled states, service stop output and timed-out readiness callbacks. Keep log
replay outside engine locks and the event collector.

Header regressions reject standalone `done` and cache-miss lines in grouped mode,
retain them for states/plain output, and verify miss tags through completion,
queue overflow and final-evidence fallback. Cache hits and stamps must not gain
false miss tags; failed cache misses retain both the tag and failure annotation.

Formatting regressions exercise large streamed logs, partial/blank/oversized
lines, child/legacy workflow markers, generated annotations, inert final JSON
with equal decoded values, human excerpt deduplication, bounded exact-count
tables, summary appends and read/write failures. Summary/overall result must
follow repository repair and final evidence errors. Local tests cannot prove
GitHub's rendered UI; the inactive demo workflow prepares that hosted check.
See [GitHub presentation evidence](github-presentation-verification.md).

The [CLI reliability evidence](cli-reliability-verification.md) records the observed pre-fix failures and focused reruns. Compiled CLI tests must check exactly one finite JSON result (including early errors) or valid JSONL, nonzero failure exits, and preserved partial evidence. Test `--json` around invalid flags and positional arguments, explicit false, known flag values equal to `--json`, and tokens after `--`. Socket peers must synchronize observed events before closing; arbitrary sleeps cannot prove streaming delivery. Existing validation failures now assert structured stdout errors rather than requiring duplicated plain stderr messages.

Tail/follow tests cover empty/blank/partial lines, UTF-8 split across writes, appends during initial reading, truncation and replacement, cursor-prefix rewrites, bounded large files/lines, cancellation and output writer errors. A 128 MiB sparse-file suffix and a million-line finite stream verify that the reader does not accumulate the requested tail in memory.

Page regressions cover four-byte boundaries through multibyte UTF-8 and partial lines, exact byte offsets, retrying the same cursor, advancing without replay, empty EOF pages, and appends after EOF. Incomplete UTF-8 must resume when bytes arrive and fail explicitly for terminal evidence. A counting/mutating `ReaderAt` proves bounded page I/O at a large offset and rejects an observed rewrite during the read; malformed, oversized, mismatched, truncated, and replaced cursors must fail, and generated cursors must themselves be resumable. Native Windows tests are needed for file identity/replacement semantics; cross-compilation alone is insufficient.

CLI page tests must parse exactly one JSON document, assert error code/phase for argument failures, cursor mismatches, resets, expiry, and invalid UTF-8, and retrieve the original attempt after current status changes and the adapter no longer compiles. A concurrent status writer regression checks that every current log record's bytes match its advertised attempt ID. Retention and attempt pinning remain observable CLI guarantees; tests must not claim that bounded anchors can detect arbitrary unobserved external rewrites.

Cancellation tests pause an adapter build, localbuild lock, owned task or Git child, then cancel and assert cleanup, preserved previous binary/key and no repair commit/push after a canceled DAG. Subprocess fixtures use Go helpers with portable cache isolation and native executable suffixes; Windows child ownership tests run natively in Windows CI, while the actual Unix signal test is platform-scoped. Windows bootstrap gives the child a bounded console-interruption window; forceful fallback cannot prove arbitrary resource cleanup.

Bootstrap build keys include repository Go source. Freeze source edits before full CLI verification: editing source during the timestamp-only/cache-key test legitimately invalidates its key. Cross-compilation checks buildability only; native Windows remains necessary for socket, console signal and file replacement behavior.

```bash
go test ./internal/cli -run 'TestBootstrapJSON|TestCompiled.*JSON|TestLogs|TestLogPages|TestCurrentLogIdentity|TestBootstrapInterrupt|TestLocalProjectBuild.*Cancellation|TestRunCancellation' -count=1
go test -race ./internal/logstream ./internal/clierror ./internal/reporepair ./pkg/process -count=1
```

## Cache restoration with an open output

Keep this scenario portable: open the existing output with ordinary `os.Open`,
keep the reader open throughout restoration, then close it explicitly and restore
again. The cache and engine tests run on every OS, without build tags, OS checks,
platform APIs, sleeps, or simulated filesystem errors. Setup and assertions stay
visible in each test.

```sh
go test -count=3 -v ./pkg/cache -run '^TestRestoreWithOpenOutputPreservesReaderAndCache$'
go test -count=3 -v ./pkg/engine -run '^TestCacheRestoreWithOpenOutputRetainsEvidence$'
```

Successful restoration must publish the exact cached content and report a cache
hit. If the filesystem refuses the output backup rename, restoration must
preserve the original, report failure without a cache hit, and retain the actual
cause and affected path in the task log. Both outcomes must leave the existing
reader's content and shared cache unchanged. Closing the reader must allow the
same cache to restore, without rerunning the generator. Fixtures use isolated
temporary paths containing spaces and do not start services.

In Go 1.27.5, Windows `os.Open` omits delete sharing, so this ordinary
reader can prevent renaming the file or its containing directory. Unix normally
allows replacement while the reader retains the old file. These are real
filesystem outcomes under one data-preservation/evidence contract, not reasons
to skip the scenario on either platform. Before the fix, the engine omitted
restoration errors from retained task logs: the shared regression failed on
Windows at that missing-evidence assertion. The fix retains the actual failure
without changing task-state classification.

[PR #22](https://github.com/benjaco/devflow/pull/22) records native CI results.
Earlier Windows-only fixtures confirmed the rename error and missing diagnostic
in [the first run](https://github.com/benjaco/devflow/actions/runs/34640269145/job/103397958096)
and [the repeat](https://github.com/benjaco/devflow/actions/runs/34640917637/job/103400051740).
The shared tests replace those fixtures so Linux/macOS exercise successful
publication and Windows exercises the actual refusal under the same scenario.
A compile error or unrelated red check is not reproduction.

`TestMoveWithOpenReaderRetriesAfterReaderCloses` adds a coordinated transient
case for both files and directories. Its one-shot `os.Rename` control establishes
the native behavior, then a thin callback closes the reader only after observing
an actual rename refusal. A subsequent rename must succeed through the retry
loop. Unix runs the same scenario and normally succeeds on the first attempt;
no timer determines when the reader is released.

Policy tests use virtual time for backoff, cancellation and deadlines. Transaction
tests cancel during a later installation after an earlier output was published,
then require recovery with an uncanceled context. Every affected output must get
a recovery attempt even if an earlier rollback move fails. Native causes and
quoted paths remain observable through standard error wrapping; no public cache
error type or global task-state exception is needed.

```sh
go test -count=1 -v ./internal/fsutil -run 'TestMoveWithOpenReader|TestRename|TestMoveRetry|TestCanceledMove'
go test -count=1 ./pkg/cache ./pkg/engine ./pkg/validation
```

These fixtures identify their own reader only; they do not identify the original
application's lock holder or prove it will release within the two-second retry
window. See [scope decisions and verification](cache-restore-verification.md).

## Example/Smoke Coverage

TUI exit-diagnostic regressions run the real application loop with a simulation screen: distinguish ignored dashboard Escape, q, library-handled Ctrl+C, and a return without an observed exit key; first consume Escape inside help to prove it is not misreported. Delve failure/restart engine tests do not exercise the native Windows console shared with a live TUI. An unexpected Windows UI exit during restart still requires native reproduction with the terminal/IDE and debugger attachment state recorded.

Escape shutdown regressions use the pinned tcell `InputProcessor` and its timer
under `testing/synctest`. Cover delayed CSI/SS3 prefixes versus bodies and
complete/fragmented/nested Win32 reports. Replay decoded events through the
application and prove no owned cleanup before explicit quit, including repeated
and modified Escape. Native Windows console behavior remains a separate check.

Exit observations must use stock tcell/tview APIs. Verify decoded controls versus handler decisions, unchanged forwarded events, first-failure preservation and loop-return/cleanup order without recording printable input. Native Windows subprocess tests verify the parent's actual numeric/hex exit observation independently of child output. Daemon tests hold the transition lock to prove the caller/request record is durable before cleanup, with success and failure outcomes correlated. Existing log inspection must remain read-only and keep its JSONL contract. See [focused diagnostic verification](exit-diagnostics-verification.md) for scope and missing upstream boundaries.

Item 6 planning regressions and observed red/green outcomes are recorded in [planning verification](planning-verification.md). Test pure planning against frontend/backend/shared inputs, shared dependency deduplication, ignored/unmatched/configuration paths, unknown metadata and custom callbacks, finite target fallbacks, unsafe action/service/formatter closures, task/target name collisions, deterministic mixed configuration/source reasons, uncovered input branches and dependency-ordered resource access. Resource tests include named read/read versus write access and unordered generated-file reads.

Changed-path tests cover slash and native separators, drive/UNC paths, parent traversal and rooted paths without a drive. Windows `filepath.IsAbs("/absolute")` is false, so worktree-relative validation must explicitly reject a leading slash after separator normalization; keep CLI coverage of the resulting `invalid_arguments/parsing` JSON. Native Windows execution is needed to verify this distinction.

Metadata tests must prove declaration copies cannot mutate the adapter and JSON contains no callbacks, command signatures, env values or debug configuration. Builder coverage distinguishes unknown task effects from explicit empty effects. Bootstrap and planning share filename tests for entrypoints, companions, tests, nested files and removed/renamed paths.

CLI tests exercise one structured result, unresolved advice versus operational errors, text visibility of conflicts, exact configuration-source hashing, worktree-bound command argv and read-only owner snapshots. Compiled-bootstrap planning runs from an unrelated cwd with unavailable prerequisites and callbacks that panic if invoked, and must leave runtime state absent. The embedded-web-app adapter supplies real finite build/generation selection fixtures with worktree non-mutation assertions. Freeze Go source before the compiled CLI or full-suite checks.

The bundled example adapters are now deterministic smoke targets. Current smoke coverage includes:
- repeated runs with cache hits
- watch-mode selective reruns
- watch-mode file pickup verification that starts watch mode, edits a real file, and asserts the watch cycle event plus the affected rerun
- daemon-backed flush readiness verification that starts watch mode on the `go-next-monorepo` example, edits a real file, runs `flush --json`, and asserts success only arrives after the affected service reruns
- service readiness via ready-file probes on the example backend/frontend services
- DB snapshot reuse and dedicated postgres port isolation in the fake-DB example path
- multi-worktree DB and port isolation
- a second multi-service workflow shape with API, worker, and frontend services that exercises broader downstream restart behavior

In the two `go-next-monorepo` watch tests, distinguish slow initial setup
from a missed edit. Require the watch marker and all three ready services
before editing a file. Only a task's first completion, cache hit or readiness
can restart the eight-second startup stall timer. Keep the edit checks on
their own deadlines. Join the direct watch even after an assertion fails so
it cannot race worktree removal.

Most Docker-backed integration coverage is intentionally opt-in locally. Enable the full suite with:

```bash
DEVFLOW_E2E_DOCKER=1 go test ./pkg/database -run Docker
```

On Apple Silicon, the opt-in suite queries Engine architecture through the Go API and requires `aarch64` or `arm64` to match the native Go host. It then exercises the same native multi-architecture Postgres and Alpine images used by normal managed-database workflows. The focused required Docker job also starts a managed runtime service, consumes a real Postgres log line, and stops it without an adapter wrapper process. If Docker Desktop is installed but its Engine is stopped, an explicitly enabled test fails with a daemon-not-ready reason; the `docker` executable is neither checked nor invoked. The normal Windows matrix executes context and native named-pipe construction tests and compiles the complete SDK path; GitHub-hosted Windows runners do not provide a dependable Linux-container Docker daemon, so real Postgres/PostGIS execution remains on native Linux amd64/arm64 plus local/self-hosted Docker Desktop coverage.

The remote-clone case additionally requires host `pg_dump` and `psql` clients compatible with the default Postgres image. It starts distinct source and destination containers on dynamically allocated non-default host ports, seeds the source, runs `PostgresDumpSourcePolicy`, and verifies the destination schema and rows. The required Linux Docker job installs those clients and runs this case on both amd64 and arm64. On Apple Silicon with Homebrew, install the clients with `brew install libpq` and make sure `$(brew --prefix libpq)/bin` is on `PATH` before running the suite.

The PostGIS case uses the same architecture-aware production flavor as adapters and runs subtests for PostgreSQL 16, 17, and 18. It pulls each maintained PostGIS image on amd64 and exercises each bundled package-based native build on arm64. Every subtest verifies the actual server major, the exact PostGIS line encoded in the amd64 tag (and a functional packaged PostGIS 3.x on arm64), geometry construction, geography distance calculation, and a spatial row after deleting/recreating the container while retaining its named volume. The ARM package repository can publish a newer PostGIS minor line than the fixed amd64 image tag, so cross-architecture equality is not an invariant. The persistence check specifically covers PostgreSQL 18's changed `/var/lib/postgresql` mount target. The first arm64 run may take several minutes because it builds three local images. Unlike the rest of the Docker suite, this focused case is also a required GitHub Actions job on native Ubuntu amd64 and Ubuntu arm64. Run the same command locally on Apple Silicon with Docker Desktop to cover the macOS/Docker Desktop integration layer that GitHub-hosted macOS runners cannot provide.

There is also now a real `embedded-web-app` adapter with:
- unit coverage for graph shape and env finalization
- graph coverage proving its managed Postgres service has no Docker CLI task or prerequisite
- manual smoke validation against a local embedded-frontend Go app repo
- verified `build-all` execution through the real repository
- managed Postgres logs and shutdown delegated to the Docker Engine API rather than `docker info`/`docker logs` subprocesses

The current example coverage splits cleanly across three shapes:
- `go-next-monorepo`: deterministic frontend + backend + DB flow
- `web-worker-workspace`: deterministic API + worker + frontend multi-service flow
- `embedded-web-app`: real repository adapter for a Go server + embedded frontend + dedicated Postgres flow

All three real-DB paths use `pkg/database` Engine APIs for container service logs, shutdown, and in-container SQL; source examples must not teach `docker info`, `docker logs`, or `docker exec` subprocesses.


## Retained execution and unattended control

The combined item 7 / item 5 review correction is recorded in
[compact evidence verification](compact-evidence-verification.md). Test large
healthy and failing snapshots with exact counts, bounded samples/text, intact
prompt/task identities and unmodified retained results. Cover full defaults,
summary/issues text and JSON, early errors, CI quiet/states/logs, real bootstrap
failure diagnostics and daemon flush freshness fields. Freeze source before
compiled-bootstrap and full suites.

Service counts must include regular/debug services and PID-less resources for
both run and status. Cover ready, unready, pending, stopped, degraded and mixed
snapshots in summary/issues views; full evidence must remain unchanged. Flush
counts come from its live probes even when they differ from the node snapshot,
and must not count the same service again through nodes. The adoption regressions
and observed failures are recorded in the compact evidence note.

Permanent review regressions exercise expired queued invalidation/restart/retarget
preserving the watcher, immutable predecessor attempts on manual restart, missing
and exited prompt owners, cancellation of unconsumed answers, and final engine or
daemon evidence failures invalidating returned success. Fixture runs that can
answer prompts must record a real live owner PID.

See [run-control verification](run-control-verification.md) for item 5's observed failures and focused commands. Test run/attempt identity across finite execution, cache reuse, watch retries and daemon restarts. Retained terminal results must be immutable; old logs must survive a later task attempt. Retention must exclude all nonterminal records and distinguish malformed, never-issued and expired IDs.

Prompt tests must exercise simultaneous tasks, strict typed answers, reconnect, cancellation/deadlines, duplicate/stale responses and transient secret cleanup. A rejected prompt handler must stop its blocked subprocess. After a secret response, subprocess output is suppressed before stdin is written; raw output may still match later declared prompts. CLI tests must prove flags reach direct and daemon execution and that public cancellation remains active during Git finalization after the DAG.

Use file/channel handshakes for queued cancellation and child-process pauses, portable Go helpers and explicit executable suffixes. Poll historical state through public commands without loading the adapter. Verify the final event/result against retained evidence after cleanup, and distinguish accepted cancellation from confirmed completion. Existing live services and external projects are outside the test fixtures.

In `TestBinaryToolBuildRunAndStart`, wait for the service's complete output
line before calling `Stop`. The process can be descheduled between creating
the file and writing the message. Check the exact saved message after
`Wait` returns.


## Dashboard and lifecycle stability

The default Windows job runs the full suite first. After it passes, a verbose
second pass names the dashboard, ownership, teardown and readiness cases
individually. A failure on either pass fails the job.

`TestBareDashboardEscapePreservesOwnedService` launches the compiled bare CLI
under a controlling PTY or Windows ConPTY, waits for decoded dashboard and help
Escape, and compares a successful flush and live lease before and after the
keys. Explicit quit must release the daemon, service and lease. The simulation
test idles the application and decoder for five virtual minutes before injecting
fragmented input. The default Windows job also sets
`DEVFLOW_TEST_DASHBOARD_IDLE=1` on its focused repeat. This leaves the actual
ConPTY idle for five minutes and checks the same watch before sending any
keys. Physical input provenance still needs the affected host.

`TestDashboardIgnoresModifiedAndPastedQuit` sends Alt+Q, a Win32 Alt+Q report
and bracketed paste through the compiled launcher. Require a working help
dialog, the original live watch and one explicit quit. Decoder tests also
exercise fragmented and nested reports and pasted Ctrl+C in a masked prompt.
Keep the Win32 case in one input mode, including Escape, help and plain
`q`. After the first Win32 report, [ConPTY buffers a lone Escape](https://github.com/microsoft/terminal/blob/main/src/terminal/parser/stateMachine.cpp#L2045-L2089)
as a partial sequence. The other cases still exercise raw Escape.

`TestBootstrapInspectionPreservesWatcherAfterAdapterRebuild` compares the live
daemon, service, attempt and lease across previews after an adapter edit.
Force a failed build-key write, undo the edit and require the original action
label. `TestLocalAdapterPublicationFailure` also forces each rename to fail
and checks that an old key cannot authorize new code.
Offline preview tests use retained state and check the daemon record.
A disconnected-client test closes the socket before a full stop can reply.

`TestDashboardQuitPreservesAnotherClientsWatch` uses normal bootstrap for both
clients, including on Windows. Cover an adapter rebuild, a same-binary stop
and restart, and attachment to an existing detached watch. Require a synced
flush that started no watch, the same daemon and ready service PIDs, run and
attempt IDs, and a conflicting lease acquisition with the original token.
Check that the parent removed its dashboard image. A failed rebuild or
preparatory explicit stop occurs before the quit assertion.

`TestDashboardQuitAfterExternalStop` completes a second client's full stop
before quitting either an owned or attached terminal. Check for exit zero,
no stale detached reminder, no recreated daemon and no execution owner.
The live attached case must still print the reminder. Missing listeners
with retained control, process or recovery state must still fail cleanup.

`TestRestartAfterFullStopWaitsForRelaunchedWatch` first restarts from a
stopped snapshot. Compare the reported generation and PID to the new ready
watch. Then retain a prior ready snapshot, fail the new probe and require
failure with no restarted processes.

`TestFlushUsesRunningServiceEnvironment` checks both directions. A healthy
service has an attempt-specific readiness path and no default path. Then
only the default path exists. Flush must now report the original live PID
as unhealthy. Restart must use a fresh attempt in the same watch. All three
CLI tests run again in the native Windows job.

`TestStopWaitsForDefaultGraceEscalation` flushes a child that has signaled
readiness, then exhausts the shutdown protocol's default grace. Both explicit
stop and terminal quit must succeed, reap both processes, release ownership
and leave the stopped attempt with complete logs. The
[first macOS run after the stop fix](https://github.com/benjaco/devflow/actions/runs/48910616270/job/150424721394)
reached that last assertion with `logsComplete=false` on dashboard quit.
`TestAttemptCompletionDrainsAfterSlowStop` makes the ordering deterministic
with virtual time. The service spends its full grace in `Stop`, then `Wait`
writes a final line. Require the retained line, complete stopped attempt and
exactly one completion event.

`TestStopAllInterruptsQueuedTaskStop` holds a real service in startup,
waits for the daemon to receive a task stop, then issues a full stop from
another CLI. Require both clients to finish, both PIDs to exit and the
lease to be free. The controller tests pause dispatch and late replies to
verify that shutdown can proceed and a ready replacement stays ready.

`TestStopAfterServiceClosedOutput` closes both child streams before shutdown
and requires a clean intentional stop. A real watch in
`TestWatchStopDoesNotSealAttemptWhileFlushReadinessCanStillWrite` cancels a
flush probe that writes after the stop. Require an incomplete log, no
completion event and no later rewrite of the final record.

`TestMigrationCreateRunsActionJSON` reacquires the listener lock after the
fixture daemon joins and before the worktree is removed. This catches open
locks even on systems that permit unlinking the locked path.

`TestConfirmedServiceExitAllowsLaterDaemonExecution` isolates the user cache
and shared instance index. Flush the exact original watch before simulating
service failure, then require a fresh, ready watch after confirmed cleanup.
Setup failures report the flush, status and registration count. Failed joins
also report the blocked goroutines.

`TestInstanceIndexContention` holds a private index lock across compiled CLI
requests. An existing watch registration must reach a successful flush.
Canceling a first registration via `runs cancel` must finish both daemon and
direct CI runs before releasing the index lock, leave no attempts and free
execution ownership.

`TestLifecycleReplacementPreservesExplicitPromptPolicy` also isolates the
instance index. A timeout with only the initial task call means replacement
has yet to reach the prompt callback. Require both the confirmation and the
selection with their original answer checks.

The daemon wire tests cover matching and stale launch IDs, response loss, and unscoped full-stop requests. The [Windows idle-console investigation](stability-handoffs.md#windows-idle-dashboard-exit) tracks the separate terminal input symptom.
