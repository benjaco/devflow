# Devflow Development Docs

Use this for day-to-day project development after Devflow is already integrated.

For setup and pipeline-authoring docs, use:

```bash
devflow docs setup
```

## Daily Workflow

Pull the project and run `devflow` as usual. When the root `go.mod` declares a Devflow dependency, the installed launcher automatically prepares and uses that version for commands, adapters and bundled docs. The first preparation may download Go modules; subsequent launches reuse the worktree-local binary. `devflow version --json` reports the effective version and launcher identity without compiling the adapter or starting a daemon.

Team members need one launcher upgrade to receive this capability. Afterward, project version updates arrive through committed `go.mod`/`go.sum` changes. In an interactive terminal, `devflow upgrade` asks before installation whether to update the project too; Enter keeps its pin unchanged. Use `devflow upgrade --project` for both updates, or `--project=false` for only the launcher. JSON and nonterminal invocations never prompt or update the project without explicit `--project`. Review and commit intentional module updates. Projects without a pin use the installed version; see `devflow docs setup` for dependency updates and local replacements.

Typical human workflow:

```bash
devflow
devflow status --json
devflow logs app
devflow stop --all --json
```

Typical agent workflow:

```bash
devflow watch up --detach --json
# edit files
devflow flush up --json
# run focused tests only after success=true
```

If `flush` fails, inspect `issues`, `nodes`, `services`, and referenced log paths before retrying.

When the adapter declares `b.DotEnv(".env")`, a new linked Git worktree can start
without its own `.env`: Devflow reads the main checkout's file instead. Create a
local `.env` for worktree-specific values; an existing file, including an empty
one, replaces the fallback completely. Instance state and managed runtime values
remain specific to the linked worktree.

## Service Lifecycle

One execution owns each worktree. A running watcher and `run --ci` cannot overlap there: the second executor returns `resource_conflict` without replacing the first one's task status, logs or outputs. For independent checks, use another worktree containing your changes, or explicitly stop development first. A stop timeout retains ownership. Abandoned execution requires confirmed resource cleanup before a new run; `stop --all --json` reports resources it cannot safely reconcile.

Use the lifecycle command that matches the job:

- Dev/watch/operator commands use one daemon per worktree. The daemon owns file watching, services, status, and live TUI updates. Sibling worktrees get separate daemons but still share the global task cache.
- `devflow run up` is foreground/attached through that daemon. It starts the target closure, waits for service readiness, then keeps the terminal attached while services run. Interrupt it from that terminal when you are done.
- `devflow run up --ci --json` is a readiness probe for CI-style validation and does not use the daemon. If the target contains services, Devflow starts them, waits for readiness, stops them, and returns a finite result. Progress and task output stream to stderr while stdout remains one final JSON document. It is not a background dev environment.
- `devflow run up --detach --json` asks the daemon to start the target and returns after launch. It does not prove the whole target is healthy; use `status`, `logs`, or a watch `flush` workflow when readiness matters.
- `devflow watch up --detach --json` asks the daemon to start the recommended dev loop for humans and agents.
- `devflow flush up --json` is the readiness gate for daemon-owned watch mode. It waits for file-change work to settle and checks in-chain services.
- `devflow stop --all --json` stops daemon-owned work, stale process records, the managed database container, and the worktree daemon. It preserves the database volume. The next `devflow` or `watch` command starts a fresh daemon.

After `stop --all`, `status --json` may still include a `db` object. That object is the desired managed database identity and connection metadata for the instance, not proof that the container is currently running.

For finite check/test targets that depend on services such as Postgres or a local app, generally use `devflow run <target> --ci --json` so Devflow starts the services as readiness probes and stops them before returning.

On GitHub Actions, enable the repository secret/variable `ACTIONS_STEP_DEBUG=true`
or choose **Enable debug logging** for a rerun to get additional Devflow
diagnostics. The runner's `RUNNER_DEBUG=1` automatically enables bootstrap,
state-transition, attempt, cache and process details on stderr for `run --ci`.
JSON output and explicit output controls are preserved; `--progress quiet` also
suppresses debug messages. See the [GitHub Actions example](../examples/github-actions/README.md).

For AI-assisted development, prefer `watch --detach` plus `flush` over an attached service `run`. Attached runs are useful for a human terminal, but they are not a clean "start and return when ready" automation interface.

## CI Repository Repair

Use `run --ci --commit-changes` when a CI target is allowed to format or regenerate a tightly bounded part of the repository:

```bash
devflow run ci \
  --ci --json \
  --commit-changes \
  --commit-path frontend \
  --commit-path ':(glob)backend/**/*.sql.go' \
  --commit-path ':(glob)backend/schemas/*.sql' \
  --commit-message 'bot(ci): automated DevFlow formatting and generation' \
  --push \
  --fail-after-commit
```

Start from a clean Git worktree. The target runs normally and no Git mutation occurs if it fails. After success, Git interprets each repeated pathspec; Devflow rejects tracked changes outside those matches, stages the exact permitted set, creates one commit, and optionally runs the configured default push. CRLF/LF-only tracked changes are ignored by default even when they are outside the permitted pathspecs; they remain modified but unstaged and cannot enter the repair commit. Add `--pedantic` only when byte-for-byte line-ending changes should count. The exact-tree commit path does not run repository commit hooks or commit signing. A no-change run, including one containing only ignored line-ending churn, is ordinary success and does not push or deliberately fail. If CI has no configured identity, attribution comes from `HEAD`.

The final `RunResult.repositoryChanges` distinguishes `committed`, `pushed`, `push_failed`, and `failed_after_commit` outcomes and includes the local commit SHA, `pedantic`, exact changed/ignored-line-ending/unexpected path counts with bounded path lists, push attempt/success, and deliberate-failure state. A push failure leaves the local commit in place and returns nonzero. JSON remains the only stdout document; progress is on stderr.

## Pipeline Validation

When changing task inputs, outputs, or dependencies, validate a finite target before trusting its cache behavior:

```bash
devflow validate build --mode artifacts --json
devflow validate build --mode orders --max-orders 1000 --json
devflow validate build --mode all --json
```

Artifact validation gives each task only its declared worktree inputs and upstream declared outputs, then reports undeclared writes and missing outputs. Order validation runs every legal topological order sequentially and requires identical final declared artifacts. A failed order usually identifies a missing dependency edge; an output mismatch means nominally independent tasks still affect each other.

Order validation is genuinely exhaustive within `--max-orders`. If the graph has more orders than the bound, it returns `complete=false` and runs no permutations. Raise the limit only when the repeated task executions are acceptable.

Validation uses disposable worktree sandboxes, bypasses caches/stamps, and rejects service/debug-service targets. `.git` and `.devflow` are not copied. External effects such as databases, networks, global caches, absolute paths, and unregistered background processes are outside that filesystem sandbox, so use a finite target that is safe to repeat.

## Go Debugging

If the adapter exposes a debug target with `GoDebugService`, start it like any other dev target:

```bash
devflow watch debug --detach --json
devflow status --json
```

The debug node in `status --json` includes the stable localhost debug port and an attach configuration shape. Point VS Code or Cursor's Go debugger at that host/port with remote attach. Devflow owns the outer lifecycle: on relevant file changes it stops Delve, rebuilds the debug binary, restarts Delve on the same named port, and then waits for debugger/app readiness.

Editor reconnect after a Delve process replacement is editor-dependent. The stable port keeps manual re-attach cheap, but Devflow does not promise invisible debugger reconnection after every restart.

## TUI

Run `devflow` or `devflow tui` with no args in a project worktree to start or reconnect to the worktree daemon, ensure the default target is running in watch mode, and open the TUI. This is the normal day-to-day entry point when you want edits to cascade automatically.

Use `devflow tui --instance <id>` only when you intentionally want to attach to a specific existing instance. In that attach-only mode, Devflow does not start or retarget background work for you.

Quitting the dashboard shuts down the daemon it started, along with its services and managed databases. If another client has since replaced that daemon, the replacement and its work keep running. When you attach to an existing detached watch, quitting prints commands to inspect or stop it while it is still active. If someone already completed `devflow stop --all`, you can quit the open dashboard without starting another daemon or repeating cleanup.

Each TUI session appends start/stop diagnostics to the owner-only per-instance `tui.log`. If the UI panics, Devflow restores the terminal when recovery is possible, returns an error containing the exact log path, and writes the panic plus stack there. Fatal Go runtime failures and panics in dependency-owned goroutines are also duplicated to that file. Inspect the latest lines with:

```bash
devflow logs tui --tail 200
```

For an unexpected exit, also inspect `devflow logs daemon --tail 200 --json`.
Decoded control input, the handler's decision, application return and owned
cleanup are separate observations; an Escape event does not prove a physical
keypress or user intent. On Windows, the bootstrap parent records the child's
actual native exit status in `tui.log`. A stop request ID connects TUI cleanup to
the daemon's caller/outcome records. These diagnostics use the existing terminal
libraries; raw console input and parser internals may remain unavailable.

Use plain `q` or `Ctrl+C` to quit the dashboard. A decoded Alt+Q leaves it
running. Devflow also requests bracketed paste so pasted text can reach a
focused input field without triggering shortcuts. Terminals that omit paste
markers can deliver pasted characters as ordinary keystrokes.

Useful TUI keys:
- `?`: contextual help for the current view
- `Tab`: switch task-table/log-pane focus
- `q` / `Ctrl+C`: quit
- `Escape`: close help or cancel a dialog; ignored on the dashboard, including repeated presses
- `j` / `k` / arrow keys: move in the focused pane
- `Home` / `End`: task top/bottom or log beginning/resume-follow, depending on focus
- `f`: resume live-log following
- `o`: load an older bounded block of retained log lines
- `l`: selected task log or daemon log
- `d`: database/Prisma panel
- `a`: toggle the active/failure attention view with full-width, borderless logs for copying
- `m` / `F4`: create a migration for the selected task
- `r`: immediately invalidate and rerun the selected task scope
- `t`: choose a target, then preview and confirm retarget scope

Task logs show stdout as plain text and stderr in red, without repeating stream prefixes. Retained task logs use plain stdout lines and `E: ` before stderr lines; `devflow logs` returns that compact text. The TUI hides the error marker and uses red instead. This text format reserves a leading `E: ` as the error marker; live JSON events keep their separate `stream` and `line` fields.

Running logs open at the live tail as `FOLLOWING`. Page Up or upward scrolling changes the view to `PAUSED`, preserves that manual position across refreshes, and never snaps back; End or `f` resumes at the latest line. The panel reports its retained line range and truncation. `o` increases the bounded retained window without reading an unbounded file into memory. Switching log sources resets following predictably.

In the normal view on wide terminals (at least 120 columns and 24 rows), the task selector stays on the left and the selected log fills the workspace on the right. Narrower terminals retain the stacked task-over-log layout, and unusually short terminals prioritize task navigation before showing the optional log pane.

Attention mode puts a compact instance box beside the task list in a short strip above full-width, borderless logs. The instance box leads with target and mode, omitting paths, database details, URLs and state counts; tasks show only state and name. Logs stay visible even on short screens (minimum 40×10), and multiline terminal selections do not include borders or neighboring task cells. The log source, follow state and focus indicator move to the footer title. Press `a` again to restore the normal layout. Your terminal may require its selection modifier (such as Shift or Option) to select text while TUI mouse handling is active.

Task rows remain in stable graph order while states change. The selected task/log source and focused pane are always labeled, lifecycle badges remain distinct without color, and failed/blocked/degraded rows include a concise reason in the normal view. Action status has reserved footer space and remains visible until replaced or dismissed. Rerun immediately submits the daemon-scoped invalidation without confirmation. Retarget shows the daemon's stop/execute/preserve/restart plan, and Escape cancels before any process changes.

The database/Prisma panel shows managed Postgres identity, the persisted `postgres`/`postgis` flavor and configured/automatic image choice, cached Prisma migration-prefix snapshots, and schema/migration drift when Prisma metadata is available. Migration authoring is explicit; normal startup does not secretly generate migrations. When you create a migration from the TUI, Devflow sends a daemon action with kind `devflow.database.migration.create`, streams task progress in the footer immediately, surfaces any declared confirmation prompts, and then relaunches the previously detached target so services come back through the graph. The same `m` action can drive non-Prisma components such as PayloadCMS when the adapter registers a migration-create action.

With several migration systems, select the relevant task (for example, `payload_migrations` or `prisma_migrations`) before pressing `m`. The prompt shows the matching action's label and ID and keeps that action selected until submission or cancellation. Tasks match the action's executable task or declared invalidation list; built-in Prisma and PayloadCMS components supply these declarations. If only one migration action exists, it remains available from any selected task. Unrelated or ambiguous selections never pick an arbitrary migration system.

The same action is available from the CLI:

```bash
devflow action list
devflow migration create add_user
devflow migration create add_user --component prisma --json
```

Use `--component` when a project has more than one migration system.

For Payload, keep development schema push separate from migration replay. The app’s `ConfigureDevService` handles create/rename choices and data-loss confirmations in the dashboard. Use ↑/↓ and Enter to choose, or Escape to cancel the question. Migration authoring can ask separate UP and DOWN questions. Declining a warning stops the attempt; correct the schema or rerun when ready. Existing migrations are not replayed into a database already managed by push.

## Watch Mode

Watch mode observes task inputs before initial execution, then reruns the affected downstream slice when those inputs change. Edits made during startup or a rebuild are reconciled before a successful flush. If a task also rewrites an input file, an edit made after that task finishes still triggers a rerun, even while downstream work is running; generated changes are excluded only when their metadata still matches what the producer left behind.

If a failure cancels required work on another branch, repairing the relevant
inputs also recovers those unfinished prerequisites before restarting consumers.
You can keep the same TUI/watch session open. Completed work is reused, and
consumers stay blocked if a prerequisite still fails or cannot run under its
watch policy. Recovery does not restart a manually stopped prerequisite service.
Running `flush` without further input changes reports the failure without
repeatedly retrying it.

Devflow watches the declared input paths for the selected target closure, not the whole project tree. This keeps folders such as `node_modules` out of the idle watch loop. If edits are not being picked up, add the missing source path to the relevant task inputs and check it with `graph affected --explain`.

Run:

```bash
devflow watch up --detach --json
```

Then after edits:

```bash
devflow flush up --json
```

`flush` waits for declared-input changes to settle and checks in-chain services. It scans again after rebuilds and health checks before returning success. Check `success=true`; `synced=true` alone only means the watcher processed the synchronization request.

If a watch policy prevents changed work from rerunning, flush reports `watch_restart_required` until that work executes successfully or you stop and restart the target. Repeating flush does not clear the issue. A stopped or replaced watcher reports `watch_stopped`, including replacement with the same target; run a new flush against the current watch.

Freshness covers the selected target's declared inputs as observed by polling. It does not cover undeclared files or guarantee detection of transient changes or edits that preserve filesystem metadata. Tests outside the target still need to run separately.

Watch rules:
- downstream jobs do not run past blocked intermediate tasks
- services default to affected-slice restarts
- `RestartNever` prevents watch restarts
- `RestartAlways` restarts a service on any watch cycle that affects the target

Use `graph affected --explain` when a file change restarts too much or too little:

```bash
devflow graph affected --files internal/storage/sqlc/users.sql.go --explain --json
```

The explanation shows which task input matched the file, including filtered semantic inputs, which ignore pattern suppressed it, and which files did not match any task.

## Status And Logs

Use JSON status for automation and plain logs for fast inspection:

```bash
devflow status --json
devflow logs app
devflow logs daemon
devflow logs tui --tail 200
```

A failed `run --ci --json` already includes `error`, `failedNode`, `failedNodeLogPath`, a bounded `logTail`, every selected node's final run snapshot, and cache hit/miss lists. Each node reports duration and cache timing when applicable. Use the referenced full log only when the bounded tail is insufficient. `logs daemon` reads the daemon log, while `logs tui` reads the interactive client's session/error/crash diagnostics. Task, daemon, TUI, and event logs are owner-only on Unix-like systems.

For flush failures, start with the JSON `issues`, then inspect the referenced task logs. Do not rerun downstream tests until the relevant flush target reports `success=true`.

## Required CLIs And Doctor

For prerequisite checks, prefer the same target scope you will execute:

```bash
devflow doctor --target up --json
devflow doctor --target up --strict --json
devflow clis status --target up --json
```

Target-scoped doctor checks only include commands and required environment metadata attached to the selected target and its task closure, plus project-wide required env. The result's `requiredEnv` array shows whether each key came from the invoking process or project configuration. Use `--strict` in CI to retain the full report but exit nonzero when any check fails. Unrelated tools and task-only env keys do not block normal work.

Managed Postgres is an Engine service prerequisite rather than a CLI prerequisite. Devflow connects through the Docker Engine Go API and reports a connection error when the selected target first needs the database; it does not require or invoke the `docker` command. On Windows, start Docker Desktop in Linux-container mode; on macOS, start Docker Desktop normally.

Install missing tools when the adapter provides install scripts:

```bash
devflow clis install --target up
```

## Cache Operations

Most cache behavior is automatic. Use manual cache commands when generated artifacts are stale or when you need to force a rebuild:

```bash
devflow cache status --json
devflow cache path --json
devflow cache key --target build --json
devflow cache invalidate --task backend_build --json
devflow cache gc --json
```

`cache path` returns the supported OS-specific cache root and project namespace path. `cache key` returns an aggregate target key plus each cacheable/stamped task key, which is suitable for a CI cache key without duplicating Devflow's fingerprint logic.

On Windows, cache restoration retries brief rename conflicts for up to two seconds per move. If a path remains locked or inaccessible, the task fails with the actual restore error in its retained log; copied-file counters do not mean restoration succeeded. Original outputs and the shared cache are preserved when recovery succeeds. If rollback cannot finish, the error gives the recovery directory containing backups. Inspect the reported path and known reader before retrying; Devflow does not stop unrelated processes to release file handles.

The TUI `r` action immediately invalidates and reruns the selected task scope. For CLI automation, use `restart --preview --json` or `stop --preview --json` before the matching lifecycle command. Previews use the running daemon even after an adapter edit. With the daemon offline, they read the saved instance state. The subsequent command can refresh an outdated daemon.

## Runtime State

Per-worktree state stays under the project worktree:

```text
.devflow/state/
.devflow/logs/
.devflow/bin/
.devflow/localbuild/
```

Do not commit `.devflow/`.

Sibling worktrees can have isolated instance state and logs while sharing the global task cache.
