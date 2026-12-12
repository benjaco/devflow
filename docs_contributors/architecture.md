# Architecture

## Core Layers

`cmd/devflow` is thin CLI wiring over the packages in `pkg/`.

- `pkg/project`: task, target, runtime, adapter interfaces, and generic tasklets such as output-converging finite commands
- `pkg/graph`: validation, topo ordering, closures, and affected-task calculation
- `pkg/planner`: pure advisory verification selection, declared coverage/effects and resource conflicts
- `pkg/fingerprint`: deterministic file, directory, env, and task-key hashing
- `pkg/cache`: manifest, snapshot, restore, and cache lookup
- `pkg/process`: one-shot execution, supervised services, line-buffered logs
- `pkg/project`: also defines readiness hooks for service tasks
- `pkg/database`: Docker-backed dedicated Postgres runtime and snapshot helpers
- `pkg/instance`: worktree-scoped instance identity, retained run/attempt evidence, prompt responses and cancellation requests
- `pkg/ports`: shared port registry with lock-safe allocation
- `pkg/engine`: bounded parallel ready-queue execution engine and status persistence
- `pkg/daemon`: per-worktree daemon, JSON-line socket protocol, action queue, and event fanout for mutable dev/watch/operator work
- `pkg/event`: typed event bus used by the engine for run, task-state, cache, process, instance, and log events
- `pkg/watch`: Devflow-owned polling file scanner and debounced change batching
- `pkg/validation`: finite sandbox execution for input/output contract checks and exhaustive dependency-valid task-order checks
- `internal/clierror`: source classification preserving error causes and the shared `api.CommandError` transport contract
- `internal/logstream`: bounded CLI line reading/following and UTF-8 page retrieval with attempt-bound byte cursors and observed rewrite detection
- `internal/taskexec`: shared `BeforeRun` and optional `Run` callbacks for engine and validation execution
- `internal/adaptersource`: filename classification shared by adapter discovery and changed-file planning
- `internal/projectversion`: project module selection and cached preparation of the selected runtime's own CLI

CLI invocations select the project-pinned runtime before parsing commands. The selected runtime discovers its command's flag definitions before adapter bootstrap so JSON detection shares that parser's value semantics. Finite handlers hold their result as a value until the shared presentation boundary knows the outcome; failures retain that evidence alongside one typed error. Streaming handlers write JSONL directly and propagate writer failures. Installed and generated main functions use the same error/exit presentation helpers, including Windows child-result ownership.

## Local Project Bootstrap

Runtime project configuration is now project-local.

The installed executable first reads the selected worktree's root `go.mod`. An explicit requirement for `github.com/benjaco/devflow`, together with its matching version-specific or wildcard replacement, selects the runtime. A relative local replacement is resolved from that root. Selection does not consult `go.work` or look up a newer release. Without a requirement, the installed runtime remains in use; an explicit `DEVFLOW_BOOTSTRAP_ROOT` source override takes precedence.

The launcher prepares the selected module's own `cmd/devflow` at `.devflow/versions/<identity>/devflow` (`devflow.exe` on Windows), then transfers the untouched command arguments to it before command parsing and adapter generation. An older launcher therefore does not validate the selected version's commands or flags. Preparation respects project checksums and never rewrites tracked `go.mod`/`go.sum`; dependency changes invalidate the selected build. Runtime and adapter preparation remain separate, so version/docs and adapter-independent recovery commands do not require a compilable adapter. Cached runtime reuse does not need a module download. The global installed binary is unchanged.

`upgrade` runs in the global launcher. An explicit `--project` or an accepted terminal prompt also updates the project's existing pin after successful installation and cache cleanup. The update uses the installed binary's recorded exact version and staged Go module resolution, preserving application dependencies and rejecting Devflow replacements rather than removing them. Normal startup never writes tracked module files. See the CLI contract for prompt and partial-failure evidence.

Version inspection reports launcher and effective-runtime identity without daemon admission. Runtime selection itself does not stop or replace an active daemon: mutable commands retain their existing lifecycle and ownership rules, while inspection preserves running services.

Flow:

- the selected Devflow runtime, or the repo-level `devflow` launcher during explicit source development, looks for `./devflow.project.go` in the selected project worktree when the command requires an adapter
- if the file is missing, the command fails
- if the file exists, the bootstrap CLI discovers it first plus lexically sorted, regular root-level `devflow_*.go` companions; `devflow_*_test.go`, unrelated Go files, nested files, and non-regular matches are excluded or rejected as appropriate
- the bootstrap CLI compiles that ordered source set into a worktree-local full CLI binary
- stale checks and rebuilds are guarded by a per-worktree lock at `<worktree>/.devflow/localbuild.lock`; cancellable lock waiters re-check the build key before compiling
- execution is then transferred into that compiled local binary for all normal commands

`localProjectSourceFiles` owns the adapter discovery contract. Every adapter filename/source label and its contents participate in the content key along with the existing Devflow version/bootstrap inputs. Discovery happens again after acquiring the localbuild lock, and that exact post-lock ordered adapter set is copied into the reconstructed generated module. This preserves add/remove/rename invalidation, stable timestamp-only reuse, serialized builds, and removal of stale companions.

The worktree does not have to live under the Devflow source checkout. Source-local bootstrap hashes repo sources relative to the checkout when possible, and hashes external project files with stable external labels so Windows temp worktrees on another drive still build.

Bootstrap builds use the invocation context, stop their process trees on cancellation, and publish only a completed non-canceled temporary binary. Direct CI passes that same context into the engine and repository repair. `pkg/process.CommandContext` is the finite-command constructor for owned process-tree cancellation; supervised services retain their handle lifecycle. Client-wait cancellation does not imply cancellation of a daemon-owned run.

On Unix platforms, transfer into the worktree-local binary uses process replacement. Windows does not support `syscall.Exec`, so bootstrap owns a child process group and propagates its status without duplicating its result. On cancellation it sends a scoped console break, allows up to two seconds for cleanup/result publication, then falls back to tree termination for direct finite work. Observer cancellation terminates only its local CLI, preserving daemon descendants; daemons use independent console groups. A missing console or unresponsive child can require forced cleanup; the existing execution ownership record remains the recovery authority.

Windows locks mapped executables. For bare launch and `tui`, the Windows
bootstrap parent copies the compiled adapter to a unique `.devflow/bin/dashboard-*`
directory, sets `DEVFLOW_LOCAL_EXEC` to that exact image and removes the directory
after the child returns. A second client can publish a rebuilt adapter over
the cached `devflow-local.exe` while the first dashboard runs. Publication uses
the bounded sharing retry for brief readers. The daemon still runs from its
own image and checks the launch ID on owned shutdown.

The local build lock protects publication of the executable and its build key.
Stage both files first. Retire the old key before replacing the executable and
restore it only if replacing the executable failed. A missing key forces a
cache miss and a recheck under the lock. A failed final key rename can therefore
leave an unkeyed binary, but can never label new code with the previous key.

Current local binary location:
- `<worktree>/.devflow/bin/devflow-local` (`devflow-local.exe` on Windows)

Current generated build location:
- `<worktree>/.devflow/localbuild/<worktree-hash>/`

Current localbuild lock location:
- `<worktree>/.devflow/localbuild.lock`

The generated adapter build is a small Go module whose path is under `github.com/benjaco/devflow/localbuild/...`, which allows it to import Devflow's `internal/cli` package. It uses the selected runtime's module/replacement identity, so the CLI and adapter API agree. Explicit source-local development uses:

```go
replace github.com/benjaco/devflow => <devflow-source-root>
```

in that generated module, preserving fast local iteration without requiring a released tag for every source change.

Project-source constraint:

- `devflow.project.go` remains the required marker and normally registers the project in `init()`
- it and every optional root-level `devflow_*.go` companion compile together as `package main`
- `_test.go` companions remain normal project tests and are not copied into the runtime adapter module
- arbitrary sibling Go files and recursive adapter directories are deliberately outside the loader contract

This model intentionally avoids:
- built-in runtime adapter registries
- runtime JSON adapter protocols
- dynamic plugin loading tricks

## Metadata and verification planning

The project API carries explicit `Task.Purposes`, optional `Task.Effects` and `Target.Verification`. `Effects` is shared by tasks and actions, with file writes, named touches/invalidations and resource read/write declarations. A nil task effects pointer means unknown; an explicit empty object declares no effects. This metadata neither grants concurrency permission nor changes execution/caching behavior. Tags remain descriptive, and purpose is never inferred from a task name.

`graph.Metadata` projects declaration values and callback-presence flags, without invoking callbacks or serializing function values, command signatures, env values or debug config. It clones mutable declarations and supplies a metadata-only digest. CLI graph inspection retains the ordered closure alongside that projection.

CLI action listing likewise reads `project.Actions` from the current local
adapter, without daemon admission or instance provisioning. Rebuilding that
adapter for inspection must preserve the executable and execution lease of a
running watcher. `daemon.Ensure` can replace an outdated daemon for mutable
commands; metadata inspection must not call it. There is no daemon action-list
protocol: the daemon remains responsible for action execution.

`planner.Build` uses graph input matching, upstream/downstream traversal and existing prerequisite selection. It prefers eligible purpose tasks, adds explicit verification targets for uncovered finite branches and uses the declared verification targets for configuration changes. Authoring/action tasks, formatters, invalidations and service closures cannot become automatic verification goals; required generators remain visible. Unknown inputs/effects and uncovered paths remain issues. A combined closure and shared-dependency references are an inspection plan, not a new executor.

The planner compares declared resource/file access only between tasks without dependency ordering; input reads, outputs and effect writes participate. Named read/read use is compatible; possible read/write or write/write overlap is reported. Glob footprints use literal directory prefixes, deliberately overestimating access without filesystem scans. Instance ownership remains an independent execution admission boundary.

Planning itself has no filesystem or process operations. The CLI separately reads a diagnostic owner snapshot and hashes the exact validated adapter-source set. Source classification is filename-based, so deleted/renamed adapter files remain configuration changes without needing to exist. Normal adapter bootstrap still compiles and executes Go configuration; pure planning does not turn that loader into a sandbox.

Planner identity records safe graph/action/prerequisite declarations, current adapter source names/bytes and the supplied normalized changed-path list. A path-list digest is not a source-content snapshot. Plans remain advisory, and subsequent commands perform their normal current-input/admission checks. A saved-plan executor would require new graph and complete change-scope revalidation; it is deliberately absent.

## State Layout

Per-worktree state lives under `.devflow/`:
- `.devflow/logs/<instance-id>/`
- `.devflow/logs/<instance-id>/tui.log` for interactive-client session, error, and crash diagnostics
- `.devflow/state/instances/<instance-id>/`
- `.devflow/state/instances/<instance-id>/flush/`
- `.devflow/state/instances/<instance-id>/runs/<run-id>/record.json` for execution identity, provenance, attempts and the final result
- `.devflow/state/instances/<instance-id>/runs/<run-id>/attempts/<attempt-id>.log` for append-only task-attempt output
- `.devflow/state/instances/<instance-id>/runs/<run-id>/prompts/` for pending/completed prompt metadata and transient answers
- `.devflow/state/instances/<instance-id>/runs/<run-id>/cancel.request` for scoped cancellation
- `.devflow/state/instances/<instance-id>/payload-schema/` for password-free Payload schema-push fingerprints
- `.devflow/execution.lock` for cross-process execution admission; never unlink this lock file during operation
- `.devflow/execution-owner.json` for owner identity and retained recovery evidence
- `.devflow/state/instances/<instance-id>/daemon.json` for daemon transport metadata, independent of execution snapshots

Daemon state is also per worktree. Instance loading combines the execution snapshot with `daemon.json`, the sole daemon control record. These records expose:
- the per-worktree daemon PID and start time from `daemon.json`, exposed by status under `daemon`
- service task PIDs when the supervised service is an operating-system process; managed resources such as database containers have no host PID entry
- the daemon log path

The engine, not the CLI or persisted PID registry, owns live service handles. Each daemon active run therefore carries an `engine.LifecycleController`. Task-scoped stop/restart commands are serialized through the engine loop, which verifies a monotonic service generation and readiness before returning. Late `Wait` results from a replaced handle are ignored by generation. Watch mode monitors every current generation after readiness, so an unexpected Delve/service exit becomes terminal status without tearing down independent services. Direct OS process termination remains only the recovery path when no live owning engine exists; `stop --all` remains the complete cleanup boundary.

Execution admission is deliberately conservative: one executor owns a canonical worktree at a time, regardless of project or target. `internal/execution` uses nonblocking OS file locking plus an owner-only marker. Direct CI, daemon execution, cache-key preparation and local cache/stamp invalidation participate. The lease spans configuration, environment/port/state changes, task execution, cleanup, temporary-env restoration and CI repository finalization. Engine callers borrow only a valid enclosing lease for the same worktree; otherwise the engine acquires its own. Existing parallel DAG scheduling remains inside that ownership boundary.

Daemon admission and stop/replace/retarget/invalidate transitions have a separate transition mutex. Foreground execution and lifecycle readiness waits release it; status, cancellation and prompt responses remain available. Run/action admission uses cancellable lock waiting and rechecks a queued run's cancellation marker before stopping the current owner. A monotonically increasing selection generation prevents a completed action from relaunching over newer operator intent. Stop timeout preserves the active owner. The active completion signal is closed only after environment restoration, lease finalization and retained-result publication. Starting or refreshing daemon control metadata never rewrites `instance.json` or `runtime.env`.

`ServiceHandle.Stop` must both succeed and leave `Alive()==false`. Failed cleanup retains the handle/process identity, reports degraded state, and marks ownership as requiring recovery. The OS lock remains held through final persistence; releasing it retains the marker on incomplete cleanup. Owner process exit alone does not authorize replacement: explicit stop-all recovery must reconcile known resources, and unresolved resources remain conflicts. This is cooperative Devflow ownership, not a sandbox for arbitrary external commands or a scheduler for shared external databases across worktrees.

Task cache storage is global for the user:
- `<os.UserCacheDir()>/devflow/cache`

Entries are namespaced inside that physical cache root:
- `entries/<project-cache-namespace>/<sha256-of-task-name>/<fingerprint-key>/`

Task directory names are fixed-length lowercase SHA-256 digests on every OS.
Logical task names such as `shared:generate` stay unchanged in manifests and JSON;
they must not become Windows filenames or alias other tasks on case-insensitive
filesystems. Load and listing verify that each manifest's task matches its
directory identity; invalidation and GC use the same mapping. This is the current
layout only: disposable older task-cache entries are rebuilt, not migrated.

Projects can implement `CacheNamespace() string`; otherwise the project name is used. This keeps one cache folder on the system while avoiding accidental collisions between project adapters. Resolving an individual task as a synthetic target preserves the project's cache namespace, so direct task commands and declared targets share the same cache entries.

Repo-shared coordination state for sibling git worktrees still lives under the Git common dir from:
- `git rev-parse --git-common-dir`

Current shared paths:
- `<git-common-dir>/devflow/state/ports.json`

Global coordination state that is not repo-specific still lives under the user cache directory:
- `devflow/state/instance-index.json`

Instance resolution reads this atomically published index before requesting a
writer lock for an existing worktree. A matching canonical path needs no
rewrite. First registrations and repairs acquire the lock with the operation
context and read again under the lock to preserve unrelated entries. A canceled
registration may leave local instance state. The next resolution repairs the
missing entry.

The daemon Unix socket lives in a short per-user temp directory such as `/tmp/devflow-daemon-<uid>/<instance-id>.sock`. It is intentionally not stored under deeply nested worktree paths because Unix socket path length limits are easy to hit on macOS. Request/response clients acknowledge each terminal response after decoding it, and the daemon waits for that acknowledgment with a short bound before closing the connection. The bound prevents an unresponsive caller from holding a connection indefinitely. This delivery handshake prevents Windows Unix-domain sockets from dropping an immediate final response when the server closes directly after writing it.

Client cancellation closes blocked socket I/O even when the context has no deadline. Server shutdown also closes connections waiting for requests, and an idle observer disconnect unregisters its subscription without waiting for another event. Disconnecting a caller does not change daemon ownership of active workflows.

This split keeps runtime logs and instance state local to the worktree, keeps task cache globally reusable, keeps port allocation coordinated for sibling git worktrees, and keeps socket paths short enough for real terminals and test worktrees.

Structured state files and `runtime.env` are replaced through unique temporary files in the same directory so a failed or concurrent write cannot expose a partially truncated destination. Same-destination replacements are serialized within a process. On Windows, the final `MoveFileEx(..., REPLACE_EXISTING)` operation and JSON readers both retry bounded transient access, sharing, and lock violations because concurrent daemon/engine operations and file scanners can briefly hold the destination. The existing destination is never removed first, so readers still see either the old complete file or the new complete file. On Unix-like systems these persisted files are owner-readable/writable only (`0600`), because instance JSON and runtime env can contain local database credentials or other sensitive development values. This is local hardening, not encryption.

Instance resolution creates state only when `instance.json` is absent. Unreadable or malformed existing state returns a contextual error and preserves both that file and `runtime.env`, so a recovery attempt cannot silently discard persisted configuration or service references.

Task, daemon, TUI, and event-stream log files are also created and repaired to owner-only `0600` permissions on Unix-like systems. They can contain command output, errors, or panic data derived from runtime configuration and must not default to group/world-readable files.

### Run identity and retained evidence

`instance.CreateRun` allocates an instance-bound, monotonically increasing run ID before execution; `ClaimRun` permits exactly one executor to claim a queued record. Every task attempt receives a separate random identity, including finite work and cache lookups. Run and attempt IDs propagate through runtime callbacks, node status, events, log selection, prompts and results. The action result uses its task execution's run ID. A successful action's development relaunch receives a new run ID and does not inherit the completed action's deadline or cancellation.

Attached daemon runs and actions publish a queued record before waiting for admission, so they can be inspected and canceled while another transition is in progress. Detached admission allocates a record only when it starts a new execution; an idempotent ensure request returns the existing run ID. Its admission wait honors cancellation/deadlines, but has no separately cancelable run ID before acceptance. Detached readiness compares both run ID and target, preventing an earlier successful run of the same target from satisfying the new launch.

The instance status snapshot remains the current development view. Retained records identify target, mode, timestamps, owner PID, graph digest, compiled executable digest, task input/cache keys already computed for execution, whether each attempt executed callbacks, cache reuse, outcomes and bounded failure excerpts. These describe the observed execution and do not establish freshness after later edits. Adapter callbacks and environment values are not serialized as provenance. Task logs are created once per attempt and appended; starting a later attempt selects another path instead of truncating historical output.

Engine sessions serialize attempt/status evidence updates across parallel tasks. Final records are written atomically after execution cleanup. Enclosing operations use `Request.DeferCompletion` so daemon environment restoration and direct CI repository finalization can contribute to the same terminal result. The per-instance run-store file lock serializes record changes, cancellation, prompt responses and pruning; it is never held across task execution or prompt waiting.

Only the new attempt may publish its starting state; manual service restart must
not briefly rewrite the completed predecessor before allocating that identity.
Engine and daemon completion normalize the caller-visible success/error after
the final persistence attempt, including failed reads or writes. Direct CLI text
and JSON both wait until enclosing completion has contributed its outcome.

Compact `api.ExecutionView` values are presentation-only copies made by
`internal/cli`; engine/daemon/store records stay full. The CLI validates details
and progress flags before bootstrap and derives exact counts before sampling.
Run/status service counts come from service/debug-service nodes regardless of
PID; unready means the snapshot lacks running state or readiness. Flush keeps
its live service probes authoritative, without adding node counts again.
Diagnostic text is bounded; operational identifiers are exact or omitted with
truncation metadata, never shortened into another task or path. Final error
presentation applies the same bound even before a result exists. Quiet progress
uses only the progress writer/subscription boundary: replacing the CLI's stderr
would hide final diagnostics from a Windows bootstrap child.

### GitHub presentation and completed attempt output

`internal/cli/github_presenter.go` selects a finite-CI presentation from the
invocation's literal `GITHUB_ACTIONS=true`. It never selects execution mode or
changes graph admission, scheduling, service supervision or ownership. Its
collector drains the existing lossless event subscription without touching the
output writer. One renderer owns stderr and a fixed 128-entry queue holds only
bounded progress text and attempt references. Overflow defers live updates to
final retained-record reconciliation; identities deduplicate by run/task/attempt,
not task name. Memory scales with identities and existing evidence, not log volume.

The invocation's literal `RUNNER_DEBUG=1` enables extra diagnostics within this
GitHub CI presentation. The resolved runner signal is authoritative; raw
`ACTIONS_STEP_DEBUG`/`ACTIONS_RUNNER_DEBUG` settings are not process-level fallbacks.
`github_debug.go` selects bounded event metadata without copying prompt payloads,
environment maps or command arguments. Debug messages share the renderer queue
and output ownership; attempt metadata and exhaustive final node/cache details
are reconciled from existing evidence after cleanup. Runtime/adapter bootstrap
emits its own debug preparation messages before handoff. All debug commands
sanitize embedded workflow markers, respect quiet progress, and leave JSON,
scheduling and retained evidence unchanged.

Grouped completion titles replace standalone `done` and cache-miss progress;
states-only output retains both. Attempts persist `cacheOutcome` from the node's
recorded cache decision so live completion and final reconciliation use the same
evidence. A computed key or executed callback alone cannot establish a cache miss:
stamp tasks also have both.

`task_attempt_finished` carries a copied `TaskAttempt` with `logsComplete=true`.
Terminal-looking node state alone cannot establish this boundary. The engine
tracks callback return, asynchronous readiness callback return, resource exit and
registered `ServiceHandle.Wait` completion. The attempt counts both startup
and flush readiness probes before launching their goroutines. A canceled probe
can still write diagnostics. Returning late cannot rewrite the terminal run.
Events publish outside engine locks.
Completed attempt records stop following subsequent node mutations. Existing
StartedAt/FinishedAt remain execution timing; output draining/replay does not
redefine them. Service cleanup stops the batch before starting one shared
five-second output drain for its confirmed exits. Process grace and forced
termination can consume five seconds before the last writer returns from
`Wait`. A stalled `Wait` or readiness callback can leave
`logsComplete=false` without extending output drainage indefinitely or producing
fabricated completion. Arbitrary adapter `Stop` implementations retain their
existing contract; this budget does not interrupt them. Callbacks returning after
finalization do not rewrite terminal evidence.

The renderer uses bounded `internal/logstream.Stream` reads (including its 4 MiB
line limit) and never replays within the event collector or task callback. Service
readiness stays live progress; a completed service attempt follows stop/exit and
writer drainage. After engine cleanup and collector shutdown, CLI finalization
commits repository/evidence results before joining the renderer, reconciling
unseen attempts and emitting the bounded final table/step summary. Incomplete
output is explicitly a finite file snapshot, not proof that a writer finished.

`github_format.go` owns ordinary group commands, deliberate failure annotations,
inert child-marker rendering and escaped summary cells. JSON values keep their
decoded content while escaping legacy runner markers in finite GitHub output;
machine log/watch streams retain their own contracts. Output errors remain
presentation diagnostics. Raw attempt files and cursor behavior are unchanged.

The execution owner emits `run_finished` after terminal evidence is durable; a deferred engine leaves that publication to its owner. Daemon completion includes cleanup failures and uses the same success/error as the retained result. A request-scoped event stream detaches and drains its queued events before sending the terminal response, which ends the client's read loop. Live daemon subscribers remain best-effort and do not block task execution.

Retention targets 100 completed runs, seven days and 64 MiB of completed record/log data. Completed-run pruning runs before the current terminal result is committed, so retention failures are included in that immutable result (`retention_failed`). The newly completed result can put evidence over the count/age/byte thresholds until the next pruning pass.

Pruning first renames a completed run into a hidden retirement directory; a blocked rename preserves its published record, and failed physical deletion leaves hidden data retried by later pruning. Retired IDs return `run_expired`; following a retired attempt stops with that error. Active/interrupted records and pending physical cleanup can exceed the retention budget. The issued-ID watermark distinguishes expired from unknown IDs without per-run tombstones. No old state or log-path reader is retained.

CLI log selection resolves a current or retained attempt once. Current selection takes the pathname and run/attempt identity from one status snapshot, preventing a concurrent restart from labeling old bytes with a newer identity. `--follow` remains on that selected append-only file; it does not jump to another attempt after a restart. The TUI can select the latest path from refreshed node status independently.

Finite JSON pages in `internal/logstream` bind an opaque cursor to instance, run, task, attempt, native file identity, observed size, byte offset, and a digest of up to 4 KiB preceding that offset. The CLI resolves retained records from that identity and never treats a cursor as an authorized filesystem path. Page reads and their verification reread are bounded by the requested source-byte limit, with a 1 MiB maximum; JSON escaping may expand the serialized text. Cursor tokens are bounded to 8 KiB on input and output. Windows file identity uses volume/file indices; Unix uses device/inode identity. Replacement, observed shrinkage, changed anchor bytes, or an observed in-page rewrite requires an explicit reset, while retirement reports expired evidence. The reader closes each page's handle and rechecks run retention before returning it.

Page text preserves partial lines and complete UTF-8 characters. An unfinished character at a running attempt's end stays unconsumed until a later read; malformed terminal evidence fails instead of polling forever. Retrying one cursor rereads the same offset and may include newer appends after an earlier short page; advancing to the returned cursor continues without a gap. No cursor switches to a newer attempt. These guarantees rely on append-only attempt ownership and immutable completed logs. Bounded observations cannot identify every external rewrite, including an unseen truncate-and-regrow that preserves the checked bytes. See [CLI log contracts](cli.md) for flags, page fields, and structured reset/expiry errors.

`runs cancel` writes only the named run's marker. Direct and daemon owners observe that marker through their execution contexts; a completed ID returns `run_not_active` and never targets the newer instance owner. Acceptance confirms a cancellation request, not completed cleanup. Explicit operation deadlines reach queued/running/waiting execution, while cancellation of a status, flush or log observer only ends its wait. Cleanup retains its bounded independent context and existing execution-recovery rules; an uncooperative callback cannot be killed safely in-process.

Flush coordination is per instance:
- `flush/requests/<request-id>.json` records the requested sync point
- `flush/sync/<request-id>.sync` is the file-watcher sentinel
- `flush/acks/<request-id>.json` stores the final `FlushResult`
- `flush/watch.ready` records completion of initial watch execution and reconciliation, and is removed when that watch exits

Daemon readiness uses the active execution's in-memory channel, closed immediately after the observer captures its baseline. The marker is useful for direct engine consumers and diagnostics; it does not identify a daemon watch generation.

## Runtime Env

Instance env is now explicit and layered:
- persisted values from the prior instance state as a recovery baseline
- optional `.env` values and adapter defaults from `ConfigureInstance`
- values from the invoking process for env keys explicitly used by the project
- devflow-managed instance overrides such as IDs, ports, and database connection values

The important rule is precedence:
- dotenv/adapter values are defaults
- an explicitly set CI or shell value wins for declared task input env, required env, or another project-configured env key
- devflow-managed runtime values win last

Devflow deliberately selects only project-relevant process variables instead of persisting the entire caller environment. That allows projects to keep normal local app settings in `.env`, lets CI override those defaults, and still ensures launched processes point at the correct per-instance Postgres runtime and leased ports.

`project.LoadOptionalDotEnvInWorktree` owns missing-file fallback for builder and
custom adapters. A relative file absent from a linked worktree is read at the same
Git-root-relative path in its main checkout. Existing local files mask fallback,
including empty files and broken symlinks; read/parse errors remain errors. This
changes only configuration defaults, leaving env precedence, instance identity,
state writes and process environment ownership intact.

Discovery uses Git's NUL-delimited worktree listing, whose first record identifies
the main checkout, and validates that the candidate is an actual checkout rather
than metadata. It does not derive a checkout from the common Git directory.
Bare repositories, unavailable Git/main checkouts and paths outside the Git root
have no fallback. Git discovery has a shared five-second budget and ignores
inherited repository-routing variables so it stays bound to the selected directory.

Instance env is persisted under `.devflow/state` so daemon execution, status, and relaunches can recover the same runtime configuration. Do not treat it as encrypted secret storage. Adapters should avoid storing long-lived production secrets there, avoid logging full env maps, and override runtime values such as `PORT` for unit-test tasks when those tests should not inherit the service runtime port.

## Service Supervision Boundary

The engine supervises `project.ServiceHandle`, not only child processes. A handle reports liveness, waits for termination, stops idempotently, and may expose a host PID. `Runtime.OnServiceHandle` is the single registration callback for both command processes and PID-less resources. `process.Handle` implements that contract for command-backed services. Concurrent calls to its `Stop` method join the same bounded terminate/kill operation; a context watcher cannot make engine cleanup return before the child has been reaped. Engine-managed resources can return PID `0`; the engine retains their in-memory handle for readiness, flush health, watch restarts, CI cleanup, and attached-run shutdown without persisting a false OS-process reference.

`process.CommandSpec.GracefulStop` lets an adapter supply a protocol shutdown request instead of the initial OS termination signal. It must honor its context; the request and subsequent exit/output drainage share the configured grace period. Failure or expiry escalates to the existing OS kill and bounded reap wait. The process layer stays protocol-agnostic, and unsuccessful cleanup still retains engine ownership.

Database adapters use `database.Manager.StartRuntimeService` for this path. It ensures the container, follows stdout/stderr through the Docker Engine log API, waits for container termination through the Engine API, and stops the container through the Engine API. Adapters register the returned handle with `Runtime.RegisterServiceHandle` and route its log callback through `Runtime.LineEmitter`. A wrapper process running `docker logs -f` is neither required nor permitted by the managed-database portability contract.

## Watch Cascades

Watch mode uses task inputs as the file-change interface:
- `Inputs.Paths` matches exact relative paths and descendants
- `Inputs.Files` matches exact relative files
- `Inputs.Dirs` matches relative directories and descendants
- `Inputs.Globs` matches slash-normalized glob patterns, including `**`
- `Inputs.Ignore` can suppress matching paths

Glob expansion for fingerprinting and validation remains worktree-relative, but it does not need to scan the whole worktree for a prefixed pattern. `internal/pathspec.ExpandGlob` walks the longest leading sequence of literal directory segments before the first segment containing `*`, `?`, or `[`. For example, `backend/internal/**/app*.sql` starts at `<worktree>/backend/internal`, while `*.go` and `**/*.go` still start at the worktree root. Candidates remain relative to the original worktree and slash-normalized, and `WalkDir` ordering and directory-symlink behavior are preserved. Missing prefixes produce no matches; relevant-subtree errors still propagate. Absolute, volume-qualified, and parent-relative patterns are rejected before traversal. This optimization has no persistent index, path exclusions, or project-specific directory knowledge.

When a file batch arrives, the engine:
- finds directly affected tasks in the selected target closure
- expands through the downstream task graph using watch restart policy rules
- prunes tasks that cannot run in watch mode, such as warmups without `AllowInWatch` and services with `RestartNever`
- adds services marked `RestartAlways` so they restart on any watch cycle that affects the selected target
- preserves dependency barriers while pruning

The dependency-barrier rule is important: if an intermediate candidate is blocked from the watch cycle, its downstream candidates are blocked too. Downstream tasks must not run in advance against stale intermediate outputs just because they are also reachable from the changed task.

Normal ready-queue scheduling still applies to the final rerun set, so included downstream tasks become runnable only after included upstream dependencies finish or restore from cache. A changed task excluded by watch policy, or a downstream task blocked behind it, remains unresolved for flush. Its previous `done` or `running` state does not establish freshness. Flush reports `watch_restart_required` until that task executes successfully or the target is explicitly restarted; repeated flushes do not clear the condition.

Ignore semantics are shared by watch matching and fingerprinting:
- paths are slash-normalized before matching
- glob-style matches use exact path matching
- a non-glob directory pattern also suppresses descendants by path prefix
- for directory inputs, ignore patterns are checked both root-relative and relative to the input directory
- for explicit file inputs, root-relative ignore patterns can suppress that file from both watch matching and fingerprinting

This lets adapters use either `internal/storage/sqlc` or `sqlc` to ignore generated files under `Inputs.Dirs: []string{"internal/storage"}`. `devflow graph affected --files <path> --explain --json` exposes which input matched or which ignore pattern suppressed a file.

New user-facing adapters should normally use the builder API, where `Inputs("path")` populates `Inputs.Paths` and `project.Glob("internal/storage/**/*.sql")` populates `Inputs.Globs`. The `Files`/`Dirs` fields provide explicit file and directory declarations in the lower-level task representation.

Current service restart policy meanings in watch mode:
- `RestartNever`: never restart from file-change cascades
- `RestartOnInputChange`: restart only when the service is in the affected downstream slice
- `RestartAlways`: restart on every watch cycle that has at least one directly affected task in the selected target

## Flush Readiness Gate

`devflow flush [target]` captures the daemon's active watch, verifies its project and target, and waits for that execution's observer baseline before publishing a request and sync sentinel. This applies both when flush starts watch and when a watch is already starting. Request publication is serialized with daemon transitions. Readiness and acknowledgement waits honor the request context and timeout, and a stopped or replaced watch fails with `watch_stopped`, including replacement by the same project and target. There is no fixed readiness sleep or sentinel-retouch loop.

Cancellation classification follows the typed cause across admission, observer establishment and acknowledgement. A deadline that expires before watch starts still reports issue `timeout` and `timedOut=true`; a canceled caller reports `canceled`. The phase that notices cancellation does not turn it into a generic watch-start failure.

The watcher normally ignores `.devflow`, but explicitly observes the flush sync directory. The engine separates sync files from task inputs and retains their request IDs while reconciling changes:

1. Take a fresh watcher snapshot and consume queued, debounced, and newly discovered changes.
2. Run the eligible affected task slice, then repeat the fresh scan so edits during execution are processed.
3. Evaluate target health when no rerun remains, then scan again to catch edits during readiness probes.
4. Write acknowledgements only when that final scan reports no outstanding changes. Sync-only requests still receive health evaluation.

Observation starts before the initial DAG, and startup passes through the same reconciliation loop. Successful flush therefore accounts for observable declared-input edits during initial execution and subsequent rebuilds; an old successful node snapshot alone cannot satisfy the gate.

`FlushResult.synced=true` means the observer processed the synchronization request and produced an acknowledgement. Only `success=true` establishes the selected target's freshness and health under its declared watch inputs and policies. Health requires:

- no unresolved task excluded by watch policy
- once, group, and warmup tasks in `done` or `cached` state
- services in `running` state with a live registered handle; process-backed handles also require a live host PID
- passing service readiness hooks when defined

For a watched service with `BeforeRun` and a readiness hook, capture the
effective task environment before the first probe. Keep that copy in memory
on the attempt. Each flush probe receives a fresh copy so it checks the
same endpoint without repeating setup or changing later probes. Removing
the service clears the snapshot even if a log writer is still draining.

Services outside the selected target closure do not participate. Unhealthy in-chain services produce `service_unhealthy`; flush does not automatically restart them. Policy-blocked work produces `watch_restart_required` even if its old node state and service probes still look healthy.

An enumerated child disappearing during a scan is ordinary input deletion. Permission errors and non-directory ancestors remain scanner failures and trigger watch cancellation and cleanup.

The boundary is the polling observer's final scan of declared inputs, not an atomic filesystem snapshot. Metadata-preserving edits, transient changes entirely between scans, and undeclared inputs are outside this guarantee. Flush also does not execute tests omitted from the selected target.

## Pipeline Validation

`devflow validate <target>` is a direct, finite verification surface. It does not use the worktree daemon, task cache, or task stamps, and tasks receive `Runtime.Mode == api.ModeValidation` together with `DEVFLOW_VALIDATION=1` and the selected `DEVFLOW_VALIDATION_MODE`.

The engine and validator call `internal/taskexec.Run` for the same callback sequence: `BeforeRun`, then `Run` when defined. A hook failure stops that sequence; a finite task implemented entirely through `BeforeRun` still executes. When a hook exists, the helper clones the runtime value and its `Env` map, and both callbacks receive that task-local runtime. The instance pointer and adapter globals are not cloned. The helper returns the effective runtime so engine service readiness can observe hook-provided values. Cache/stamp admission, scheduling and readiness remain engine concerns; sandbox projection, output checks, prompt rejection and finite-task resource cleanup remain validation concerns.

Artifact validation uses one disposable worktree and a deterministic dependency order. Before each finite task, Devflow resets that sandbox and materializes only:

- the task's declared worktree file/path/dir/glob/filtered inputs, with normal ignore rules
- declared outputs archived from the task's transitive dependencies

Devflow compares filesystem snapshots around both callbacks, including final hook writes when a hook fails, reports final file changes outside the task's declared output paths, verifies every declared output exists with the requested file/directory type, and archives only declared outputs for downstream tasks. Captured task logs include hook diagnostics. This proves that the explicit worktree inputs plus dependency outputs are sufficient for the observed run. It cannot prove that every declared input is necessary, observe a temporary file created and removed entirely during the task, or trace resources outside the sandbox.

Order validation enumerates every topological ordering of the selected target closure. Each ordering starts from the same reset copy of the source worktree with `.git`, `.devflow`, and non-in-place declared outputs removed. Tasks execute one at a time with cache/stamp bypass. Every order must finish successfully, produce all declared outputs, and yield the same final declared-output content/type/mode snapshot as the first successful order. This catches undeclared dependency edges as well as order-dependent artifact generation.

Exhaustiveness is a contract, not a best-effort label. The command enumerates up to `--max-orders` (default 1000) before running permutations. If the graph has more valid orders, it runs none of them, returns `complete=false`, and asks the caller to raise the bound. It never reports a sampled prefix as successful exhaustive validation.

Validation only accepts target closures without service or debug-service tasks because those tasks do not finish one by one. `.git` and `.devflow` are reserved sandbox paths, absolute/escaping declarations and worktree-root outputs are rejected, and overlapping outputs from different tasks are rejected as ambiguous ownership. The shared projection copier preserves relative symlinks whose fully resolved targets remain inside the selected source projection and rejects absolute, escaping, or externally resolving symlinks; it never expands a pnpm-style internal link graph by dereferencing it. Directories remain writable while children are copied and receive their source permissions only after the subtree is complete. Copy operations honor cancellation, report progress, and cleanup first repairs restrictive copied permissions without following symlinks.

Validation does not invoke service readiness or `AfterReady`. An interactive prompt from either task callback fails immediately. If a finite task registers supervised handles, validation rejects the task and attempts to stop every registered handle, including handles registered before a hook fails or returns cancellation. Stop errors and a handle remaining alive after a successful `Stop` are included alongside the original callback error; validation does not claim to have cleaned a resource that failed to stop.

Artifact validation formerly copied each dependency's declared outputs from the active sandbox into a separate archive tree. That made the projection and archive two simultaneously expanded copies. The artifact lifecycle now transfers those outputs into validation-owned holding directories with same-filesystem renames, checks them back out before consumers run, and transfers the next outputs back after execution. This preserves isolation without writable hardlinks, avoids a second full materialization on filesystems with or without reflinks, and bypasses the normal persistent task cache. A single validation-wide budget counts every projection, snapshot, and output-transfer phase instead of resetting per copier call. It records cumulative files/logical bytes, current and peak validation-specific logical bytes, measured current/peak allocated filesystem bytes on Linux/macOS, phase timing, and remaining limits; Windows reports the physical-measurement flag as false while retaining exact logical metrics. Before materialization it checks available space against a safety reserve; limit failures return structured phase/resource/observed/limit data and cleanup makes restrictive partial trees removable. Task-defined effects outside `Runtime.Worktree`—databases, networks, absolute paths, global tool caches, and processes not registered as services—are not isolated, so users should validate finite, side-effect-safe targets.

## Interactive Commands

Devflow should treat subprocess interactivity as an exception, not the default execution model.

Policy:
- normal `run`, `watch`, and boot targets should be non-interactive
- adapters should prefer explicit non-interactive flags such as `-y`, `--yes`, `--force`, or `CI=1` where that is safe
- if a task would require a destructive or ambiguous choice, the adapter should model that as an explicit action or separate target instead of letting the process block on stdin

This keeps DAG execution deterministic and prevents background runs, detached daemon execution, and watch mode from hanging on hidden prompts.

### Prisma-Specific Rules

Prisma needs special handling because its CLI mixes normal migration application with authoring and reset flows.

Rules:
- normal startup flows should not depend on interactive `prisma migrate dev`
- normal DB prep should restore a snapshot, then apply the known remaining migrations non-interactively
- creating a new migration should be a separate explicit operator action because it requires a provided migration name
- destructive reset should be a separate explicit operator action and should not happen implicitly during boot

Recommended command usage:
- create a named migration:
  - `prisma migrate dev --name <name>`
- create the migration without applying it yet:
  - `prisma migrate dev --name <name> --create-only`
- reset only when the user has explicitly chosen reset:
  - `prisma migrate reset --force`

Important limitation:
- from Devflow's perspective, `prisma migrate dev` is still not fully deterministic in drift/reset scenarios, because Prisma may still require an operator decision

Design implication:
- migration authoring and reset flows belong in explicit commands, TUI actions, or future interactive task support
- normal boot/watch targets should stay on the snapshot-plus-replay path instead of relying on Prisma prompts

### Implemented Interactive Prompt Path

Devflow now supports prompt-driven finite commands and supervised services without blocking invisibly in detached mode.

Tasks declare expected prompt patterns and typed confirm/text/select questions through `process.CommandSpec`. Alternate `Patterns` and `Repeat` handle repeated questions. The engine allocates prompt identity bound to run, task and attempt; subprocess-local counters do not identify public prompts. Pending metadata is persisted and exposed through events, status, `runs show` and `prompts list`, so reconnecting clients can recover a waiting question.

Headless execution defaults to `fail`: a detected question ends with `interaction_required`, closes the diagnostic prompt and cleans up. Explicit `--headless wait` permits typed responses until the earlier of the operation deadline and the five-minute prompt wait limit; it never chooses an answer automatically. The TUI explicitly opts into waiting. Known action inputs remain the preferred unattended path.

`prompts respond` and the TUI submit the complete run/task/attempt/prompt identity plus exactly one typed answer. The shared run-store lock rejects mismatched, duplicate, expired, canceled or completed responses, including a cancellation that arrived before the execution owner observed its marker. Admission also requires a live recorded owner; missing/exited owners cannot create, receive or consume answers. Listing derives non-answerable prompt state without finalizing interrupted execution. Answers exist only in transient owner-only files, are consumed once and are deleted during prompt closure. Cancellation erases undelivered answer files under the same lock, including already-answered metadata and retried cancellation requests. This proves input closure, not cleanup of external resources. Secret answers never enter ordinary prompt metadata, result documents or interaction events; adapters must still avoid echoing them in subprocess output. Accepted answers are written to subprocess stdin and produce an `interaction_answered` event without the answer value.

`CommandSpec.Terminal` gives a child an owned PTY/ConPTY. `ParsePrompt` lets adapters recognize dynamic menus from at most 64 KiB of output after a 100 ms quiet period and encode exact input bytes. Literal prompt specs still work. Timer generations and reader completion prevent stale callbacks; secret suppression applies to both paths. This is structured interaction with declared tools, not a general terminal attachment.

Select prompts retain ordered `choices`; responses carry one zero-based `choice` index. `cancel` stops the interaction with `interaction_cancelled`. Service startup pauses its readiness budget only while that attempt has a pending operator question, and cannot commit `AfterReady` during that wait. Flush reports the waiting service as unready. Other attempts, operation deadlines and prompt expiry remain independent.

## Required CLI Installation

Adapters define required command-line tools together with platform-specific install scripts.

`RequiredCLIs()` is the project-level catalog at the engine boundary. Adapters normally populate it through `project.Builder.RequiredCLIs` or `RequiredCLI`. Builder command tasks automatically select a matching catalog entry when the command name matches it. Tasks and targets select from that catalog with `RequiredCLIs`, allowing target-scoped commands to avoid over-reporting tools that belong only to unrelated flows. Direct task execution uses the same catalog through its synthetic target.

Current shape:

```go
type RequiredCLI struct {
    Name        string
    Command     string
    Description string
    Install     map[string]InstallScript
}

type Task struct {
    Deps         []string
    RequiredCLIs []string
}

type Target struct {
    RootTasks    []string
    RequiredCLIs []string
	RequiredEnv  []string
}
```

Semantics:
- required CLI status is determined by checking whether the command is available on `PATH`
- `devflow doctor` checks the full project required CLI catalog when no target is selected
- `devflow doctor --target <target>` checks only CLIs required by the target and its task closure
- `devflow clis status/install --target <target>` use the same scoped selection
- `RequiredCLIs` entries may reference either required CLI `Name` or `Command`
- `clis install` only runs installers for commands that are currently missing
- after an installer runs, Devflow re-checks that the command now resolves
- install scripts are selected by platform (`darwin`, `linux`, `windows`, or `unix`)
- `Builder.RequiredEnv(...)`, `TaskBuilder.RequiredEnv(...)`, and target `RequiredEnv` metadata declare values that must be non-empty
- target-scoped doctor checks only required env from the target/task closure, plus project-wide requirements
- `doctor --strict` prints the normal text or JSON result and exits nonzero when a CLI or env check fails

This keeps required CLI policy adapter-defined while giving the core CLI a stable install surface for humans, CI, and agents.

## Database Isolation

The chosen direction is now full per-worktree separation for local databases:
- one Postgres container per worktree instance
- one dedicated host port per worktree instance
- one dedicated Docker volume per worktree instance

The new `pkg/database` package provides the runtime primitives for that model:
- derive deterministic per-instance container and volume names
- ensure the container is running, recreating stale containers whose published host/container port mapping or configured image no longer matches the selected instance while preserving the volume
- wait for readiness via `pg_isready`, host-port readiness when the DB instance has a host, and a successful container-loopback TCP `psql` probe against the exact configured database; forcing TCP avoids mistaking the official image's socket-only bootstrap server for the final runtime
- stop or destroy the runtime
- snapshot and restore the Postgres data volume with the sidecar image persisted in instance/manifest state
- inspect Prisma schema/migration state and choose the nearest cached migration-prefix snapshot

The default runtime images are `postgres:16.14` and `alpine:3.24.1`. Both are official multi-architecture images, and no platform override is added, so Docker selects native `linux/arm64` images on Apple Silicon and native `linux/amd64` images on x86 hosts. Low-level `Config.ContainerPort` and `Config.SidecarImage` values must survive into persisted `api.DBInstance` state; snapshot/restore and readiness must use those persisted values instead of silently falling back to package constants.

Managed database operations use the official Docker Engine Go client, not `docker` command subprocesses. Endpoint resolution follows Docker precedence in-process: `DOCKER_HOST`, `DOCKER_CONTEXT`, the Docker config's `currentContext`, then the platform default. Docker's context transport supplies Unix sockets, Windows named pipes, TCP/TLS, and SSH context support. The native Windows default is `npipe:////./pipe/docker_engine`; macOS and Linux use the selected context or Unix socket. The Docker executable is therefore not a managed-database prerequisite, although a reachable Engine (normally Docker Desktop on macOS/Windows) still is.

Long-lived database service supervision uses the same client. `StartRuntimeService` follows multiplexed container stdout/stderr and waits for container exit through Engine API streams, returning a PID-less `project.ServiceHandle` that the engine can stop and health-check. After a normal exit, the follower drains the Engine log response to EOF so buffered final frames are not lost; cancellation and Engine wait errors close the stream to unblock it. `Manager.ExecSQL` provides structured in-container `psql` execution for lower-level migration adapters. Together they remove adapter-owned `docker info`, `docker logs`, `docker exec`, and wrapper-shell shutdown paths while preserving task logs and typed log events.

`database.PostGIS(name, postgresVersion)` is a persisted database flavor and PostgreSQL-major contract, not an adapter-specific image override. Supported majors are 16, 17, and 18. Runtime image resolution uses Docker engine architecture because that is the platform which executes the container. On amd64/x86_64 it resolves to `postgis/postgis:<major>-<postgis>` (`3.5` for PostgreSQL 16/17 and `3.6` for 18). On arm64/aarch64 it resolves to `devflow/postgis:<major>-bookworm-postgis3-arm64-v1`, built from `postgres:<major>-bookworm` with matching package names through the Dockerfile embedded from `pkg/database/docker/postgis-arm64.Dockerfile`. The generated image tag includes both the PostgreSQL major and recipe revision so version/recipe changes reconcile stale containers without aliasing the image cache. Explicit `Config.Image`/component `Image(...)` overrides architecture selection but still requires a matching supported major. Readiness includes idempotent `CREATE EXTENSION IF NOT EXISTS postgis` in the configured database.

PostGIS volume identity includes `-pg<major>` so changing the parameter cannot attach an older physical cluster to a newer PostgreSQL server. Versions 16 and 17 mount their named volume at `/var/lib/postgresql/data`; version 18 mounts at `/var/lib/postgresql`, following the official image's breaking `PGDATA`/`VOLUME` layout change. Existing containers are reconciled when the named volume or destination differs. This is isolation, not a major-version migration facility; use logical dumps or an explicit `pg_upgrade` flow to carry data forward.

Volume snapshots are physical Postgres cluster archives. Snapshot and restore stream tar data through the Engine container archive API and gzip locally; they do not expose host paths to a sidecar bind mount. This removes host-path syntax and sharing differences between Unix, Docker Desktop, and Windows. Snapshot keys must be one directory name rather than an absolute, nested, or parent-relative path; validate them before any Docker call or filesystem removal. Snapshot manifest version 3 records the resolved Docker image, its OS/architecture, and the PostgreSQL major when configured. Managed Prisma/migration restore treats manifests without required platform/version metadata, manifests whose platform or PostgreSQL major differs, and manifests produced by another resolved image as cache misses before any container or volume is destroyed. This protects Intel-to-ARM moves, Postgres-to-PostGIS flavor changes, and custom-image aliases reused across PostgreSQL majors. Direct `RestoreSnapshot` returns `ErrSnapshotIncompatible` for the same conditions. Do not turn `.devflow/db-snapshots` into a cross-machine data transfer format; use logical dumps for that purpose.

Engine control-plane calls such as inspect, create/start, stop, and remove are bounded by short context deadlines. Cold image acquisition is resolved explicitly with image inspection plus a separately bounded long Engine pull; do not let a first-machine image download happen implicitly inside the short container-start deadline. Image builds and streaming snapshot/restore work use the longer data deadline. Context cancellation closes attached exec streams, so an unavailable or stuck Engine surfaces as a database task error instead of leaving a task in `running` forever.

This keeps DB isolation strong and avoids shared-cluster coupling between worktrees.

What this package does not decide:
- when to clone remote state versus run a bootstrap script
- which schema fingerprint should own the snapshot key

Those decisions belong in adapter policy layered on top of the runtime module. The package now provides the snapshot-planning primitives plus a source-policy hook for snapshot misses; the adapter still needs to decide which base source to use, when to snapshot, and which inputs define the base fingerprint.

### DB Source Policies

Snapshot misses should rebuild from a configured base source, not from an implicit reset action.

Current shape:

```go
type SourcePolicy interface {
    Name() string
    PrepareBase(ctx context.Context, db api.DBInstance, opts PrepareOptions) error
}
```

Behavior:
- first try an exact or nearest-prefix snapshot restore
- if that fails, destroy the current runtime/volume
- if a source policy is configured:
  - start a temporary local Postgres runtime
  - apply the source policy
  - stop the runtime
- then continue with normal migration replay and snapshotting

This matches the intended operator model:
- reuse the latest compatible local volume when possible
- otherwise rebuild from a configured base source such as:
  - a remote dev clone script
  - a local bootstrap/startup script later
- never "skip" a changed migration in the middle; restore falls back only by valid prefix

The bundled example adapter now exercises this shape structurally:
- inspect Prisma state
- restore the nearest snapshot or recreate from the configured base source
- start a temporary DB runtime
- replay remaining migrations
- snapshot the prepared state
- start the final per-instance Postgres service for app runtime

Higher-level workflow helpers now exist on top of those primitives:
- `database.Postgres` for the common managed local Postgres instance wiring, including default snapshot root, runtime env, and port allocation
- `database.Prisma` for common Prisma tasks: client generation, migration-prefix DB preparation, and explicit migration authoring
- `database.PayloadCMS` for common PayloadCMS migration application and explicit migration authoring against managed Postgres, including prompt specs for confirmation-heavy migration creation
- `EnsureMigratedDatabase` for generic migration folders
- `PostgresMigrationFileApplier` for applying one SQL file per migration and snapshotting every prefix
- `EnsurePrismaDevDatabase` for Prisma schema + migration folders, applying pending migrations through prefix-limited `prisma migrate deploy` runs by default
- `PreparePrismaMigrationAuthoringDatabase` for reconciling a managed Prisma database before migration authoring
- `GeneratePrismaMigration` for explicit Prisma migration authoring
- `PostgresDumpSourcePolicy` for cloning a remote development Postgres database into the local runtime

Prisma migration inspection is directory-only. Files under `prisma/migrations`, including `migration_lock.toml`, are not migration points and must not affect prefix counts or snapshot keys.

The important cache invariant is prefix safety. A snapshot can only be reused when its migration list is a valid prefix of the current migration list and the base fingerprint still matches. `EnsureMigratedDatabase` with `ApplyEach` snapshots every prefix after applying it. The default `EnsurePrismaDevDatabase` path is less chatty: committed migration history is treated as stable and applies as one tail before the final snapshot. Intermediate Prisma snapshots are created only at boundaries needed for migration folders with uncommitted Git changes, plus the final state. If Git is unavailable or the worktree is not a Git repository, the default falls back to final-only snapshotting. That preserves local migration editing without running Prisma once per historical committed migration on cold rebuilds. Adapters that need exhaustive Prisma prefix snapshots can still provide `MigrateEach`.

Prisma has two authoring guards: if `schema.prisma` declares models but no migrations exist, or if `schema.prisma` changes but the migration list has not advanced beyond the restored prefix, the default workflow returns a migration-needed error telling the adapter to generate a migration first. The engine writes errors that implement `MigrationNeeded() bool`, plus known Prisma migration-needed messages, as `migration_needed` rather than `failed`, and downstream work remains pending. Migration generation must be modeled as an explicit action using `PreparePrismaMigrationAuthoringDatabase` plus `GeneratePrismaMigration`, or as the explicit TUI `m` action, not hidden inside normal `up`.

Prisma database preparation emits progress lines before snapshot planning, runtime recreation, readiness waits, source-policy application, and final runtime start. This is intentionally visible in task logs and the TUI footer because Docker reconciliation can happen before any Prisma subprocess writes output. Progress helpers own writing those component progress lines to the task log and event stream; subprocess output is written to the task log by `pkg/process` and forwarded to live consumers through an event-only callback so Prisma CLI output is not duplicated.

Migration authoring prep intentionally differs from normal DB prep: it restores/rebuilds the managed database to the best compatible prefix, reapplies any missing or edited tail migrations, and does not snapshot the schema-drift state it prepares for Prisma. That lets `prisma migrate dev --create-only` compare the current schema against a compatible database without hitting Prisma's "migration was modified after it was applied" reset prompt after a developer edits the latest migration.

Prisma authoring requires terminal stdin when data-loss warnings need confirmation.
`process.CommandSpec.Terminal` uses maintained `xpty` terminal creation, the existing
interactive reader/prompt policy and process-tree stop ownership. It never reads
the TUI's console. Unix slave closure and a duplicated Windows output-pipe handle
allow final output to drain before log completion. Terminal streams are merged;
ordinary pipe execution retains separate stdout/stderr. A fresh child terminal
defaults to `TERM=xterm-256color` unless explicitly overridden; CI variables and
headless policy remain unchanged. Command signatures include terminal mode.
Prompt errors prevent further callbacks while the reader drains teardown output.
Canceled interactive runs return cancellation even when owned-process cleanup
normalizes the child exit. Prompt patterns match literal output; terminal layout
whitespace can be encoded as cursor movement, so use stable text in declarations.

Adapters may override Prisma migration execution with `Migrate` or `MigrateEach`. `Migrate` is an all-at-once command and only snapshots the final state; `MigrateEach` preserves the exhaustive per-prefix cache contract.

Postgres clone restores and SQL-file migrations pass all `psql` options explicitly,
including `-d` for the sanitized URL. Windows clients do not permute options past
a positional database operand. Both use `-X -w` so ambient startup scripts and
password prompts cannot affect an unattended execution.

`PostgresDumpSourcePolicy` must fail when `pg_dump` fails. In its default host-client strategy it writes through an owner-only temporary dump file instead of an unchecked shell pipeline so `psql` cannot mask a failed clone with an empty successful restore. It invokes `pg_dump` and `psql` as separate commands without a Unix shell. Passwords are supplied through a temporary owner-only `PGPASSFILE`; command arguments and inherited PostgreSQL URL variables are sanitized, and `PGPASSWORD` is cleared. PostgreSQL `password` query parameters are percent-decoded into the pgpass secret and removed from every reconstructed URL; when both userinfo and query credentials exist, the query value wins, matching libpq. All repeated `password` parameters are removed while ordinary connection options remain. Credential-bearing query channels that Devflow cannot transport safely (`sslpassword`, `oauth_client_secret`, and `passfile`) are rejected with credential-redacted errors.

The opt-in `PostgresClientContainer` strategy runs the clients already bundled in the managed Postgres image. `PrismaComponent.CloneFromEnvContainerized(...)` selects it and removes host `pg_dump`/`psql` requirements, making a reachable Docker Engine sufficient for most remote-clone workflows. The Docker exec command and env contain only password-free URLs; the two pgpass records are sent through exec stdin into owner-only temporary files that are trapped for cleanup. A remote URL using host-local `localhost` is not automatically reachable from inside the managed container and must use a container-reachable hostname. The client major follows the selected managed image and must be compatible with the remote server; adapters that need another client major should select a compatible managed image or retain the host-client strategy.

PayloadCMS development push and migration replay are separate database workflows. A push-mode `up`/watch service uses `ConfigureDevService`; it must not depend on `payload.Migrations(b)` against that same database. Use migrations against a separate database, or disable push entirely and adopt a migrations-only workflow. Migration creation remains an explicit action registered by `payload.NewMigration(b)`, using Payload snapshots without requiring a live database. Both migration commands set `PAYLOAD_CONFIG_PATH` from the component config.

Payload's adapter enables owned terminal execution for migration apply/create and configured development commands. Its parser recognizes the actual Payload 3 confirmation rendering and Drizzle/Hanji create/rename menus for columns, block tables, enums and other named entities. The generic prompt API/TUI transports choices; Payload text recognition and arrow/Return encoding stay in `pkg/database`. Menus can repeat for both UP and DOWN generation. Confirmation messages preserve warning details; a decline fails immediately because Payload can otherwise exit zero and trigger a new-file convergence retry. Custom literal prompt declarations remain available. Default schema inputs include `src/collections`, `src/globals`, `src/fields`, and `src/blocks`; adapters must declare additional config/plugin paths. Migration creation requires a new file, preserves existing history and retries only successful missing-output attempts.

Payload prompt recognition must tolerate ConPTY coalescing cursor visibility between questions. Before reading visible text or cursor controls, the adapter removes complete OSC strings (including terminal titles) and waits for any unfinished OSC terminator; titles can interrupt a question word and their contents are opaque. The adapter recognizes the latest complete question, translates positioned rows and forward spacing into text separators, and ignores completed output and selection redraws away from Hanji's initial create option. This relies on the adapter sending only Down/Return for a selection; it is not arbitrary terminal navigation. Default literal confirmations end at stable punctuation, without requiring a trailing space. The generic process reader remains unchanged.

`PayloadCMSComponent.ConfigureDevService` also ensures its managed database, adds narrow schema/package inputs, and computes a password-free database/schema fingerprint in `BeforeRun`. It sets `PAYLOAD_SCHEMA_PUSH` in the task-local env. `AfterReady` promotes the pending fingerprint only after readiness succeeds; a declined/failed push leaves the prior applied key intact. Readiness must establish that Payload initialized its database, not merely that Next opened a TCP port. The Payload config consumes `push: process.env.PAYLOAD_SCHEMA_PUSH === 'true'`. `TaskBuilder.ConfigureCommand` decorates declared builder commands independent of call order; custom `Run` callbacks must declare their own process interaction options.

`project.CommandOutputTasklet` is the generic finite-command convergence boundary. Required paths/globs are worktree-relative and every pattern must match a regular file. It can require matches created during the current run, rechecks after a bounded settle delay before rerunning, and honors context cancellation. Optional cleanup is restricted to explicit worktree-relative output directories that contain required patterns and exact `OutputHashFiles`. Hash cleanup cannot run independently: every directory and hash path is validated before mutation, then hashes are removed before output directories in the same one-time pre-attempt phase so a directory-removal failure cannot leave stale validity state. Cleanup rejects escaping, globbed, Git/Devflow-state, non-file hash, or symlink-traversing paths. Graph output declarations remain owned by `project.Task`; the tasklet does not infer cache artifacts.

Managed Postgres target pattern:
- preserve the Docker volume unless an explicit restore/rebuild path owns the destruction
- call `EnsureRuntime` before migration/app tasks
- call `WaitReady` before connecting through the host DSN; it checks Docker readiness, the host-mapped port, and a real TCP query against the exact configured database
- run migrations against `db.URL`, not a container-local address
- stop the final DB container through `devflow stop --all`; this preserves the Docker volume

Do not unconditionally remove the DB container in normal startup. Docker port mappings are immutable, so `EnsureRuntime` removes and recreates only stale containers with a wrong published port while preserving the volume.

## Cache Restore Safety

Cacheable tasks must declare at least one output; engine construction rejects outputless cached tasks before execution or instance provisioning. Graph inspection remains available, and `validate --json` retains its structured `missing_output_declaration` issue. Local install stamps may still omit outputs. Snapshotting checks output path containment and file/directory kinds before publication. Cache manifests must match the supported version, task, key, and nonempty output declarations. Paths cannot escape the worktree, traverse symlink parents, or replace the worktree root, `.git`, or `.devflow` itself; existing `.devflow` child outputs remain supported.

Restore validates cached artifacts and stages complete copies under a unique `.devflow/cache-restore-*` directory before replacing any output. Duplicate and descendant declarations normalize to the containing output. Publication retains existing outputs as backups and rolls back completed replacements if a later replacement fails. If rollback itself fails, the returned error identifies the retained recovery directory. Cancellation and damaged entries leave existing outputs intact before publication; ordinary cache corruption is a miss, while filesystem or cancellation errors propagate to the engine instead of silently executing the task.

`internal/fsutil.MovePathWritable` accepts the execution context and retries only the rename operation on Windows access/sharing/lock conflicts, using the existing state-file replacement policy: at most two seconds of retry waiting with exponential delays capped at 50 ms. Destination removal and permission preparation happen once. Backup, install and rollback use this path; validation artifact transfers pass their own cancellation context too. Other platforms keep their single rename attempt. A returned move failure preserves the native cause and reports paths, retry count and elapsed time; access denied alone does not identify a lock holder.

Cancellation prevents further publication but cannot prevent recovery of earlier outputs. Rollback uses a context independent of caller cancellation and tries every affected output; each rename has the same two-second bound, so total recovery time depends on the number of outputs. A completed final installation remains the successful publication boundary. Recovery failures retain backups and put the recovery directory first in the error, before details that bounded CLI diagnostics may truncate. Initial destination removal can also fail; it is not repeatedly deleted as part of rename retry.

The engine writes a redacted, bounded restore failure to the attempt log and normal log event before completion, even if the task callback never executed. Copy progress is not proof of a committed cache hit. This change preserves task-state classification, service shutdown ordering and immutable completed-attempt evidence; it does not add a public restore-error API. See [cache-restore verification](cache-restore-verification.md).

Staging and output paths must be on the same filesystem; outputs on a separate mounted filesystem fail with their originals retained. This provides rollback for failures observed during the operation, not a crash-atomic transaction across multiple paths. A hard process or machine crash during publication can leave the staging directory and backups for recovery.

## Cache Keys

The default cache key is derived automatically from:
- engine key version
- task name
- normalized task signature
- dependency result keys
- selected file and directory hashes
- selected filtered file-content hashes
- selected env values
- custom fingerprint outputs

`devflow cache key --target <target> --json` evaluates the same task-key path without executing tasks and returns an aggregate target key plus each cacheable/stamped task key. It resolves normal instance env, ports, and finalizers so keys match a real run. `devflow cache path --json` exposes the OS cache root and selected namespace path for CI cache integrations without requiring callers to reconstruct platform-specific paths.

For CI systems that must restore an external cache before running, `cache key --manifest-out <path>` writes an owner-only schema-v1 manifest and `run --cache-key-manifest <path> --ci` reuses its captured custom/semantic fingerprint digests. The manifest binds the 15-minute snapshot to the Devflow build, project/cache namespace, worktree instance, target, graph and task signatures, instance configuration, environment-value hashes, local-input digest, semantic component digests, and preflight task keys. It contains hashes rather than plaintext environment or fingerprint values. Loading is strict and size-bounded, verifies the integrity checksum and every binding, and rejects corrupt, incompatible, expired, wrong-target, or changed-environment manifests without falling back to callback execution. The checksum detects accidental/modifying handoff corruption; it is not an authenticity signature against a writer who can replace the owner-only file.

Execution never blindly trusts the preflight final task key. It rehashes cheap local inputs and rebuilds dependency keys, so a changed source file or newly generated upstream output changes the affected final key while the deliberately captured remote semantic component remains fixed for the handoff snapshot. Run results expose manifest validation duration, reused tasks/components, and local-input changes; cache timing records which components came from the manifest.

Custom fingerprint callbacks are executable adapter behavior, so the function values themselves are never JSON-serialized into the normalized task signature. The engine evaluates each callback and includes its returned value in the task key. Adapter authors should keep those values deterministic and use the task's explicit `Signature` when changing task behavior that cannot be represented by declared inputs. Signature normalization works on cloned slices so calculating a cache key cannot reorder the adapter's task definition in memory.

Filtered inputs are generic `project.Inputs.Filtered` entries. The task declares a file, directory, or glob plus a signed content filter. Fingerprinting reads each matching file, runs the filter, and hashes only the filtered bytes; files with empty filtered output do not contribute an input hash. The filter signature is part of the normalized task signature, so changing the filter invalidates prior keys.

Engines own an in-memory filtered-content hash cache for this path. Cache entries are keyed by absolute file path, file size, file modtime, and filter signature. This avoids reparsing unchanged files during daemon/watch/TUI loops, especially for AST-based filters, while keeping changed files re-filtered before deciding whether the task key changed. The cache is deliberately not persisted to `.devflow/` or the global task cache.

The built-in helper filters live in `pkg/project` rather than in any framework package:
- `LinesStartingWith(...)`
- `GoCommentLinesStartingWith(...)`
- `GoStructDeclarations()`, including leading doc comments attached to each struct
- `CombineContentFilters(...)`

Watch matching remains path-based. A filtered input still contributes its declared file, directory, or glob base to the selected target's watch paths, and `graph affected --explain` reports `filtered` or `filtered_glob` when a file change matches it. The expensive task command may then be skipped through the unchanged filtered cache key. This keeps the core generic while supporting semantic cases such as Swagger comments plus Go structs.

## Local Task Stamps

Stamped tasks are finite `KindOnce` tasks that use the normal task key but do not write a global cache entry. On success, the engine writes a tiny per-worktree stamp under:

```text
<worktree>/.devflow/state/instances/<instance-id>/task-stamps/
```

On a later run in the same worktree, a matching stamp marks the task done without executing it, provided any declared local outputs still exist. This supports install/setup commands such as `npm install`: the task reruns when `package.json` or `package-lock.json` changes, but Devflow does not copy `node_modules` into `<os.UserCacheDir()>/devflow/cache` or consult the global cache to decide whether the install is already valid. If `node_modules` is declared as an output and is deleted in that worktree, the stamp is ignored and the install task runs again.

Stamped tasks are invalidated together with cacheable tasks in daemon/TUI invalidation flows, but they are not cache hits and should not be reported as restored artifacts.

### Task-Defined Cache Key Override

Some tasks can compute a better semantic cache identity than the generic automatic key. The design therefore allows a cacheable one-shot task to define its own cache-key function.

Current task-model shape:

```go
type CacheKeyFunc func(ctx context.Context, rt *Runtime) (string, error)

type Task struct {
    // ...
    CacheKeyOverride CacheKeyFunc
}
```

Semantics:
- `CacheKeyOverride` is optional.
- It applies only to cacheable `KindOnce` tasks.
- When present, it replaces the automatic key body for that task.
- The engine should still namespace the final key with at least:
  - engine key version
  - task name
  - the override result
- The engine should not silently mix automatic inputs into an override key. If a task chooses override mode, that override is authoritative.

Recommended use cases:
- backend artifact fingerprints
- DB-state fingerprints
- adapter-specific semantic versions
- externally known content digests

Guideline:
- use the automatic key unless the adapter can define a narrower and more correct semantic key
- when using an override, the task author is responsible for including any dependency/version/config data needed for correctness

## Built Binary Helpers

`pkg/project` now includes a generic helper for software-build tools that need to be compiled once and reused by later tasks.

Current shape:

```go
type BinaryTool struct {
    TaskName    string
    Description string
    Deps        []string
    Inputs      Inputs
    Output      string
    Build       process.CommandSpec
    Signature   string
    Tags        []string
}
```

Semantics:
- `BuildTask()` returns a cacheable `KindOnce` task
- the task key still comes from the normal task-input fingerprint model
- the built artifact is cached as a declared output file
- later tasks can call `tool.Run(...)` or `tool.Start(...)` to execute the built artifact

This is intended for helper binaries such as code generators, schema tools, or repo-local build utilities. The helper stays generic: the engine does not know how the binary is produced, only which inputs fingerprint it and which output file should be cached.

## Go Debug Services

Go debugging is a distinct service shape rather than a normal service with a `dlv` command pasted into `Command(...)`.

The implemented round-one model:
- adapters declare `b.GoDebugService("<task>")`
- the task kind is `debug_service`, but the engine treats it as service-like for scheduling, watch restart, flush health, and stop cleanup
- build a debug binary explicitly with `go build -gcflags=all=-N -l`
- write it to a stable worktree-local path such as `.devflow/debug/<service>`
- start Delve with `dlv exec <binary> --headless --api-version=2 --listen=127.0.0.1:<debug-port> --accept-multiclient --continue -- <app-args>`
- allocate the debug endpoint as a stable named localhost port
- expose editor attach metadata through `NodeStatus.Debug` in `status --json`
- require a nonblocking Delve JSON-RPC state response identifying a running or paused live debuggee; an open TCP listener alone is insufficient
- compose app readiness through the existing service readiness model when the adapter calls `ReadyHTTP`, `ReadyTCP`, `ReadyFile`, or `Ready`
- on watch changes, stop the old supervised Delve process tree, rebuild, and relaunch on the same named port

The builder API is `b.GoDebugService(...)`. Raw-task adapters should use `project.GoDebugService(...)` and `project.GoDebugServiceOptions` so the Delve lifecycle remains centralized in `pkg/project` instead of being copied into example or project adapter files.

This is different from normal service supervision because Delve owns a launched debuggee process and editor attachment is stateful. Devflow should still be the outer owner through the per-worktree daemon. Round one should avoid attach-to-existing-process workflows and editor-driven Delve restart orchestration.

Cross-platform cleanup is part of the architecture, not a test afterthought. Unix starts supervised processes in a process group and escalates from graceful signal to process-group kill. Windows currently uses process-tree termination through `taskkill /T /F`. Future hardening can replace that with Job Objects, but debug service tests must keep proving that watch restart and stop paths do not leave orphaned Delve/debuggee processes or locked debug binaries.

Delve opens its listener before initializing the debuggee and installing its signal handler. The debuggee can belong to a separate Unix process group, so signaling Delve during that window can leave a child holding the task's output pipes. The built-in debug service supplies a bounded JSON-RPC shutdown: halt the target, then detach with `Kill: true`, allowing Delve to reap its debuggee. Halt is required because a running target holds the lock needed by detach. While detach is pending, repeat halt on a separate connection to cover startup `--continue` or an editor resuming between the two requests. Cancellation closes stalled RPC connections; explicit stop and context cancellation share the same process-handle shutdown operation and OS escalation fallback.

## Event Stream

The engine now emits a typed in-process event stream for live consumers. Event categories include:
- run started / finished
- watch cycle started / finished
- instance updated
- task state changed
- cache hit / miss
- log line
- process exited
- interaction requested / answered / cancelled

The daemon subscribes to engine events, persists them, and fans them out over its JSON-line socket to live consumers such as the TUI. Those observer subscriptions remain best-effort so a slow UI cannot block execution. Direct `run --ci --json` instead registers a lossless, backpressured in-process subscription before execution starts: burst task state, cache, and log progress cannot be dropped from stderr, while stdout remains a single final JSON result suitable for parsers.

For watch cycles specifically:
- `files` now carries the raw changed worktree-relative file paths from the watcher batch
- `affectedTasks` carries the directly affected task names derived from those file changes

Daemon-owned runs also persist the engine event stream to:
- `.devflow/state/instances/<instance-id>/events.jsonl`

The TUI uses the daemon socket subscription as its primary live-update signal and the persisted event stream as a fallback/recovery source.

## Service Readiness

Service tasks can now declare adapter-defined readiness checks.

Current task-model shape:

```go
type ReadyFunc func(ctx context.Context, rt *Runtime) error

type Task struct {
    // ...
    BeforeRun    RunFunc
    Ready        ReadyFunc
    AfterReady   RunFunc
    ReadyTimeout time.Duration
}
```

Semantics:
- readiness is optional and applies to service tasks
- `BeforeRun` receives a task-local clone of runtime env and may prepare per-start values without changing persisted instance env
- the process is started first
- the task is only marked `running` after readiness passes
- `AfterReady`, when defined, runs after readiness and before the task is marked running; it requires an explicit readiness function
- if readiness fails, times out, or the process exits first, the task becomes `failed`
- a failed readiness or `AfterReady` attempt stops the service process before returning
- a readiness probe that succeeds after the handle is already dead must fail before `AfterReady` can commit per-start state
- a service task that registers a handle and then fails startup still has that handle stopped; failed finite runs also stop previously ready services before returning, including PID-less resources

Flush health checks enforce the readiness deadline independently of the adapter callback and stop waiting promptly when the service dies. They recheck liveness after a successful probe and do not invoke `AfterReady`. Repeated flushes poll registered-handle liveness instead of accumulating `Wait` goroutines for the same service. Adapter callbacks should honor their context so canceled probes release their own resources.

The current helper surface includes:
- `ReadyAll(...)`
- `ReadyFile(...)`
- `ReadyPath(...)`
- `ReadyTCPPort(...)`
- `ReadyHTTPNamedPort(...)`

Default behavior:
- tasks without `Ready` are considered ready immediately after process start
- tasks with `Ready` use a default timeout when `ReadyTimeout` is unset

This keeps the core generic while letting adapters define the right readiness signal for each service.

## Service Lifecycle Contract

Service tasks have different command semantics depending on the run mode:
- attached non-CI `run` is a foreground operator command backed by the per-worktree daemon. It starts services, waits for readiness, and then blocks while those services run. A service exit ends the attached run; an external stop may surface as a service-exited error.
- `run --ci` is deliberately direct and finite, not daemon-backed. Services are allowed as readiness probes: Devflow starts them, waits for readiness, stops them, clears persisted service PIDs, and records the service nodes as `stopped` before returning success.
- `run --detach` asks the per-worktree daemon to start the target in the background and returns after launch. It does not prove the target closure is healthy.
- `watch --detach` asks the daemon to start the development loop. It is the expected long-running mode for humans and agents that want automatic reruns after file edits.
- `flush` is the daemon-backed watch readiness gate. It reconciles observable declared-input changes through a fresh scan after execution and health probes, rejects unresolved policy-blocked work, and binds its result to the captured active watch.
- `stop --all` asks the daemon to stop active work through its owning engine handles. When no live engine owns a resource, recovery uses explicitly recorded process refs, PID-bearing status nodes, and the instance-managed database container. Stopping the database container preserves its Docker volume. After sending the response, the daemon shuts itself down so stopped state is not reported as a live daemon.

The current automation recommendation is intentionally explicit: use detached watch plus `flush` for "background environment is ready" workflows. Do not reinterpret attached `run` as a start-and-return command without adding a separate CLI contract.

Finite check/test targets with service dependencies should generally use `run --ci`, because plain attached `run` keeps service dependencies alive.

## Atomic Repository Repair

Repository repair is a direct-CI CLI transaction layered around the engine, not an engine task or adapter concept. This keeps the DAG generic and gives Git mutation one explicit boundary:

1. Before engine execution, require the selected Devflow worktree to be the Git worktree root, require an existing `HEAD`, record its object ID and branch/detached state, and require porcelain status (including untracked files) to be empty.
2. Let Git validate every repeated `--commit-path` so Devflow never reimplements literal, directory, glob, or other Git pathspec magic.
3. Run the complete target through the normal direct `ModeCI` engine path.
4. On any DAG failure, skip every post-run Git operation.
5. After success, require the same `HEAD`/ref baseline, obtain permitted status through only the supplied pathspecs, and compare repository-wide tracked status against the permitted tracked subset. Unless `--pedantic` is set, use Git's CR-at-EOL-insensitive staged and unstaged diffs to remove tracked CRLF/LF-only churn from both the permitted and unexpected sets. Reject any remaining tracked path outside the permitted subset. Untracked paths outside the pathspecs remain uninspected for staging and are never included in the repair commit.
6. Remove ignored line-ending-only paths from the index, stage only the exact remaining material paths with literal Git arguments, then verify the staged, ignored, and unexpected sets plus remaining tracked worktree state again. If any set changed during staging or anything else entered the index, restore the clean baseline index and fail. Ignored line-ending bytes remain in the worktree so filtering never rewrites a DAG output.
7. Write the exact staged tree, create one child commit with `git commit-tree`, and advance `HEAD` with `git update-ref <new> <expected-old>`. The compare-and-swap prevents a concurrent ref move from being overwritten. This plumbing path intentionally does not execute commit hooks or commit signing, which could expand or replace the verified index tree. Git is always invoked with `os/exec`; no platform shell or quoting layer is involved.
8. Optionally run the repository's configured default `git push`. Push is deliberately outside the local commit atomic boundary, so a push failure retains and reports the successful local commit rather than pretending the whole operation rolled back.

The commit command receives explicit author and committer identity. Complete role-specific `GIT_AUTHOR_*`/`GIT_COMMITTER_*` values win, then complete configured `user.name`/`user.email`; missing CI identity falls back to the matching author/committer identity from the baseline `HEAD`. Interactive Git/Git Credential Manager prompting is disabled for these finite automation subprocesses.

The additive `RunResult.repositoryChanges` object is the audit surface. It carries a final status, the `pedantic` mode, exact changed/ignored-line-ending/unexpected counts, sorted bounded path samples plus truncation flags, commit creation and SHA, push attempt/success, fail-after-commit request/trigger state, and the scoped repository error. Listed paths are capped at 200 entries, 64 KiB aggregate text, and 4 KiB per rendered path. Engine and repository progress share stderr in JSON mode; the one final `RunResult` remains stdout-only. `--fail-after-commit` is evaluated after a successful requested push and is not triggered for a no-change run, including a run containing only ignored CRLF/LF churn.

## Watch Mode

Watch mode uses a polling watcher with debounced batches. The engine scopes the watcher to the selected target closure's declared file inputs plus the flush sync directory. It does not intentionally poll the whole worktree when the closure has concrete `Inputs(...)`, `Files`, `Dirs`, or `Globs`; common heavyweight folders such as `node_modules` are ignored by default unless explicitly watched by an input path.

An explicit `.` input or a glob without a literal directory prefix requires a root scan, including when the watcher is restricted to declared inputs. That root scan retains the default ignores; separately declared paths under ignored directories remain explicit scan roots.

`Runner.Start` captures the baseline synchronously before task execution. `Runner.Sync` takes a fresh scan and consumes changes already queued for delivery, pending debounce, or not yet polled. Its caller must be the sole batch consumer and must not receive batches concurrently with `Sync`. The watcher can service synchronization and cancellation with a full batch queue. Failed scans do not consume outstanding changes; a background scanner failure cancels engine execution and follows normal resource cleanup before ownership is released.

File polling compares modification time, size, mode, and type. Metadata-only changes to existing directories do not create parent events because children are observed individually; directory creation, deletion, type, and mode changes remain observable.

Each executed or restored producer records its declared outputs' metadata when it finishes writing, before finite-task cache persistence. The next reconciliation excludes an output change only when the current state still matches that completion record. Files are matched exactly; directory trees and `Outputs.Paths` use the same per-path evidence. An edit after the producer finishes remains observable even while downstream tasks are running, including edits to a file declared as both input and output. Ancestor directory events are eligible for suppression only when the directory was missing before the attempt and exists afterward; existing ancestors and sibling source paths are never excluded wholesale. The evidence is consumed by that reconciliation, with no timed suppression window. Output declarations establish producer ownership during its own execution; completion metadata cannot attribute external writes made inside that interval. As with polling itself, metadata-preserving edits cannot be distinguished.

On each batch:
- changed files are mapped to task inputs
- the affected downstream slice inside the target closure is computed
- unfinished prerequisites of that slice are included recursively, even when their inputs did not change in this batch
- impacted running services are stopped first
- affected one-shot tasks rerun in dependency order with normal cache semantics
- impacted services restart after their dependencies complete and are only considered back once readiness passes

A partial scheduling slice does not make its omitted prerequisites successful.
The scheduler checks each dependency before launching a task or completing a
group. Completed/cached finite work is reusable unless watch policy has left it
stale; service prerequisites require a ready, running state and the live owned
handle for that generation. Recovery expands the slice before service cleanup,
so replacement resources retain normal stop/readiness/ownership handling.
Disallowed warmups, `RestartNever` services and manually stopped external service
prerequisites are not started by recovery; their consumers remain blocked.

After a failure, every selected task that never started in that cycle becomes
blocked or canceled, including tasks that succeeded in a previous cycle. Earlier
completed attempt records retain their original outcome. A later relevant input
change can recover required unfinished work in the same watch run; a sync-only
flush reports unresolved failures without retrying them. Successful unrelated
work and healthy services outside the affected slice remain reusable.

Watch propagation now treats service-to-service dependency edges specially:
- service restarts do not automatically cascade into downstream services by default
- a downstream service must opt into that behavior with `WatchRestartOnServiceDeps`

This prevents backend-service bounces from needlessly forcing frontend-service restarts, while still allowing explicit infrastructure-style dependencies such as `postgres -> backend`.

The watch engine still runs in-process relative to its owner, but for user-facing dev/watch/operator workflows that owner is the per-worktree daemon. This keeps one mutable source of truth for service lifecycle, status, file watching, and event streaming.

## Operator Controls

The current operator surface now includes:
- PID-based `stop` for tracked service tasks
- daemon-backed background launch for service-bearing runs
- cache inspection and invalidation
- cache garbage collection
- limited non-service `restart`
- detached service `restart` by restarting the last daemon target

Mutable ownership is implemented by one daemon per worktree. CLI and TUI operations connect to that daemon over a JSON-line Unix socket. The daemon owns:
- active engine run/watch context
- service process handles
- status writes
- event persistence and live event fanout
- flush sync/ack coordination
- TUI actions such as invalidate/rerun, retarget, and Prisma migration authoring

Instance lookup and creation hash the same absolute worktree path after resolving symlinks. When directories are missing, the existing parent supplies the canonical path for their creation.

Lifecycle previews query the live daemon directly. If the socket is missing or refuses the connection, the same planner can run against retained state without starting a daemon. Once an executed full stop succeeds, the daemon completes shutdown even if the client loses the final reply.

Daemon startup is serialized by a per-instance file lock under worktree state so concurrent CLI/TUI commands cannot start competing daemons for the same worktree.

Each daemon launch has an immutable random ID. The starter retains it only after the child echoes it on the worktree socket. Bare launch passes this same client into the dashboard. Attaching to a running daemon grants no shutdown ownership. On quit, the receiving daemon checks the ID before entering full cleanup. A mismatch leaves the watch, execution lease and listener intact. Explicit operator stop-all addresses whichever daemon currently serves the worktree.

The launcher lock serializes startup decisions. The child holds a separate lock across socket publication and final listener close, and publishes its own PID. A committed full stop finishes shutdown even if the caller disconnects during the response acknowledgement.

If another client already completed a full stop, the old dashboard can find
the listener gone. Treat this as completed cleanup only when the instance
is readable and its daemon, process and execution ownership records are
clear. Other transport failures still reach the operator. The detached
reminder checks for a live daemon and matching execution owner because
`LastRun` outlives the watch.

When restart has to relaunch the recorded target, wait for the new run ID
on both the status snapshot and the requested service. A ready node only
counts while that run is still current and outside shutdown. The previous
run's stopped or ready snapshot can remain on disk during startup.

For a task stop, the daemon captures the active controller and releases the
transition mutex before waiting on it. The controller may still be waiting
for service readiness or an operator answer. This lets a full stop cancel
that watch. Only the owning engine persists the stopped generation. Applying
a delayed reply by task name could mark a ready replacement stopped.

For services using ordinary pipes, both streams can reach EOF while the
process is still alive. Read the intentional stop flag after process wait
returns so that a later stop signal is classified correctly.

The shutdown waits in `internal/shutdown` are nested. The default process grace
is five seconds, followed by up to 500 ms to reap a forced kill. The daemon
allows 10.5 seconds in total for active execution to finish, including output
drain and retained run completion. Dashboard quit and binary replacement allow
15.5 seconds for the stop request, including reconciliation and the response.
These are bounded waits. A custom handle or slow storage can still exceed
them. A timeout cannot authorize a replacement or prove that cleanup finished.

An action that resumes the previous detached target preserves that live target's
headless prompt policy. The foreground action's policy, deadline, cancellation
and run identity do not replace it. If no live prior target supplies a policy,
relaunch defaults to headless failure. This keeps Payload development prompts
available after migration authoring without making unattended watches interactive.

Run allocation stages complete metadata before publishing the directory. That
last rename uses the shared two-second Windows transient-sharing retry with the
run-store context; it never removes a destination or changes permissions.

The TUI process owns a separate per-instance diagnostic boundary at `.devflow/logs/<instance-id>/tui.log`. It records session boundaries and returned application errors. Panics on the application goroutine and Devflow-owned background workers are recovered, persisted with a stack, and converted to an error after stopping the screen. A Go runtime crash-output duplicate covers fatal failures and dependency-owned goroutines that cannot be recovered locally. The crash-output file descriptor is installed only for the TUI session and disabled during normal teardown. This surface is intentionally separate from the daemon log because the daemon may remain healthy when only the interactive client fails.

Exit observations reuse these logs and the existing Windows bootstrap parent. The TUI observes decoded controls through tview's input capture and backend identity through tcell's public API; neither library's input implementation is copied. The Windows parent records its child's native status independently, and an existing daemon request ID links owned TUI cleanup to caller/stop records in `daemon.log`. Raw console records, decoder internals and failures hidden by the dependency remain unavailable; deeper observation belongs behind an upstream-supported hook. There is no separate diagnostic session store or automatic inference of unexplained termination.

Dashboard Escape is consumed without stopping the application because terminal
decoding can synthesize it from a delayed prefix. Modal Escape still cancels
locally. Explicit quit reports a failed owned stop and preserves any earlier failure. The dashboard event-file reader advances its offset after each newline so a split JSONL record can be completed on the next read.

Devflow maintains one current API, daemon protocol, and state model. It has no old-state migration, retired launcher discovery, process-command scanning, or supervisor-log parsing. Recovery reconciles current explicitly recorded resources; it does not infer ownership from a process name or log message.

The daemon persists:
- daemon PID and start time in `daemon.json`
- daemon log path
- last run config

This is enough for:
- `run --detach`
- `watch --detach`
- `stop --all` against daemon-owned work; it snapshots live resources before engine cancellation clears references, stops owned handles or explicitly recorded processes and their process trees, stops the managed database only when its container is running, and reports only confirmed actual stops before shutting the daemon down
- service `restart` through the owning engine's lifecycle controller

The operator surface now also reconciles detached state when queried:
- `status` uses the daemon when one is already running, otherwise reads persisted state without starting a new daemon; it includes daemon PID/liveness plus sanitized instance metadata such as ports, URLs, and DB identity when present
- `logs daemon` reads the daemon log directly

The first usable TUI slice is now implemented as a local terminal console connected to the per-worktree daemon, with persisted state as fallback. It currently provides:
- live daemon event subscription plus fallback persisted-event refresh
- task selection
- selected-task details
- task log tail
- daemon log toggle
- database/Prisma panel showing managed Postgres identity and recent Prisma migration-prefix snapshots
- explicit migration generation from inside the TUI: resolve the selected task through action task/invalidates declarations, capture the action ID in the name prompt, then use the daemon-owned engine, declared prompts and existing detached-target relaunch policy. Component names and shared database dependencies are not action-selection heuristics
- instance/worktree/runtime header
- stable terminal rendering via a real TUI library instead of manual ANSI frame painting
- task-log producers share `internal/tasklog`: stdout/default stream text is unprefixed and each physical stderr line starts with the reserved `E: ` marker. Interactive prompts persist partial chunks immediately; stream switches within a partial retained line insert a log-only newline to keep the next stream identifiable. Live event payloads and stream fields remain separate; retained CLI/GitHub readers replay the compact text, and failure matching ignores its error marker
- one-key invalidate-and-rerun from the selected task, without a TUI confirmation modal, by sending a daemon action that invalidates the selected downstream cacheable once-task slice and relaunches the current target
- prompt popups for interactive confirm, text and select questions emitted by daemon-owned work
- lifecycle overlays own their input until dismissal: Escape cancels the overlay, Enter executes a confirmed plan once, and closing an overlay restores the prior dashboard pane without changing task selection or viewport
- retargeting uses a stable, vertically scrollable target list that marks the active target and shows the complete selected name before opening the existing impact preview
- in normal mode the middle workspace is responsive: terminals at least 120 columns wide and 24 rows high place the stable task selector on the left and logs on the right, while compact terminals retain the vertical task-over-log layout
- attention mode places a compact instance box beside the state/name task list in a 4–7-row strip above borderless, full-width logs; target/mode lead the instance details, while paths, DB details, URLs and aggregate counts are hidden. Logs remain visible down to 40×10. The footer retains source/follow/focus context and action status. Reparent existing widgets without changing focus or scroll ownership
- task-log rendering hides the retained `E: ` stderr marker and colors that line red, escaping child text before adding TUI markup. Stdout stays plain. Apply the same presentation to failure excerpts; preserve raw snapshots and one rendered row per retained line for scrolling. Daemon logs retain their text
- log following is explicit per-source user state keyed only by durable instance/source/task identity; snapshots never change PAUSED/FOLLOWING, and paused views retain an absolute logical-line anchor that is translated into each retained range after append, pagination, truncation, rotation, or temporarily missing log metadata

The tview before-draw hook may resize or draw primitives, but must not call application methods such as `GetFocus`, `SetFocus`, or page visibility helpers that reacquire tview's application lock. DevFlow tracks task/log focus from focus callbacks and input handling; too-small rendering is performed directly on the supplied screen. This preserves focus styling without making the first frame re-enter a non-reentrant application mutex.
