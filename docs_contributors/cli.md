# CLI

## JSON errors and cancellation

Finite JSON commands emit one result on stdout, including argument, adapter bootstrap, resolution, admission, transport and execution failures. Failure results have `success: false` and a shared `error` object:

```json
{"success":false,"error":{"code":"unknown_target","phase":"resolution","message":"unknown target \"missing\""}}
```

Available command-specific evidence stays at the top level: a failed run retains `nodes`, `failedNode`, log paths, excerpts, cache timings and repository changes; validation retains its issues and metrics; flush retains synchronization and health evidence. `api.CommandError` is the common error type in run, lifecycle, upgrade, flush and daemon results. Nested task diagnostics and event errors remain text. There are no string-error readers or top-level code aliases.

| Code | Phase | Meaning |
| --- | --- | --- |
| `invalid_arguments` | `parsing` | Unknown flag/subcommand, missing value, extra positional argument or invalid option combination |
| `adapter_not_found`, `adapter_source_invalid` | `bootstrap` | Missing marker or invalid adapter source file |
| `adapter_compile_failed`, `bootstrap_failed` | `bootstrap` | Go compilation failure or another local build/launch failure |
| `invalid_project_version` | `bootstrap` on startup; `resolution` on upgrade | The project dependency selection could not be read, is malformed, or is missing for an explicit project upgrade |
| `project_version_prepare_failed`, `project_version_changed` | `bootstrap` | Preparing the selected CLI failed, or its selection changed during handoff or adapter compilation |
| `project_version_mismatch` | `bootstrap` | The compiled or cached adapter contains a Devflow dependency different from the project selection |
| `project_update_failed` | `resolution` or `execution` | An explicit project upgrade has an active Devflow replacement, or reading the installed version/updating the staged module failed |
| `unknown_project`, `ambiguous_project`, `unknown_target`, `invalid_graph`, `unknown_instance`, `invalid_worktree` | `resolution` | Project, graph, target or instance could not be resolved |
| `unknown_run`, `run_expired` | `resolution` | The run was never issued here or its evidence was pruned |
| `interaction_required` | `execution` | Headless fail policy stopped a task that requested input |
| `interaction_cancelled` | `execution` | The operator cancelled a pending interaction |
| `invalid_prompt`, `unknown_prompt`, `prompt_mismatch`, `invalid_prompt_answer`, `prompt_not_pending` | `interaction` | Prompt identity, type or lifecycle rejected the request |
| `run_mismatch` | `admission` | A supplied run identity does not match the execution selection |
| `run_not_active`, `evidence_unavailable`, `evidence_write_failed`, `retention_failed` | `execution` | A terminal run cannot be cancelled, or retained evidence could not be read |
| `resource_conflict` | `admission` | Worktree ownership prevented execution; inspect `resourceConflict` |
| `invalid_prerequisite` | `resolution` | A selected check references a CLI absent from the adapter catalog |
| `ownership_read_failed` | `planning` | The planner could not read its advisory execution-owner snapshot |
| `daemon_unavailable` | `transport` | Daemon startup or socket communication failed |
| `task_failed`, `validation_failed`, `flush_failed`, `doctor_failed`, `repository_failed`, `upgrade_failed`, `log_read_failed` | `execution` | Inspect the command's retained evidence |
| `operation_cancelled`, `deadline_exceeded` | phase where interrupted | Context cancellation or deadline interrupted the operation |
| `operation_failed` | `execution` | Unclassified operational failure; inspect the message and any result evidence |

Codes are assigned from error types and source boundaries, never inferred from prose. Project-version selection happens before command parsing; after handoff, the selected runtime discovers its command's actual flag definitions before adapter bootstrap. `--json`/`--json=true` are recognized around malformed flags and on either side of positional arguments; a value such as `--project --json`, or a token after `--`, does not enable JSON. `--json=false` opts out. Ordinary text errors are reported once on stderr. JSON errors already presented by the local binary are not printed again by bootstrap entrypoints.

Line-mode logs and attached watch use JSONL: each record occupies one line, including watch start metadata, events and a terminal error when the stream fails. Watch emits no plain banner in JSON mode. Log pages return one finite JSON result. A failed output writer returns an error without attempting another document on that writer. CI progress remains independent stderr text, controlled by `run --progress`; validation keeps its existing stderr progress.

`App.Context`, Ctrl+C and termination signals propagate to direct CI, validation, bootstrap compilation and local lock waits, repository repair, CLI installers and client waits. A canceled adapter build does not publish its temporary binary/key. Finite subprocess and Git cancellation stops their process trees. Unix bootstrap transfers into the local binary; Windows owns a child process and preserves its exit/result ownership. Cancelling a log reader, watch subscription or flush wait leaves the daemon's development execution running. Execution deadlines and `runs cancel <run-id>` address the operation itself; cancellation of a client wait alone does not cancel server work. A cancel response acknowledges the request; `runs show` supplies the eventual cleanup and terminal result.

When another worktree is updating the shared instance index, an already
registered worktree can start with its existing mapping. Run cancellation
and operation deadlines also interrupt a pending first registration.

Implemented commands:

- `devflow` (default launcher behavior)
- `devflow run <target>`
- `devflow watch <target>`
- `devflow flush [target]`
- `devflow restart <task>`
- `devflow stop`
- `devflow action list`
- `devflow action run <action-id>`
- `devflow migration create <name>`
- `devflow cache status`
- `devflow cache key`
- `devflow cache path`
- `devflow cache invalidate`
- `devflow cache gc`
- `devflow status`
- `devflow logs <task>`
- `devflow runs list|show|cancel`
- `devflow prompts list|respond`
- `devflow instances`
- `devflow doctor`
- `devflow clis`
- `devflow tui`
- `devflow version`
- `devflow upgrade`
- `devflow docs setup`
- `devflow docs development`
- `devflow graph list`
- `devflow graph show <target>`
- `devflow graph affected --files ...`
- `devflow plan --files ... --intent verify`
- `devflow validate <target>`

All implemented commands support `--json` except `devflow docs setup` and `devflow docs development`, which intentionally print plain bundled user Markdown only.

## Automatic Project Version

The installed command reads the selected worktree's root `go.mod` before parsing commands or compiling adapters. A `github.com/benjaco/devflow` requirement selects the effective runtime; matching version-specific and wildcard `replace` directives are honored, including local paths relative to the project root. `go.work` is not consulted. Without a requirement, commands use the installed runtime. Explicit `DEVFLOW_BOOTSTRAP_ROOT` takes precedence for source development.

When necessary, Devflow prepares that version's own command at `.devflow/versions/<identity>/devflow` (`devflow.exe` on Windows) and passes it the original arguments and invocation environment. Prepared versions are reused locally, including offline. Initial preparation needs Go and access to uncached dependencies; it respects project checksums without editing `go.mod` or `go.sum`. An unavailable or broken selection returns a bootstrap error rather than silently running another version.

For commands with `--instance`, the recorded instance worktree takes precedence over cwd/`--worktree` for both runtime selection and adapter bootstrap. Adapter-independent recovery still requires a valid project module selection and an available selected runtime. A malformed `go.mod`, invalid pin or failed preparation returns its bootstrap error; fix that selection before retrying.

The prepared runtime and generated adapter binaries are checked against the selected module and replacement. If another adapter dependency raises Devflow's requirement, the command fails instead of running that different version; update the project pin and checksums deliberately before retrying.

Update the project with `go get github.com/benjaco/devflow@<version>` or `devflow upgrade --project`, then commit `go.mod`/`go.sum`. Colleagues pull and run bare `devflow` normally. Their installed launcher needs one update to acquire this capability; subsequent project updates do not require global installation changes. Interactive upgrades can offer to update the project too; normal startup never changes the pin.

Version and bundled-doc inspection do not compile the adapter. Logs, retained runs, prompts and instance commands also keep their adapter-independent recovery path while using the selected runtime. Version inspection does not start, stop or replace a daemon. Ordinary execution retains daemon replacement, worktree ownership, scheduling and cancellation rules.

## Verification Planning

```bash
devflow graph show verify --json
devflow plan --files frontend/src/page.tsx,backend/server.go --intent verify --json
devflow plan --worktree /path/to/project --files devflow_frontend.go --json
```

`graph show` retains `target` and topological `closure`, and adds `metadata`: lexically ordered task/target declarations and a metadata digest. It exposes descriptions, tags, dependencies, inputs, filter signatures, env/CLI prerequisite names, outputs, cache/stamp/restart policies, purposes, effects and hook-presence booleans. It never serializes callbacks, command signatures, env values or debug configuration. Duration values such as `readyTimeout` are nanoseconds, matching Go's declared duration.

`plan` accepts comma-separated worktree-relative changed paths, including deleted paths. Paths are deduplicated/sorted; absolute paths and parent traversal reject. `verify` is the only intent and the default. Explicit `Task.Purposes` selects test/lint/typecheck/build checks; names and tags never establish purpose. Formatters, action tasks, invalidations and service closures are excluded. Generators may appear as prerequisites. Declared verification targets cover eligible branches without narrower checks and provide the full fallback for adapter changes.

The JSON result has `advisory: true`, `resolved`, `files`, `fileImpacts`, `checks`, combined topological `closure`, selected task metadata, `sharedDependencies`, `prerequisites`, `conflicts` and `issues`. Each check has selection reasons, its closure and an argument-vector `command` bound to the resolved project/worktree. Configuration changes also suggest finite `validationCommand` artifact checks. The combined closure is deduplicated for inspection; executing separate suggested commands can still repeat their shared prerequisites. There is no saved-plan executor.

`resolved` means the declared selection has no unresolved issues or potential resource conflicts. It does not mean checks passed, tools/env are available, all real test coverage is known, or execution is admitted. Unresolved advice still exits successfully with `resolved: false`; parsing, loading and inspection failures use the normal structured error boundary, preserving partial advice where available. Text output shows selections, resolution, prerequisites, conflicts and issues.

`fileImpacts[].state` distinguishes `matched`, `ignored`, `unmatched` and `configuration`. Issues include `unmatched_file`, `uncovered_impact`, `no_verification_check`, `configuration_impact_unknown`, `configuration_identity_unknown`, `unknown_effects`, `opaque_inputs`, `invalid_resource`, `unsafe_verification` and `ambiguous_execution_name`. An input branch is not covered merely because another consumer of the same file has a check. Custom fingerprints/cache-key callbacks are not evaluated and leave input coverage uncertain. Explicit effects `{}` differ from unknown `null`; outputs alone do not declare all effects.

Resources compare unordered tasks' declared named-resource and file access. Read/write overlaps are reported; dependency-ordered use and read/read use are permitted. File/glob directory prefixes deliberately overestimate possible access, and do not attempt to prove that tools' own locking makes concurrent writes safe. These are advisory conflicts, not a new execution scheduler.

`graphDigest` identifies safe graph/action/prerequisite declarations. `configDigest` hashes the exact validated root adapter source names and bytes (empty with an issue when unavailable); `scopeDigest` hashes the complete normalized path list, not changed-file contents. None is a saved execution authorization or freshness guarantee. Root `devflow.project.go` and `devflow_*.go` companions except `_test.go` share bootstrap's filename classifier, including deleted/renamed names. Configuration changes require declared full verification targets; absent that declaration, the planner reports unknown impact instead of claiming a narrow safe subset.

Prerequisite availability remains `unchecked`. Planning does not provision an instance, run doctor probes, execute task/hook/readiness/fingerprint callbacks, or acquire an execution lease. `execution` reports `exclusiveWorktree: true`, `admission: "required"` and a read-only owner snapshot. A missing owner is not permission to overlap with another run; actual execution still enforces admission. Loading a Go adapter uses the normal compilation/bootstrap path and executes its configuration code; that is not a sandbox.

Running bare `devflow` now acts as the default operator entry path:
- it can be the installed Go binary or the repo-local launcher script
- the installed binary selects the project-root Devflow dependency before command parsing and adapter compilation
- the repo-local launcher rebuilds the bootstrap binary when the content build key for the core `devflow` source tree changes
- requires `./devflow.project.go` in the selected worktree
- compiles a worktree-local binary into `<worktree>/.devflow/bin/devflow-local` when the project file or Devflow version/source inputs are newer
- runs the compiled adapter. On Windows, bare launch and `tui` use a session copy so another client can rebuild the adapter while the dashboard stays open
- chooses the project's preferred default target (`up`, `fullstack`, or the adapter-defined default)
- ensures the per-worktree daemon is running
- if no daemon-owned watch loop is active for that target, starts the default target in daemon-owned watch mode
- opens the TUI for the current worktree
- on quit, stops the daemon and its work only when the launch still owns that daemon

There is currently no built-in adapter fallback. Missing `devflow.project.go` is a hard error.

For adapters using `b.DotEnv(".env")` or `LoadOptionalDotEnvInWorktree`, missing
relative dotenv files in a linked Git worktree fall back to the corresponding
main-checkout files when instance configuration loads. Existing local files win,
including empty files. This applies to normal startup and configuration inspection
such as `doctor`; JSON shapes and environment precedence are unchanged. See the
[dotenv contract](../docs_users/adapter-guide.md#dotenv-loading).

`run` provisions an instance, executes the target closure, and restores cacheable one-shot tasks when possible.

Only one execution may own a worktree at a time. Direct `run --ci` remains daemon-independent, but returns a nonzero `resource_conflict` if a watcher or another run owns that worktree. Rejected execution leaves its owner's task status, task logs, environment and outputs intact. `cache key` (which prepares instance configuration) and direct `cache invalidate` use the same admission boundary. Status/graph/log inspection remains available; existing parallel tasks within one DAG are unaffected.

Ownership failures add `error.code: "resource_conflict"` and `resourceConflict` to JSON without replacing existing successful response shapes. `resourceConflict` identifies the worktree and, when available, owner PID, target, mode and kind; `recoveryRequired: true` distinguishes abandoned/incompletely cleaned execution. CI retains its failed `RunResult` shape with empty task results when rejected before execution. Daemon mutations propagate the same typed conflict over the socket and CLI.

Use a separate worktree containing the changes to run CI while keeping development active, or explicitly stop the development execution first. A successful flush does not grant concurrent CI admission. Stop timeouts reject replacement and preserve ownership. `stop --all` can reconcile known abandoned resources, but reports a conflict when it cannot establish that resources stopped; it never kills a competing live direct-CI owner to obtain admission.

Service lifecycle contract:
- attached non-CI `devflow run <target>` connects to the per-worktree daemon and waits for service readiness and execution completion. Interrupting this client ends its wait; daemon-owned services continue until `runs cancel <run-id>`, an applicable `stop` command, or execution termination
- if a service exits during attached `run`, the command returns a service-exited error
- `devflow run <target> --ci --json` is finite and deliberately bypasses the daemon; service tasks are started, readiness is checked, services are stopped, and status records those services as `stopped`
- in that CI/JSON mode, task state, cache hit/miss, and task-log progress streams to stderr while stdout remains exactly one final JSON document
- `devflow run <target> --detach --json` returns after asking the daemon to launch the target; it is not a health/readiness gate. `accepted`, `daemonStarted`, `ready`, and `state` distinguish daemon acceptance, daemon startup, and the response-time `starting|ready|failed|degraded` target snapshot. `daemonPid` identifies the daemon; the result also includes `runId`, `instanceId`, `target`, `mode`, and `logPath`.
- use `devflow watch <target> --detach --json` plus `devflow flush <target> --json` when automation needs a detached environment that is proven settled and healthy
- finite check/test targets with service dependencies should generally use `devflow run <target> --ci --json`
- `devflow stop --all --json` also stops the instance-managed database container when one is recorded; it does not remove the Docker volume

Implemented `run` flags include:
- `--json`
- `--ci`
- `--watch`
- `--detach`
- `--worktree`
- `--project`
- `--max-parallel`
- `--headless fail|wait` (default `fail`)
- `--timeout <duration>` (operation deadline; default `0` means no overall deadline)
- `--cache-key-manifest` (finite `--ci` runs only)
- `--commit-changes` (finite `--ci` runs only)
- repeated `--commit-path <git-pathspec>`
- `--commit-message <message>`
- `--push`
- `--fail-after-commit`
- `--pedantic` (treat CRLF/LF-only changes as commit-worthy)

The final `RunResult` includes `runId`, structured `error`, failed-node name and log path, an optional bounded terminal tail, `failureExcerpts`, cache hit/miss lists, optional `repositoryChanges`, and the final run snapshot of every selected node. Downstream work skipped after a dependency failure is `blocked` with the dependency in `lastError`; unrelated interrupted work is `canceled`. Each node includes `durationMs`; cacheable nodes also include cache outcome plus key/read/write/manifest/total timing. `failureExcerpts` scans the log as a stream and recognizes Go `--- FAIL:` blocks and `*_test.go:line:` diagnostics, panic/fatal output, compiler keywords or `file.go:line:column:` locations, `AssertionError`, conventional error/failed-test summaries, and process-failure markers. It keeps up to five context lines before and 30 after, merges nearby windows, removes overlap between adjacent windows, and is capped at five windows, 200 total lines, 64 KiB total text, and 8 KiB per line. A window is omitted if the aggregate cap cannot retain its triggering marker. For an early service exit with no recognized marker, one `process-exit-tail` window keeps the last 12 meaningful bounded lines. Excerpts and the terminal tail use the same environment-secret/PostgreSQL-URL redaction. Empty logs still produce `[]`.

Engine configuration failures, including cached tasks without output declarations, also produce one failed `RunResult` for `run --ci --json`. They return before instance configuration or task execution; `nodes` is empty, and `repositoryChanges` is present only when repository repair was requested.

An operational cache-restore failure retains a bounded, redacted stderr line in that attempt's log and log events, even when `executed` is false. Move failures identify the backup/install/rollback stage, paths, native error, retries and elapsed time; incomplete recovery identifies retained backups. Windows rename retries are bounded to two seconds per move and honor forward cancellation. Copy counters alone are not cache-hit evidence, and a failed restore does not fall through to task execution. The existing JSON error fields and task-state rules remain unchanged.

### Compact results and progress

`run`, `status` and `flush` accept `--details summary|issues|full`. The default is
`full`; compact views are explicit, and validation retains its separate defaults.
Compact views apply to finite run results; use status/flush to inspect detached or
watch execution. `run --watch` retains its event stream and rejects compact views
and nondefault progress controls.

```bash
devflow run verify --ci --details issues --progress quiet --json
devflow status --details summary --json
devflow flush --details summary --progress quiet --json
```

Both compact views preserve available run/instance/request identity, outcome,
timings, structured errors, ownership conflicts and flush `synced`/`timedOut`
state. Status does not invent a success/health verdict: `counts.nodeStates`
describes its observed snapshot. Exact counts cover all nodes, problem nodes,
cache hits/misses, services/unready services, issues, pending prompts and
failure excerpt windows. Problem nodes include failures, blocked/canceled work,
migration-needed, degraded or dirty states and nodes with errors. Healthy nodes
are omitted from compact samples, with primary failures ordered before blocked
or canceled dependents.

For run/status, `counts.services` counts all `service` and `debug_service` nodes
in the full snapshot, including PID-less resources and stopped/pending services.
`counts.unreadyServices` counts those without both `state: running` and
`ready: true`. These are recorded observations, not live health probes. Flush
uses its explicit `services` probes instead: unready means `alive: false` or
`ready: false`. A probe can be newer than the associated node snapshot.

`summary` lists at most five nodes/issues/prompts per category with an 8 KiB
shared sample-text budget. `issues` raises those limits to 50 and 64 KiB and adds
up to five failure excerpts of up to 30 lines each. Individual sampled strings
are limited to 2 KiB. Counts remain exact; `truncated` reports omitted samples
and shortened text. Task/path identities are kept exact or omitted rather than
clipped into unusable selectors. Error messages remain bounded even before a
result exists, including resolution/bootstrap failures. JSON escaping and field
overhead are additional to the text budgets.

`evidence.run`, `evidence.status` and `evidence.prompts` are argument vectors for
read-only retrieval, when identity is available. `runs show` retrieves the full
historical record; `status --details full` is a new current snapshot, not a saved
flush acknowledgment. Compact presentation never changes stored results,
attempts or logs. Repository repair keeps outcome/commit/push/count fields while
omitting its path lists. Full output retains all existing result fields.

`--progress quiet|states|logs` controls existing stderr progress independently of
details. For CI JSON, `quiet` suppresses run and repository-repair progress,
`states` includes run/task/cache transitions, and `logs` also includes task log
lines (the default). Final errors/results remain visible in every mode, including
Windows bootstrap children. Status, flush and attached daemon runs do not start
new progress subscriptions; their final results use the same details choices.

### Automatic GitHub CI presentation

When the invocation environment contains the literal `GITHUB_ACTIONS=true`, a
finite `run --ci` automatically uses grouped GitHub progress, with or without
`--json`. Unset, empty, `false` and other values retain ordinary presentation.
The environment selects presentation only: it does not select CI mode, change
`--max-parallel`, split the graph, or execute shared dependencies again. The
project-local bootstrap inherits the invocation environment; adapter runtime
environment declarations do not select this presentation.

```sh
devflow run verify --ci --json
```

GitHub step debugging also enables verbose Devflow diagnostics for this finite
CI path. Enable `ACTIONS_STEP_DEBUG=true` as a repository secret/variable, or
select **Enable debug logging** when rerunning a job. GitHub resolves those
settings and exposes `RUNNER_DEBUG=1` to the process; Devflow requires that exact
value alongside `GITHUB_ACTIONS=true`. It reads the invocation environment before
adapter configuration, including through runtime/adapter bootstrap. Unset,
empty, `0`, `false`, `true` and other `RUNNER_DEBUG` values leave verbosity unchanged.
`ACTIONS_RUNNER_DEBUG` controls the runner's diagnostic archive independently;
Devflow does not read either raw `ACTIONS_*_DEBUG` input or override GitHub's
secret/variable precedence. See GitHub's [debug logging guide](https://docs.github.com/en/actions/how-tos/monitor-workflows/enable-debug-logging)
and [default environment variables](https://docs.github.com/en/actions/reference/workflows-and-actions/variables#default-environment-variables).

Debug diagnostics use deliberate `::debug::` commands on stderr. They include
bootstrap preparation, Devflow/Go/platform identity, execution settings,
timestamped events and state transitions, run/instance/attempt IDs, cache keys,
retained-log paths and completion, final node/process/readiness status, and
cache/manifest timings. Completed-attempt metadata and final node diagnostics
also come from retained evidence, so a busy live-output queue cannot lose them.
Live transitions can still be deferred under backpressure. Each debug message is
bounded to 2 KiB of text before command escaping; final diagnostics cover every
node while the ordinary summary retains its row limit.

Explicit `--progress states` still omits task-log replay; `--progress quiet`
suppresses debug diagnostics too. `--details` and decoded JSON stay unchanged.
Diagnostics select metadata rather than dumping environment values, command
arguments or prompt payloads; existing log redaction remains in effect. Debugging
does not enable verbose flags in child tools, change execution, or add markers to
machine log/watch streams.

Task starts and other lifecycle messages appear live on stderr. After an attempt's
callbacks and registered output writers finish, its retained log is streamed inside one
ordinary `::group::` / `::endgroup::` pair. Titles contain the task, textual final
state and recorded duration, for example `frontend:lint | SUCCESS | 1.8s`.
A recorded cache miss adds ` | CACHE MISS` to that title. Group headers replace
standalone `done` and cache-miss messages; stamps and uncached tasks have no miss tag.
`done` is displayed as `SUCCESS`; cached, skipped, blocked, canceled and other
states keep their meanings. Durations use retained attempt timestamps, including
cache decisions or service lifetime, never time spent replaying logs. Missing
timings say `duration unavailable`. Alias/group nodes have summary rows but no
invented attempts or log groups.

Service readiness does not close its log. Finite CI cleanup precedes final
reconciliation and draining; unproven writer completion is labeled
`output incomplete` and only the available file snapshot is shown. Groups,
annotations and lifecycle messages share one writer, so updates arriving during
a group wait until it closes. A fixed 128-entry metadata queue keeps the event
collector independent of slow replay. When full, live updates are deferred and
every remaining attempt is recovered from final retained evidence. The CLI waits
for final output to drain; task execution does not wait for group replay.

`--progress states` keeps lifecycle messages, including `done` and cache misses,
and failure annotations without full log replay. `quiet` suppresses progress,
groups and annotations, preserving
final results/errors. Failed attempts get one intentional error annotation using
their actual failure; stderr text alone never creates annotations. Child group
markers become visible labels and other workflow-command delimiters become
inert text. Raw retained logs are unchanged.

JSON stdout remains one final document with unchanged decoded values. In this
finite GitHub path, literal legacy `##[` markers are JSON-escaped so retained
excerpts cannot execute as runner commands. Human compact results keep metadata
and evidence commands, with excerpts available through grouped/retained logs
instead of replaying them again. Log/watch JSONL streams remain separate and
receive no GitHub presentation markers.

After owned cleanup and enclosing finalization (including repository repair),
stderr contains a final task/state/duration table unless progress is quiet.
If `GITHUB_STEP_SUMMARY` names
a file, the table is also appended there, including in quiet mode. Counts cover
every node; at most 200 rows and bounded cell text are shown, with omitted rows
identified. Missing summary configuration is harmless. Log-read and summary-write
problems are presentation diagnostics; they do not replace the execution result
or change retained evidence. Existing step-summary content is preserved, and an
append that would exceed GitHub's 1 MiB step limit is diagnosed.

See the [local demo and hosted smoke example](../examples/github-actions/README.md)
and [verification evidence](github-presentation-verification.md). No workflow
exporter, extra task invocations or integration settings are needed.

### Retained runs, prompts and scoped cancellation

Every admitted operation has one `runId`, including direct CI, daemon runs, watch sessions and foreground actions. Every task attempt has a new `attemptId`; task state and log events carry both identities. Watch reruns keep the watch run ID and allocate new attempts. `runId` identifies evidence, while the worktree execution lease still determines whether execution may overlap.

Manual service restart allocates the new attempt before publishing `starting`;
completed predecessor attempts remain unchanged. Queued invalidate/restart/retarget
requests honor admission deadlines before replacing development work. Engine and
daemon final evidence failures set the returned result to `success: false`, even
if task execution itself succeeded; no durable-finish event is emitted for a
failed daemon completion commit.

```bash
devflow runs list --json
devflow runs show <run-id> --json
devflow runs cancel <run-id> --json
devflow logs <task> --run <run-id> --attempt <attempt-id> --tail 100 --json
```

These commands, `prompts`, and ordinary `logs` inspection do not compile or load the adapter. They accept `--worktree` or `--instance`, so retained evidence remains accessible after adapter compilation breaks. `runs list --json` returns `instanceId` and run summaries; `runs show --json` returns the retained record plus `prompts`. A run record includes project/target/mode, timestamps, deadline, graph digest, compiled adapter digest, attempts and the available final `result`. Each attempt records its task, identity, timestamps, outcome, log path, failure details, and the cache/input key when computed. Optional `cacheOutcome` records `hit` or `miss` after a cache decision; it is absent for stamps, uncached tasks and failures before that decision. `executed` distinguishes callback execution from cache/stamp skips. Group nodes and tasks never started by the scheduler have no attempt record. A successful historical result describes the inputs consumed in that run; it does not certify later edits.

Run states are `queued`, `running`, `waiting`, `succeeded`, `failed` and `canceled`. A run remains `waiting` while any of its parallel tasks has a pending prompt. `runs cancel` returns `accepted: true` after recording a request for that exact run. The owner stops its resources and writes the terminal result; canceling an old run never targets a replacement development session. Unknown or pruned IDs report `unknown_run` or `run_expired`; a terminal run rejects cancellation with `run_not_active`. Status remains the current development view, while `runs show` supplies historical results. `runs list/show` include `ownerAlive` for nonterminal records with a recorded owner PID. When it is `false`, the interrupted record can remain nonterminal; cancellation acceptance proves neither cleanup nor that a final result will arrive.

Run evidence and attempt logs live under `.devflow/state/instances/<instance-id>/runs/<run-id>/`. Records are replaced atomically and files are owner-only on Unix-like systems. Retention targets 100 completed records, seven days and 64 MiB of completed evidence, oldest first. Completed-run pruning runs before the current terminal result is committed, so retention failures are included in that immutable result (`retention_failed`). The newly completed result can put evidence over the count/age/byte thresholds until the next pruning pass.

Pruning first renames a completed run into a hidden retirement directory; a blocked rename preserves its published record, and failed physical deletion leaves hidden data retried by later pruning. Retired IDs return `run_expired`; following a retired attempt stops with that error. Active/interrupted records and pending physical cleanup can exceed the retention budget.

`run`, `watch`, `action run`, and the migration shortcut accept `--headless fail|wait` and `--timeout`. Headless defaults to `fail`: a declared prompt stops the task with `interaction_required`, closes the diagnostic prompt, and cleans up owned resources. Supply known action inputs first. Explicit `--headless wait` leaves a discoverable waiting operation; each prompt expires after five minutes or the earlier operation/context deadline. A nonzero operation timeout must be at least 1 ms and covers execution, including daemon work after an observer disconnect. It is distinct from the existing `flush --timeout` wait budget. No headless mode automatically confirms choices. A service’s readiness budget pauses during that attempt’s operator wait; the operation and prompt deadlines keep running.

```bash
devflow run verify --ci --headless wait --timeout 10m --json
devflow prompts list --run <run-id> --json
devflow prompts respond <prompt-id> --run <run-id> --task <task> --attempt <attempt-id> --confirm false --json
devflow prompts respond <prompt-id> --run <run-id> --task <task> --attempt <attempt-id> --text 'migration-name' --json
devflow prompts respond <prompt-id> --run <run-id> --task <task> --attempt <attempt-id> --stdin --json
devflow prompts respond <prompt-id> --run <run-id> --task <task> --attempt <attempt-id> --choice 1 --json
devflow prompts respond <prompt-id> --run <run-id> --task <task> --attempt <attempt-id> --cancel --json
```

Use another CLI while the first command waits. Prompt metadata contains `id`, `runId`, `task`, `attemptId`, `kind`, `message`, optional `secret` and ordered `choices`, `state`, `createdAt` and `deadline`. States are `pending`, `answered`, `cancelled` and `expired`. Inspection reconstructs deadline/cancellation state without changing retained prompt metadata. Responses require exactly one boolean `--confirm true|false`, text `--text`, text `--stdin`, zero-based `--choice <index>`, or `--cancel`. False, empty text and choice zero are valid answers. Selection indexes must address the persisted `choices` list; cancel stops the interaction with `interaction_cancelled`. Prompt text plus choices is bounded to 64 KiB and at most 1000 choices. Events carry the same options in `promptChoices`. Compact views omit the entire choices list if it cannot fit; retrieve full prompt metadata before answering. Stdin reads UTF-8 through EOF, removes one trailing LF or CRLF, and is limited to 64 KiB. Kind mismatches return `invalid_prompt_answer`; identity mismatches return `prompt_mismatch`; duplicate, cancelled, expired or finished requests return `prompt_not_pending`. Prompt identity is unique across parallel tasks and retries. Only the latest active attempt of a task may create, answer or consume a prompt; a stopped or replaced service attempt is closed even while its old process reader is still unwinding. An answer accepted just before that transition is removed without delivery. Response admission shares a cross-process lock with run cancellation, finalization and pruning.

Response JSON acknowledges identities and `accepted`; it never echoes the value. Values travel through temporary owner-only answer files that are removed on consumption or cleanup, separate from retained prompt metadata, events and results. Marking an adapter prompt `Secret` also masks TUI input. Once that response is sent, Devflow hides subsequent subprocess output and emits `[output hidden after secret response]`, while continuing to recognize later prompts. This prevents child echoes from entering task logs/events; adapters must still avoid printing secrets themselves or including them in returned errors.

Prompt input requires a live recorded owner as well as the current attempt. A
missing/exited owner makes pending metadata non-answerable; this does not finalize
the interrupted run or prove resource cleanup. Explicit cancellation removes
undelivered answer files, including already-answered prompts and retrying a
previously recorded cancellation request, under the same store lock as delivery.

### Atomic repository repair

`run --ci --commit-changes` turns a successful finite DAG into one tightly scoped repository repair transaction:

```bash
devflow run ci \
  --ci \
  --json \
  --commit-changes \
  --commit-path frontend \
  --commit-path ':(glob)backend/**/*.sql.go' \
  --commit-path ':(glob)backend/schemas/*.sql' \
  --commit-message 'bot(ci): automated DevFlow formatting and generation' \
  --push \
  --fail-after-commit
```

`--commit-changes` requires `--ci`, at least one repeated `--commit-path`, and a non-empty `--commit-message`. `--push`, `--fail-after-commit`, `--pedantic`, `--commit-path`, and `--commit-message` are invalid without `--commit-changes`. The selected Devflow worktree must be the Git worktree root, have an existing `HEAD`, and be completely clean before the engine starts, including tracked, staged, and untracked status entries.

On a dirty-worktree preflight failure, stderr progress lists the sorted changed paths, quoted to keep spaces and control characters unambiguous. This uses the bounded `repositoryChanges.changedPaths` sample before output-detail filtering, so paths remain visible with `--details issues` and in GitHub Actions console output. If the sample omits paths, progress reports the displayed/total counts and directs the user to `git status --short --untracked-files=all`. `--progress quiet` suppresses these progress lines as usual.

After the complete DAG succeeds, Devflow verifies that `HEAD` and its branch/detached state still match the preflight baseline. Git itself interprets every supplied pathspec, including pathspec magic. Devflow lists candidate tracked and untracked changes only through those pathspecs and separately scans tracked status across the repository. By default, tracked changes whose staged and unstaged Git diffs become empty under `--ignore-cr-at-eol` are treated as CRLF/LF-only churn: they do not count as permitted changes or unexpected tracked changes, are removed from the index if the DAG staged them, and remain modified but unstaged in the worktree. `--pedantic` disables that exception and restores byte-sensitive behavior. Other tracked changes outside the permitted set are rejected. Untracked paths outside the supplied pathspecs are not staged or committed. A failed DAG skips all post-run Git inspection, staging, commit, and push work.

When permitted material changes exist, Devflow runs Git directly without a command shell, stages only the exact Git-reported paths remaining after line-ending filtering, and verifies that the staged, ignored, and unexpected sets stay stable. It writes that exact index tree, creates one commit object, and advances `HEAD` with an old-SHA compare-and-swap. This exact-tree plumbing path does not invoke normal commit hooks or commit signing. A staging/commit failure restores the previously clean index while retaining worktree edits. If neither configured `user.name`/`user.email` nor complete role-specific Git identity environment variables are available, the new author and committer identities are derived from the corresponding identities on `HEAD`.

`--push` invokes the configured plain `git push` only after the local commit exists. A failed push does not roll back the commit: the final result is nonzero with `status=push_failed`, `commitCreated=true`, the local `commitSha`, `pushAttempted=true`, and `pushSucceeded=false`. `--fail-after-commit` triggers only after the commit and any requested push succeed; no-change runs remain normal success and neither push nor deliberate failure is attempted.

`repositoryChanges` reports `status`, `pedantic`, exact path counts, bounded sorted `changedPaths`, `ignoredLineEndingPaths`, and `unexpectedTrackedPaths`, truncation flags, commit creation/SHA, push attempt/success, fail-after-commit request/trigger state, and a scoped error. Each path list is limited to 200 entries, 64 KiB total text, and 4 KiB per displayed path while the count remains exact. Final JSON remains the sole stdout document; DAG and repository progress stays on stderr. Final statuses are `precondition_failed`, `skipped_dag_failed`, `no_changes`, `repository_state_changed`, `unexpected_tracked_changes`, `commit_failed`, `committed`, `pushed`, `push_failed`, and `failed_after_commit`.

`watch` connects to the per-worktree daemon, captures its input baseline before the initial watch-mode cycle, then reconciles changes that arrived during execution and reruns only the affected downstream slice. In attached JSON mode it emits the typed event stream line-by-line.

Watch file matching is driven by adapter task inputs. Changed files directly affect tasks whose `Inputs.Paths`, `Inputs.Files`, `Inputs.Dirs`, `Inputs.Globs`, or `Inputs.Filtered` paths match the changed paths, then the engine cascades through downstream tasks that are eligible to rerun in watch mode.

The watcher is scoped to declared inputs in the selected target closure plus Devflow's flush sync directory. Root-level globs such as `*.go` or `**/*.go`, and an explicit `.` input, scan from the worktree root while retaining default ignores. This keeps idle watch daemons from recursively polling unrelated dependency trees such as `node_modules`. If a project truly needs to watch a normally ignored directory, declare it as an input path.

Watch cascades respect dependency barriers. If an intermediate task in the affected slice is not allowed to run in watch mode, downstream tasks past that intermediate are not run in that cycle.

When an earlier failure canceled work on another branch, a later affected cycle
also recovers that branch's unfinished tasks if they are prerequisites of the
selected work. Consumers and groups wait for those prerequisites to succeed;
completed/cached tasks and healthy services are reused. Recovery honors warmup
and restart restrictions and does not revive a manually stopped external
service prerequisite. The watch run stays active. A sync-only `flush` reports
remaining failures without starting another recovery attempt; the JSON fields
and event types are unchanged.

`graph affected --files a,b --explain --json` reports why changed files do or do not affect tasks. Explanations include direct file matches, directory matches, glob matches, filtered matches, ignored paths, and unmatched files. This is the primary debugging tool for generated-output watch loops.

`validate` hardens finite task graphs without changing the real worktree:

```bash
devflow validate build --mode artifacts --json
devflow validate build --mode orders --max-orders 1000 --json
devflow validate build --mode all --details issues --max-listed-paths 200 --json
```

`--mode all` is the default. Use `orders` and `--max-orders` to select and bound exhaustive order validation.

`--details summary|issues|full` controls response volume. JSON and omitted `validation.Request.Details` both default to `issues`; text output defaults to `summary`. `summary` keeps pass/fail, exact counts, timings, byte/resource metrics, and phase data. `issues` adds bounded actionable samples but removes exhaustive successful-path arrays. `full` explicitly requests exhaustive arrays. `--max-listed-paths` defaults to 200 per issue category; all listed issue/path/log text also shares a 512 KiB default bound, so unusually long paths cannot bypass the count limit.

Artifact mode resets a disposable sandbox before each task, copies only the task's declared worktree inputs plus declared outputs from transitive dependencies, executes the task with caches and stamps bypassed, and reports:

- the actual input files and dependency-output files materialized
- the declared output paths that exist after the task
- final observed file writes
- writes outside declared outputs
- declared outputs that are missing or have the wrong file/directory type
- a capped task log when execution fails

This is a sufficiency check: a successful task proves it can run with the declared worktree inputs and dependency outputs for that execution. It does not prove that all declared inputs are necessary.

Order mode enumerates every dependency-respecting topological order and runs each order one task at a time in the same logical, freshly reset sandbox. Declared outputs are removed from the initial source copy unless they are also in-place inputs of their producing task. Every order must succeed, produce every declared output, and produce the same final declared-artifact snapshot. The result includes each order, its output digest, its failed task/error when applicable, and paths that differ from the first successful order.

The default `--max-orders` is 1000. Devflow first enumerates up to the bound. When more valid orders exist, JSON returns `orders.complete=false`, `orders.runs=[]`, and an `order_limit_exceeded` issue; the command exits non-zero instead of validating only a sample. Raise the bound explicitly when exhaustive execution is intentional.

Both modes are direct and finite. Service/debug-service closures, overlapping output ownership, absolute/escaping artifact paths, `.git`/`.devflow` declarations, and worktree-root outputs fail preflight. The disposable sandbox isolates ordinary worktree-relative reads and writes, but it cannot isolate task-defined databases, network calls, global caches, absolute paths, or unregistered background processes. Select a finite, side-effect-safe target. Git metadata is deliberately not copied.

Both modes execute `BeforeRun` followed by optional `Run`, including tasks implemented only through a hook. A hook failure prevents `Run` and appears in the existing task/order error and captured log fields. Artifact snapshots include final hook writes, even on failure. Hook-provided runtime environment values reach that task's `Run` without changing the shared instance environment. Prompts fail immediately; service readiness and `AfterReady` do not run. If a finite task registers supervised services, validation rejects it, attempts to stop them, and includes any stop failure alongside the callback diagnostic.

`validate --json` returns `ValidationResult` with `project`, `target`, `worktree`, normalized `mode`, `details`, exact counts, `samples`, `truncated`, `metrics`, optional `resourceFailure`, optional `artifacts`/`orders`, and structured issues. Validation findings still emit the complete JSON result and then exit non-zero. Metrics distinguish logical temporary bytes from `temporaryPhysicalBytesCurrent`/`temporaryPhysicalBytesPeak`; `temporaryPhysicalBytesMeasured` is true when Linux/macOS allocation-block data was available and false on the Windows fallback. The default limits are 5,000,000 cumulative files, 20 GiB cumulative logical bytes, 20 GiB validation-specific temporary logical bytes, and a 1 GiB disk safety reserve. They can be changed with `--max-files`, `--max-bytes`, `--max-temporary-bytes`, and `--disk-reserve-bytes`. The budget spans every phase and a failure reports its phase, resource, observed usage, limit, available bytes, reserve, and path before writable cleanup.

Every applicable validation phase emits an immediate start and completion event plus throttled changing counters (at most about once per second) through stderr: preparing, copying, projecting, running, capturing, analyzing, archiving, and cleanup. The event includes elapsed time, files/logical bytes processed, current/peak/remaining temporary bytes, and issue count. Under `--json`, stdout remains exactly one final JSON document. Tasks see `Runtime.Mode` as `validation`, `DEVFLOW_VALIDATION=1`, and `DEVFLOW_VALIDATION_MODE=artifacts|orders`.

`Inputs.Ignore` uses the same path-matching model for fingerprinting and watch matching:
- exact or glob matches use slash-normalized paths
- a pattern also suppresses descendants when the changed path has that pattern as a path prefix
- for directory inputs, ignore patterns are checked both root-relative and relative to the input directory
- for explicit file inputs, root-relative ignore patterns can suppress that file

For service restart policies, `RestartNever` blocks watch restarts, `RestartOnInputChange` follows the affected downstream slice, and `RestartAlways` restarts the service on any watch cycle that affects the selected target.

For watch-cycle events:
- `runId` identifies the existing watch run during recovery as well as initial execution
- `files` contains reconciled task-input changes after removing sync sentinels and immediate task-output writes
- `affectedTasks` is the directly affected task list derived from those file changes

`watch` also supports `--detach`.

`flush` is the readiness gate for detached watch workflows. It captures the selected project and target's active watch, waits for its observer baseline, and publishes a request plus sync sentinel. The engine reconciles queued, debounced, and newly observed changes after startup, rebuilds, and health probes before acknowledging the request. A replacement watch cannot satisfy the request, even when it selects the same target.

Service readiness probes use the environment prepared for the running
attempt. Flush does not rerun `BeforeRun` or persist hook-local values.

Usage:

```bash
devflow flush [target]
devflow flush [target] --json
devflow flush [target] --worktree <path>
devflow flush [target] --instance <id>
devflow flush [target] --project <name>
devflow flush [target] --timeout 60s
devflow flush [target] --max-parallel <n>
```

Target resolution:
- a positional `target` wins
- without a positional target, a live daemon watch loop supplies its actual active target
- without a live watch loop, `inst.LastRun.Target` is reused when present
- otherwise the project preferred target is used

Daemon behavior:
- no daemon-owned watch loop: starts `devflow watch <target> --detach` through the daemon
- live daemon watch loop for the same project and target: reused after its observer baseline is ready
- live daemon watch loop for a different project: fails with `project_mismatch`
- live daemon watch loop for a different target: fails with `target_mismatch`
- live daemon non-watch work: fails with `non_watch_execution`
- captured watch stops or is replaced while waiting: fails with `watch_stopped`
- request context is canceled or reaches its deadline: fails with `canceled` or `timeout`; timeout sets `timedOut=true`

`flush --json` returns `FlushResult` with the request ID, instance ID, worktree, project, target, mode, whether a daemon watch loop was started, sync/health success, node states, service health, and structured issues. The command exits non-zero when `success=false`, including timeout and health-check failures. Low-level watch-start, request-write, sync-write, and acknowledgement-read failures retain their daemon error as a phase-specific issue instead of returning an empty result; the CLI adds a `daemon_error` issue when daemon communication fails or a response is missing its flush result.

`synced=true` only confirms that observation processing produced an acknowledgement. Require `success=true` for freshness and health. A changed task excluded by `RestartNever`, a warmup without `AllowInWatch`, or a dependency barrier produces `watch_restart_required` and `success=false`, even if its previous state is successful. The issue persists across flushes until the task executes successfully or the target is explicitly restarted. For a complete target restart, stop the existing execution and start its watch again.

The guarantee covers declared inputs visible to metadata-based polling through the final scan. It does not prove transient or metadata-preserving edits were observed, or execute checks outside the target. Scanner failures cancel watch execution and trigger normal cleanup. Generated-output changes are suppressed only when their current metadata matches the producer's completion record. Edits made after that producer finishes remain eligible for reruns, including edits to files the task also rewrites while downstream work is still running. Sibling source paths are not suppressed.

`action` is the generic foreground operation surface for explicit project operations that are not normal DAG targets. Listing reads declarations from the locally loaded project adapter; running an action uses the daemon.

Usage:

```bash
devflow action list
devflow action list --json
devflow action run <action-id-or-alias>
devflow action run <action-id-or-alias> --input name=value --json
devflow action run --kind devflow.database.migration.create --component prisma --name add_user
```

`action list --json` returns the project name plus registered action specs, including stable action ID, semantic kind, category, component, input schema, effects, relaunch policy, and aliases. `action run --json` returns an action result with action ID, kind, status, inputs, created files discovered from declared write effects, the underlying run result when the action is task-backed, and relaunch metadata when the action restarts the previous daemon target.

`action list` never starts or replaces a daemon or provisions an instance. Normal
adapter bootstrap may rebuild the local executable, so listing reflects edited
action declarations while the existing watcher, services and execution owner
remain intact. The executing daemon keeps its loaded adapter until an explicit
execution/lifecycle command replaces it. Listing is not an execution-health check.

`migration create` is a convenience command over the standard action kind `devflow.database.migration.create`.

Usage:

```bash
devflow migration create add_user
devflow migration create add_user --component prisma
devflow migration create add_user --json
```

If exactly one migration-create action exists, the component flag can be omitted. If several migration systems are registered, `--component` disambiguates. Migration creation is never inferred from targets such as `new-migration`; adapters must register actions.

In the TUI, `m`/`F4` resolves the highlighted task against migration actions' `task` and `effects.invalidates` declarations, then sends the selected action ID through the existing daemon request. The prompt displays that action's label/ID and keeps it fixed across task-selection changes. A single registered migration action remains available from any task; multiple unmatched or overlapping actions produce a selection error before prompting or dispatching work.

Successful authoring resumes the prior detached target with its existing prompt
policy. A TUI watcher still shows Payload development questions after creating a
migration. The resumed run has a new identity and does not inherit the completed
action's deadline or cancellation.

Prisma's standard authoring helper runs in a separate child terminal so warning
confirmations reach the existing prompt popup. Warnings are never accepted
automatically. The TUI displays task logs during authoring and leaves them visible
after failure; successful completion returns to the database panel. Custom command
wrappers must declare their terminal/prompt requirements in the adapter. Terminal
output is merged; retained log identities, JSON contracts and headless policy stay
unchanged.

`version` prints the effective Devflow version. Use `version --worktree /path/to/project --json` to inspect another worktree's selection. Inspection may prepare the selected CLI but never compiles the adapter or starts/replaces a daemon. `version --json` retains its build-identity fields and includes optional `launcherVersion` and `projectVersion` when a project version is selected:

```json
{
  "version": "v0.2.0",
  "modulePath": "github.com/benjaco/devflow",
  "goVersion": "go1.27.5",
  "launcherVersion": "v0.1.0",
  "projectVersion": "v0.2.0"
}
```

`version` and `modulePath` describe the effective runtime. `projectVersion` is the original requirement in the root `go.mod`; a versioned replacement can select a different effective module/version. Local source replacements report `devel` instead of claiming the placeholder requirement is an executed release. `vcsRevision`, `vcsTime` and `modified` remain available when they describe the Devflow build, not an unrelated application's checkout.

`upgrade` updates the global installed launcher by running:

```bash
go install github.com/benjaco/devflow/cmd/devflow@latest
```

`upgrade --version v0.1.2` installs that specific tag. `upgrade --direct` sets `GOPROXY=direct` for testing freshly pushed commits before the public Go proxy catches up. Upgrade never hands execution to the project runtime. After installation succeeds, it clears the global task artifact cache at `<os.UserCacheDir()>/devflow/cache` so subsequent runs rebuild artifacts using their effective runtime. Failed installation leaves the cache intact. Cache cleanup failure returns an error even though the binary was installed. Run upgrades between executions: this global cleanup is not coordinated with active task-cache reads or writes. Upgrade does not migrate older APIs or worktree state.

In text mode, with terminal stdin and stderr and an existing canonical project pin, upgrade asks before installation:

```text
Also update project "/path/to/project" from Devflow v0.1.0 to latest? [y/N]
```

Only `y`/`yes` accepts. Empty input, no, unrecognized answers and EOF decline; Ctrl+C cancels before installation. Default JSON and nonterminal invocations do not prompt or update project files. Explicit `--project` requests both updates in every mode and preflights a valid existing pin. Explicit `--project=false` disables prompting and project-module reads, preserving global recovery when `go.mod` is broken. `--worktree` selects the root. Active Devflow local/fork replacements are not eligible for automatic updates; they require manual module changes.

A requested project update runs only after installation and cache cleanup succeed. Devflow reads the actual installed binary's build information and passes that exact version to staged `go get`, preserving application dependencies. It does not look up `latest` a second time or remove replacement directives. If an inactive replacement becomes active at the new version, or the resolved version differs, the project update fails before publication. Commit the resulting `go.mod`/`go.sum` changes so other developers receive the new pin.

After any prompt, upgrade emits start/finish progress and streams the underlying `go install` stdout/stderr instead of buffering it until exit. In text mode the child keeps its stdout/stderr destinations. With `upgrade --json`, live progress and combined child output go to stderr while stdout remains one final JSON document containing the command, package, version target, success flag, `installed`, `cacheCleared`, duration, and captured `output`. `installedVersion` is present when the installed release was identified for a requested project update. The optional `project` object has `worktree`, `previousVersion`, optional `version`, and `updated`; it is omitted when no project update was requested. `project.version` is the exact attempted target when known; `updated` confirms that the module update completed. Failure of a requested project update returns nonzero with `success: false` while preserving `installed: true` and `cacheCleared: true` for the completed phases. Installation and cleanup failures also return nonzero. In text mode, `upgrade` warns when `go install` writes a binary somewhere other than the `devflow` command currently found on `PATH`.

`docs setup` prints the effective runtime's setup/pipeline user docs bundle. `docs development` prints its day-to-day CLI/TUI/operator user docs bundle.

Bare `docs` is intentionally a usage error so agents and users do not accidentally pull both context lanes into one prompt. The docs commands do not require or compile an adapter, have no flags, have no JSON mode, and do not print contributor docs. Inside a pinned project, they use its selected runtime's bundle.

`restart` connects to the daemon. A service restart is handled by the active engine that owns the service handle: it stops only the planned service set, preserves unrelated services, assigns a new process generation, waits through the task readiness probe, and reports success only after a different ready identity exists. Repeated requests are serialized. A failed or stopped service can be started again while its daemon watch loop remains active. `restart --preview` returns the same `LifecyclePlan` without changing execution state. Non-service restart slices retain their finite attached execution behavior.

When `restart` relaunches a previously stopped target, the result reflects
the new run's readiness. A previous service PID or failure cannot satisfy
the readiness check.

`stop` is daemon-backed; if no daemon is running, it may start a short-lived daemon to reconcile persisted runtime state. `stop --task` is task-scoped: the active engine stops the named service and any planned active service dependents without canceling the active run or unrelated services. An already-stopped known task succeeds idempotently with an empty stopped set; an unknown task fails before changing processes. `stop --preview` returns the plan without mutation and never shuts down the daemon. With `--all`, DevFlow snapshots the live stop scope before cancellation, then reports confirmed stops of engine-owned services, explicitly recorded process/status refs, a running managed database, and the daemon. A partial failure retains confirmed `stopped` entries and adds per-resource `issues`; repeated cleanup does not claim absent resources. Recovery never discovers processes by scanning old launcher commands or parsing logs.

A task stop can wait for the engine to finish startup. A concurrent
`stop --all` can still cancel the watch while it waits for readiness or an
operator answer. The interrupted task stop reports failure. A delayed reply
cannot change the status of a replacement service.

Stop and restart previews query the running daemon even after an adapter rebuild. An absent listener allows offline planning from the saved instance. Transport and planning errors are returned to the caller. Stop accepts exactly one scope, `--all` or `--task <name>`. Once a full stop succeeds, the daemon finishes shutting down even if its caller disconnects during the reply.

Lifecycle JSON is additive and shared across CLI/TUI daemon actions. `LifecyclePlan` contains `requestedAction`, selected task/target, `tasksToInvalidate`, `processesToStop`, `tasksToExecute`, `servicesToPreserve`, `servicesToRestart`, and `confirmationRecommended`. `LifecycleResult` adds exact `affected`, confirmed `stopped`, and `restarted` sets plus old/new PID and generation identities, readiness, and optional `{resource,reason}` `issues`. A restart from an already-stopped service has no previous identity and an empty `stopped` set. Existing top-level stop/run fields remain present. Use:

```bash
devflow restart backend_debug --preview --json
devflow restart backend_debug --json
devflow stop --task backend_debug --preview --json
devflow stop --task backend_debug --json
```

`doctor` supports `--target <target>` and `--strict`. Without a target it checks the full adapter required CLI catalog and project/task required-env metadata. With a target it resolves the target or task name and checks only `RequiredCLIs` and `RequiredEnv` attached to that target and its task closure, plus project-wide required env. JSON includes `project`, `target`, `cliScope`, `checksPassed`, and `requiredEnv` entries with `name`, `set`, and the detected source. Normal doctor remains report-only; `--strict` emits the same complete text/JSON result and exits nonzero when any check fails.

`clis status` reports adapter-defined required CLIs, whether they are already installed, and whether a platform install script is available. `clis status --target <target>` uses the same CLI scope as target-scoped doctor. JSON includes `requiredCLIs`.

`clis install` runs adapter-defined install scripts only for missing required CLIs and then re-checks that each installed command is now available on `PATH`. `clis install --target <target>` installs only CLIs needed for that target closure.

`status` is read-only: it uses a live daemon when one is already running, otherwise it reads the persisted instance/status files without starting a daemon. It reports instance metadata in both text and JSON forms, including:
- worktree
- target, mode, active `runId` and `pendingPrompts`
- assigned ports
- sanitized DB details
- derived local URLs such as `backend`
- `daemon` metadata with PID, liveness, and log path when present
- per-node debug metadata for `debug_service` tasks, including host, port, port name, binary path, package, protocol, and a Go remote-attach shape

`NodeStatus.pid` is a host-process identifier, not a universal service identity. `generation` is the monotonic engine-owned service identity and also works for PID-less handles; `attempt` is the task-local attempt count; `runId` and `attemptId` are the durable execution identities, including for finite tasks. `ready` is set only after the service readiness callback succeeds. Process-backed services report a positive PID. Engine-managed resources such as the managed Postgres container report PID `0` while running; their liveness is held by the daemon's registered service handle and verified by `flush`, and their output still uses the normal task log/typed log-event surfaces. Detached start JSON always emits boolean `accepted`, `daemonStarted`, and `ready`, plus `daemonPid` and the response-time `state`; use status/flush as the continuing health gate.

Task states now distinguish:
- `pending`, `starting`, `running`, `ready`, and `restarting`
- `cached` and `done`
- `failed`: the task itself failed
- `blocked`: a downstream task could not run and `lastError` identifies the failed dependency
- `degraded`: a service remains present but lifecycle control could not complete cleanly
- `migration_needed`: the task intentionally blocked because a database migration must be authored before downstream work can run
- `canceled`: the task was interrupted because another task failed or the run was canceled
- `stopped` and `dirty`

`logs` accepts task names and the reserved sources `daemon` and `tui`. `logs daemon` reads the daemon log directly. `logs tui` reads `.devflow/logs/<instance-id>/tui.log`, including session boundaries, returned terminal errors, recovered panic stacks, and any Go fatal output duplicated while the TUI owned stderr. JSON mode uses JSON lines with `task: "daemon"` or `task: "tui"` for those sources.

TUI diagnostics separate decoded Escape/Ctrl+C observations from handler decisions, including modal consumption and forwarding to tview. They retain modifiers and focus/modal context with unknown input origin and intent, excluding printable typing and prompt answers; `q` is logged only when its quit binding executes. Application-loop return precedes owned cleanup, and `status=returned` describes return rather than user intent. A failed owned stop makes the TUI exit with an error. An earlier TUI failure retains precedence.

For bare/TUI launches on Windows, the bootstrap parent appends child start, cancellation/interruption/termination and actual native numeric/hex exit status to `tui.log`. TUI-owned stop requests carry an ID also recorded with the caller PID and cleanup outcome in `daemon.log`; a shutdown message alone does not establish a task failure. These append-only logs use existing JSONL retrieval, without a separate report command or session index. Native input records and decoder internals unavailable through public library hooks remain explicitly unknown.

`logs --tail N` selects the last N lines (default 50); zero streams the whole file and negative values are argument errors. Empty files produce no log records, and blank lines are preserved. Tail selection scans backward in fixed-size chunks, then the same consumed-byte cursor continues through `--follow`, so initial output is not replayed and appends during tail delivery are retained. Memory stays bounded independently of file size and requested line count. A line above 4 MiB fails explicitly with `log_read_failed`; CLI logs do not use the TUI's line truncation policy. Output-writer failures and command cancellation terminate reading.

Finite line reads include a final unterminated line. Follow mode buffers it until a newline arrives, preserving characters split across writes. When polling detects replacement, shrinkage, or changed bytes at the cursor, it emits any remaining old partial line and reads the new file from its beginning. Follow closes file handles between 250 ms polls and tolerates a briefly absent replacement path; an initially missing log remains an error. A rewrite detected during a read fails with `log_read_failed` so mixed or incomplete evidence cannot appear as a successful finite read. This observes current files rather than retaining history: content overwritten between polls cannot be recovered, and a truncate-and-regrow with identical bytes in the bounded cursor check can be indistinguishable from an append. Immutable task attempts preserve older task output.

Task logs are created once at `runs/<run-id>/attempts/<attempt-id>.log` beneath the instance state directory, then appended only within that attempt. A new attempt never truncates an older log. `logs <task>` selects the current status attempt, taking its pathname and run/attempt identity from the same status snapshot; `--run` selects the latest retained attempt of that task within the chosen run, and `--attempt` selects one exact attempt and requires `--run`. The task and attempt must match. JSON task log records include `task`, `runId`, `attemptId` and `line`. Retained task text uses plain stdout and a leading `E: ` for stderr; `line` and paged log `text` return those bytes without decoding or coloring. Leading `E: ` is reserved by this compact text format. Live events still carry separate `stream` and original `line` fields. Selection is pinned when the command starts: `--follow` follows that one attempt, including when selected from current status. Reissue the command after a watch rerun or restart to select its new attempt. Task, daemon, TUI, and event-stream logs are owner-only (`0600`) on Unix-like systems.

For bounded, resumable task evidence, request a finite JSON page:

```bash
devflow logs build --run RUN_ID --max-bytes 65536 --json
devflow logs build --cursor NEXT_CURSOR --json
```

Use the same worktree or `--instance` on both calls. `--max-bytes` starts at byte zero; `--cursor` resumes the original run/task/attempt even when current status has advanced. Pages require `--json` and cannot combine with `--follow` or an explicit `--tail`. They apply only to retained task attempts; `daemon` and `tui` use line reads. The page contains `instanceId`, `runId`, `task`, `attemptId`, `text`, `startOffset`, `endOffset`, `nextCursor`, `atEnd`, and `pendingBytes`. The limit is 4–1,048,576 source bytes; cursor-only requests default to 65,536 bytes. JSON escaping can make the serialized response larger. Cursor tokens are opaque and bounded to 8,192 bytes.

Concatenating `text` while advancing through `nextCursor` preserves blank lines, line endings, and partial lines exactly. Offsets count UTF-8 bytes, and pages never split a complete character. Repeating a cursor rereads the same starting offset for retries: existing bytes repeat, and newer appends may extend a formerly short page. Save the next cursor after consuming the response. `atEnd` describes the read's snapshot boundary; reuse its `nextCursor` to read later appends. A running attempt's final incomplete UTF-8 character leaves 1–3 `pendingBytes` unconsumed at the cursor until more bytes arrive. An incomplete character in terminal evidence, or any invalid UTF-8 sequence, fails explicitly instead of returning replacement characters or waiting forever.

| Error code / phase | Meaning |
| --- | --- |
| `invalid_arguments` / `parsing` | Invalid byte limit or incompatible page flags. |
| `invalid_cursor` / `parsing` | Malformed/oversized cursor or mismatched instance, task, run, or attempt selection; also an identity too large to encode a resumable cursor. |
| `unknown_attempt` / `resolution` | No matching retained task attempt, including diagnostic sources requested as pages. |
| `run_expired` / `resolution` | Retention removed the selected run. |
| `log_reset_required` / `execution` | The reader observed replacement, truncation, or changed evidence; start a new read without the cursor. |
| `log_invalid_utf8` / `execution` | Evidence cannot be represented losslessly as UTF-8 text; inspect its log file directly. |
| `log_read_failed` / `execution` | Another log read error. |

Page cursors bind native file identity, observed size, and a digest of up to 4 KiB preceding the consumed offset. Each bounded page is reread to detect an observed rewrite during retrieval. A cursor never silently resets or switches attempts. These checks do not recover arbitrary external rewrites: an unobserved truncate-and-regrow preserving the checked bytes can evade detection. Devflow's append-only per-attempt logs provide the normal no-gap/no-replay guarantee; they become immutable when the attempt finishes.

`tui` now opens a live operator console connected to the per-worktree daemon. Without `--instance`, `devflow tui` follows the same default launch path as bare `devflow`: resolve the default target, ensure the per-worktree daemon is running it in watch mode, wait for a matching non-empty status snapshot, then render. With `--instance`, `tui` is attach-only and does not start or retarget work.

The operator console includes:
- instance/runtime header
- live task list with selection
- selected-task metadata
- task-log lines and failure excerpts show stdout in the normal text color and stderr in red; the TUI hides the retained `E: ` error marker
- a bounded live tail of the selected task log; running logs open at the tail in `FOLLOWING`, upward/Page Up scrolling switches to `PAUSED`, End or `f` resumes, and `o` loads older retained lines up to a fixed bound
- toggle to the daemon log
- `d` toggles a database/Prisma panel with managed Postgres identity, persisted flavor (`postgres` or `postgis`), the selected PostgreSQL major when configured, configured/automatic image selection, and recent cached Prisma migration-prefix snapshots; `F2` is a backup key
- the database/Prisma panel flags schema/migration drift and `m` selects the highlighted task's migration action before asking for a name, then sends its ID and kind `devflow.database.migration.create` through the daemon-owned engine and relaunches the previously detached target; `F4` is a backup key
- while the TUI creates a migration, the footer status reports target/task state and the latest task output line
- global shortcuts are disabled while text-input popups are focused, so migration names can contain normal letters
- stable graph/topological task order; state changes never move rows, while `a` toggles an attention-only view: a compact instance box and state/name task list share the top strip, leaving full-width, borderless logs below for terminal copying. Target/mode remain visible; verbose instance details are hidden. Source/follow/focus context stays in the footer title
- distinct monochrome-readable badges for waiting, starting, running, ready, restarting, cached, done, failed, canceled, blocked, stopped, degraded, and dirty states, with concise failure/block reasons
- `r` immediately invalidates and reruns the selected task scope without a confirmation modal; the daemon still calculates and applies the scoped lifecycle action
- `t` opens a real target chooser, previews stop/execute/preserve/start scope, then retargets only after confirmation
- `?` opens contextual help; Tab changes task/log focus, focused panes have distinct titles/borders, and popup/input footers advertise only valid keys
- normal responsive layouts place the task selector left of the log workspace at 120+ columns with at least 24 rows, retain the stacked compact layout below that breakpoint, preserve a selectable task row before hiding the optional log pane, and show a deliberate too-small fallback below 40x10. Attention mode keeps both a selectable task row and logs visible at every supported size
- popup confirm and text prompts for interactive tasks that emit `interaction_requested` events
- primary live refresh from the daemon event subscription, with the persisted event stream at `.devflow/state/instances/<instance-id>/events.jsonl` as fallback

Both `devflow tui` and bare `devflow` retain ownership of the specific daemon they start. On quit, a matching daemon performs full cleanup of its services and managed databases before shutting down. A replacement daemon ignores the old dashboard’s cleanup request and keeps its watch running. Quitting a dashboard attached to an existing detached watch prints its status and stop commands after restoring the terminal. An explicit `devflow stop --all` applies to the current worktree daemon.

After another client completes `stop --all`, quitting an open dashboard
exits cleanly without a detached-run reminder. A missing listener with
retained daemon or recovery state still reports a cleanup error to the
dashboard that started it.

Quit and `stop --all` allow a service to exhaust its default grace period and
escalate to forced termination before reporting the result. If the daemon still
cannot confirm active-run completion, it reports an ownership conflict. Check
`status --json` and the retained run before retrying cleanup.

Dashboard quit bindings are plain `q` and `Ctrl+C`. The dashboard ignores
modified `q` for quit and enables bracketed paste. Intact paste events route
text to the focused input field without triggering shortcuts. Unmarked text
can still arrive as keystrokes. Escape cancels an open dialog or
closes help; on the dashboard it is ignored and logged as
`dashboard_escape_ignored`. Repeated or modified Escape never arms shutdown or
triggers owned-daemon cleanup.

TUI startup creates/appends the owner-only per-instance `tui.log` before terminal initialization. Panics on the application goroutine are caught after tview finalizes the screen; Devflow records the panic and stack and returns a concise error containing the log path. Every Devflow-owned TUI background worker uses the same recovery boundary, records the first panic, and stops the application so the terminal can be restored. Go fatal output and panics in dependency-owned goroutines, which cannot be recovered by those boundaries, are duplicated directly to the same file by the runtime crash-output hook. Normal application errors are also retained there.

TUI executions explicitly select headless waiting. The TUI restores pending prompt metadata when reconnecting, keeps an open dialog while parallel requests queue, and responds through the same run/task/attempt-bound protocol as `prompts respond`. It never echoes submitted answer values into its status log.

Implemented `tui` flags include:
- `--worktree`
- `--instance`

`cache status` lists entries for the selected project cache namespace, `cache invalidate` removes entries for that namespace globally or per task, and `cache gc` keeps only the newest N entries per task in that namespace. Task cache storage is physically global under the OS user cache directory, but entries are grouped by project namespace.

Task directories use a fixed-length digest of the exact task name on every OS,
so cached names such as `shared:generate` work on Windows too. Commands and JSON
continue to use logical task names; use `cache path` for the namespace location.

`cache key --target <target>` prints the aggregate key for all cacheable/stamped tasks in the selected closure. Its JSON form returns `project`, `target`, `instanceId`, `namespace`, `key`, and `taskKeys`; each task item includes its real task key and whether it is a local stamp. It computes keys with the normal resolved instance environment and finalizers but does not execute target tasks.

Use the explicit manifest handoff when that preflight includes expensive semantic fingerprint callbacks:

```bash
devflow cache key --target ci-backend --manifest-out "$RUNNER_TEMP/devflow-cache-manifest.json" --json
devflow run ci-backend --cache-key-manifest "$RUNNER_TEMP/devflow-cache-manifest.json" --ci --json
```

The first JSON still contains the exact aggregate `key` for the external cache action and adds `manifestPath`. Devflow creates the manifest atomically with owner-only permissions. The second command validates its integrity, schema/build, 15-minute expiry, project/namespace/worktree/target, graph/configuration, task signatures, and hashed environment bindings. An explicitly supplied invalid manifest is a structured run failure with `cacheKeyManifest.validated=false` and a redacted `cacheKeyManifest.error`; Devflow does not silently execute the costly callbacks. The run rehashes local inputs and dependency keys, reuses only the semantic component snapshot, and reports reuse under `cacheKeyManifest` plus per-node `cache.manifestComponents`, `manifestValidationMs`, and `localInputsChangedFromManifest`.

`cache path` prints the selected namespace's physical entry path. Its JSON form returns `project`, `namespace`, `cacheRoot`, and `namespacePath`, which is the supported surface for GitHub Actions or other CI cache configuration.
