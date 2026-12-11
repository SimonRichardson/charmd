# Charmd design

## Purpose

Charmd is intended to provide the persistent charm runtime path for **Juju
4.1**, alongside the existing uniter in `juju/juju`. The existing uniter remains
the **legacy path**. On the new path, a charm runs as a resident process from
activation until removal, handling successive events without exiting after
each event.

Charmd aligns with `canonical/pebble`: a daemon, an overlord, shared persistent
state, lifecycle managers, an ensure loop, and a task runner. Bounded operations
use changes and tasks; ongoing charm-process supervision belongs to managers.

The current implementation obtains, verifies, and unpacks SHA-256-addressed
archives, then runs a local legacy hook adapter. It supports install,
configuration, leadership, startup, periodic status, explicit stop/remove, and upgrade hooks with
durable recovery. Each hook still executes as a separate subprocess; this is not resident
charm execution or the existing Juju uniter. Resident supervision and Juju
agent/controller integration are not implemented yet.

This document distinguishes the target architecture from current behaviour.
[PLAN.md](PLAN.md) defines the implementation milestones and open decisions;
[AGENTS.md](AGENTS.md) sets mandatory development rules. See
[README.md](README.md) for current configuration and command examples.

## Design principles

- **Align with Pebble.** Follow its architectural boundaries and established
  lifecycle, supervision, state, and API patterns. Record intentional differences
  rather than introducing similarly named but unrelated machinery.
- **Keep the legacy path.** The existing uniter continues to support legacy
  execution. Each unit has exactly one runtime owner.
- **Keep charms resident.** Event completion does not terminate the charm
  process. Process restarts and upgrades do not by themselves remove the charm
  instance.
- **Identify artifacts by content.** An install request names the archive's
  SHA-256 rather than a charm name, channel, or revision. Discovery metadata
  describes that artifact; the downloaded bytes must match the requested hash.
- **Record work before executing it.** Changes, tasks, dependencies, and task
  data live in persistent state, so accepted work can survive a daemon restart.
- **Make long-running operations inspectable.** Clients can inspect changes,
  task status, logs, progress, and errors, or wait for completion.
- **Keep discovery behind a narrow interface.** Charmd consumes a configured
  discovery service or a local directory. Juju/Charmhub archive discovery
  adapters stay outside the generic engine; controller integration is a separate
  runtime concern.
- **Share one execution model.** Managers use a single state object and task
  runner, with lifecycle coordination supplied by the overlord.

## Target architecture

```text
Juju controller
      |
Juju unit agent / runtime selection
      |-- legacy: existing uniter
      `-- new: Charmd integration
                    |
               Charmd daemon API
                    |
                 Overlord
                   |-- shared State and checkpoint backend
                   |-- StateEngine / Ensure loop
                   |-- TaskRunner for bounded operations
                   |-- charm lifecycle management
                   |-- resident-process supervision
                   `-- controller reconciliation and event delivery
                                |
                         Resident charm process
```

The manager responsibilities above are target boundaries, not implemented
packages or fixed manager names. Their concrete split and the location of the
Juju integration layer must be decided against Pebble and Juju reference
implementations. The Pebble reference is
[`075b2c47ba39f157030188b0757829ac377e1ab9`](https://github.com/canonical/pebble/tree/075b2c47ba39f157030188b0757829ac377e1ab9).
No Juju 4.1 reference revision has been selected yet; the broader baseline
assessment remains the first resident-runtime milestone in `PLAN.md`.

For periodic hook scheduling, the inspected Pebble references are
[`PairingManager.Ensure`](https://github.com/canonical/pebble/blob/075b2c47ba39f157030188b0757829ac377e1ab9/internals/overlord/pairingstate/manager.go)
and the
[`TaskRunner`](https://github.com/canonical/pebble/blob/075b2c47ba39f157030188b0757829ac377e1ab9/internals/overlord/state/taskrunner.go):
managers reconcile deadlines and request `EnsureBefore`, while the shared runner
executes bounded work. The update-status implementation follows this pattern,
without copying upstream source. Hook progress and pending task identity are
durable, while update-status timer state is transient, as in the Juju uniter.

The current Juju update-status reference is local checkout revision
`e6f3f111e92af9141f3025c2710ae41ca2529093`. The relevant files are
`internal/worker/uniter/timer.go`, `remotestate/watcher.go`, `resolver.go`,
`resolver/opfactory.go`, `operation/runhook.go`, and `environs/config/config.go`.
These implementations also match the local `upstream/main` reference
`3010e1d6739f0d9664da17a6c92f9a2b3a4e690b`. This is a pinned behavioural
reference for this hook, not selection of the broader Juju 4.1 release baseline.

### Lifetimes and ownership

| Object | Lifetime and owner |
| --- | --- |
| Charmd daemon | Resident process supervised by the agent/platform; precise ownership is an open decision. |
| Charm instance | Durable unit-associated lifecycle from activation until removal. |
| Charm process | Resident execution of an instance, supervised by Charmd; may restart after failure or upgrade. |
| Change/task | Bounded operation that transitions an artifact or instance. |

An activation change completes when the instance becomes ready. A manager then
continues supervising its process. The task runner must not hold a task open for
the entire charm lifetime, and a client disconnect must not determine whether
the charm stays running.

An artifact checksum is not an instance identity. Active artifact selection,
mutable data, event progress, and process identity need separate instance state.
The number of instances per daemon remains an open decision.

### Reconciliation and event delivery

Controller snapshots and notifications feed reconciliation of desired unit state
with durable local progress and observed process state. Repeated inputs must not
create duplicate instances or replay known completed work unnecessarily.
Conflicting transitions for an instance must be serialized across changes.

The resident charm protocol must define launch/readiness, event ordering and
acknowledgement, Juju capability access, status/error reporting, backpressure,
reconnect, and graceful removal. It is not yet specified. Reproducing the legacy
uniter's subprocess-per-hook model is not the target execution contract.

The design must distinguish local operation/event journals from authoritative
controller state. It must account for uncertain execution outcomes and work
completed before acknowledgement. At-least-once task execution does not imply
that arbitrary charm events are safe to replay.

### Process supervision and removal

Use Pebble's supervision patterns as the reference for readiness, process exit,
restart/backoff, health, and termination. Define and persist process ownership
so restart reconciliation cannot create duplicates or mistake another process
for a charm instance.

Removal changes desired state so supervision cannot restart the instance. It
then coordinates shutdown, eventual termination, and cleanup. Whether charm
processes survive a Charmd/agent restart or are stopped and relaunched must be
decided explicitly before supervision is implemented.

### Legacy coexistence

Juju selects the existing uniter or Charmd for a unit. They must never both own
execution of that unit. Initially, select the runtime at deployment; live
switching would need a separate ownership-transfer and state-conversion design.
Existing Juju deployments retain the uniter for legacy execution. Charmd's
in-tree `internals/runtime/legacy` adapter is a separate local prototype; its
compatibility role and support scope must be decided before treating it as
another deployment option. The current overlord selects that adapter directly,
without a legacy/resident runtime selector.

## Current architecture

```text
CLI / Go client
      |
      | HTTP over a Unix-domain socket
      v
Daemon API
      |
      v
Overlord
  |-- StateEngine: manager lifecycle and ensure passes
  |-- State: changes, tasks, notices, and custom data
  |     `-- file backend: atomic JSON checkpoints
  |-- CharmManager: install planning and charm task handlers
  |-- RuntimeManager: serialized hooks, durable phases, periodic timers, terminal teardown
  |-- ConfigManager: subscriptions, config fetches, and config changes
  |-- LeadershipManager: subscriptions, snapshots, and election gates
  `-- TaskRunner: bounded task execution for the managers above

CharmManager --> CharmClient --> HTTP discovery or local archive source
ConfigManager --> config service client --> HTTP/SSE or local YAML file
LeadershipManager --> leadership service client --> HTTP/SSE or local YAML file
RuntimeManager --> Runtime.RunHook --> legacy runner --> hook subprocess + hookd
```

### Entry point and runtime layout

`cmd/charmd/main.go` first handles hook-tool invocations through tool-name
symlinks, then delegates ordinary invocations to `internals/cli`. With no
arguments the binary runs the daemon; subcommands use the Go client to contact
the daemon.

`$CHARMD` selects the runtime directory, defaulting to
`/var/lib/charmd/default`:

```text
config.yaml           static configuration
charmd.sock           daemon's HTTP socket
state.json            persistent state checkpoint
charms/<sha256>.charm  fetched archive
charms/<sha256>/       unpacked installation
instances/<install-task>/revisions/<deployment-task>/charm/  private upgraded working tree
```

Configuration requires all three services: `charm-api`, `config-api`, and
`leadership-api`. Each selects exactly one HTTP(S) `url` or absolute `path`.
The charm path is an archive-source directory; the other paths are YAML files.
See [example/config.yaml](example/config.yaml) for a complete local setup.

### Responsibilities

| Component | Responsibility |
| --- | --- |
| `client/` | Go API client, response handling, and change/notice operations. |
| `internals/cli/` | Daemon startup, command parsing, presentation, and local notice acknowledgement state. |
| `internals/daemon/` | HTTP routing, request validation, API responses, and notice access checks. |
| `internals/overlord/` | State loading, checkpoint backend, manager lifecycle, and ensure scheduling. |
| `internals/overlord/state/` | Generic changes, tasks, dependency graphs, execution, and notices; adapted from Pebble. |
| `internals/overlord/charmstate/` | Charm-specific change construction, fetching, and archive installation. |
| `internals/overlord/runtimestate/` | Hook tasks, durable execution phases, startup state, periodic update-status scheduling, and global hook serialization. |
| `internals/overlord/configapi/` | Configuration subscription lifecycle, durable notifications, and config fetch/hook changes. |
| `internals/overlord/leadershipapi/` | Leadership subscription lifecycle, snapshot reconciliation, and election priority/fencing. |
| `internals/charmapi/` | SHA-addressed discovery and archive acquisition through `CharmClient`. |
| `internals/configapi/`, `internals/leadershipapi/` | External HTTP/SSE and local-file service clients. |
| `internals/runtime/` | State-independent hook invocation and result interface; not yet a resident runtime contract. |
| `internals/runtime/legacy/` | Per-hook context, discovery, process execution, temporary hookd sessions, and hook tools. |
| `internals/config/` | Static YAML configuration loading and validation. |

## Installation workflow

1. `charmd install <sha256>` sends `POST /v1/charms` with an `install` action
   and the archive checksum.
2. The charm manager validates the checksum and creates an `install-charm`
   change containing three tasks:

   ```text
   fetch-charm --> install-charm --> run-hook(install)
   ```

   The tasks retain the checksum and their predecessor dependencies. The change
   is checkpointed when the state lock is released.
3. The API returns HTTP 202 with the change ID. The CLI prints that ID;
   accepting the request does not imply installation has completed.
4. An ensure pass lets the task runner start the fetch task. It resolves the
   checksum through `CharmClient`, verifies an existing cached archive or
   acquires a missing one, and checks the archive's SHA-256. The resolved
   metadata and local archive path are persisted on the fetch task.
5. Once fetching succeeds, the install task reads its prerequisite's results
   and extracts the ZIP archive into a temporary sibling directory. Extraction
   rejects symbolic links and paths that escape the installation directory.
   A rename publishes the completed directory as `charms/<sha256>`.
6. The runtime manager runs the install hook through the legacy adapter using
   the unpacked directory as its working directory. Only after that hook commits
   and its task completes does the install change succeed. Failure prevents
   configuration/startup from progressing.

Configuration and leadership notifications create separate changes after the
install hook succeeds. The normal startup progression is:

```text
install hook
    --> leader-elected (when elected, before ordinary hooks)
    --> fetch-config --> config-changed --> start
```

Initial configuration delivery belongs to the source: the local YAML source
notifies for entries present when watching begins; an HTTP source must provide
its own initial notification. Without a successful configuration hook, start is
not scheduled. The first successful configuration commit atomically creates one
start task for that installation. Its successful commit records startup, and
later configuration notifications do not schedule another start. Failed or
interrupted startup gates later configuration execution. This is durable hook
ordering, not evidence that a charm process stays running after start returns.

Filesystem and network work take place outside the shared state lock. Handlers
acquire the lock to read their inputs and commit their results.

## Artifact discovery and acquisition

`CharmClient` exposes two operations: resolve a SHA-256 to `DownloadInfo`, and
place that artifact at a specified cache path.

For an HTTP source, discovery calls `GET /v1/charms/<sha256>` on the configured
service. The response supplies the charm name, matching checksum, download URL,
and optional metadata. The archive is downloaded to a temporary file, hashed,
and renamed into the cache only after verification.

For a local source, discovery reads `<sha256>.manifest`, a YAML file containing
the charm name and optional metadata. Acquisition moves the source archive
`<sha256>` into the cache using `os.Rename`; the fetch handler then verifies it.
This consumes the source archive and requires the source and cache to support
that rename, normally by residing on the same filesystem. The manifest remains
in the source directory.

`example/download-juju-charm.sh` is an external preparation tool: it downloads
a named charm using Juju and publishes the hash-named archive and manifest.
Charmd itself operates on the resulting content address.

`charmd install --dir <directory> <sha256>` (or `-d`) is a CLI-side staging
convenience. Before submitting the normal install request, it reads
`$CHARMD/config.yaml` and moves `<sha256>` and `<sha256>.manifest` from that
directory into the configured `services.charm-api.path`. Relative source paths
are resolved by the CLI's working directory. This requires a local file source
and same-filesystem renames; it does not add an API field or change daemon fetch
policy. Both source files are checked before moving either. A staging error
prevents submission; a failed install can be submitted again after staging.

## Current hook adapter and service contracts

The overlord constructs `legacy.Runtime` behind `Runtime.RunHook`. Each
invocation receives a fresh context, configuration defaults overlaid with a
service snapshot, and a fixed leadership snapshot. Hook discovery prefers an
executable `dispatch` over `hooks/<name>`; a missing handler is a successful
no-op. Supported hook names are `install`, `config-changed`, `leader-elected`,
`start`, `update-status`, `stop`, `remove`, and `upgrade-charm`.

For each handled hook, the adapter creates temporary tool symlinks and an
invocation-scoped hookd Unix socket. Tools support `config-get`, `is-leader`,
`juju-log`, `status-get`, and `status-set`. Output is recorded in task logs;
status changes are saved in the task's hook result, not committed to Juju.
Hookd requests finish and temporary resources are cleaned up before the runtime
returns. There is no long-lived charm session or resident event protocol yet.

All hooks are serialized globally. Service state is keyed by artifact checksum;
notifications target the latest successful installation of that checksum.
Startup state is keyed by the install-hook task identity. Hooks initially run in
the unpacked artifact directory, and after upgrade in its private active revision,
with synthetic local unit/model environment values.
These are prototype constraints, not the target unit/instance identity model.

### Configuration

The configuration client fetches overrides from
`GET /v1/charms/<sha256>/config` and watches `GET /v1/events` as SSE containing
`config-changed` notifications with a `sha256` field. Its local-file equivalent
uses a `charms` map from checksum to configuration overrides.

The source owns semantic configuration comparison. The local source compares
parsed snapshots, ignores invalid updates, and reports removal of an entry as
restoration of defaults. The manager persists a count for every notification,
then creates a separate `change-config` containing `fetch-config` and
`run-hook(config-changed)`. Fetching saves an invocation snapshot; it does not
reconstruct a historical value for every notification. The manager does not
deduplicate equal values or synthesize a config notification on reconnect.

### Leadership

The leadership client fetches a JSON object with a boolean `leader` field from
`GET /v1/charms/<sha256>/leadership` and watches SSE `leadership-changed`
notifications on its service's `GET /v1/events`. Its local file uses a `charms`
map from checksum to boolean; an absent entry means non-leader.

The manager persists notifications, refreshes current authority, and gives
`leader-elected` priority over ordinary hooks after installation. It rereads
leadership immediately before hook execution and fixes that value for the
invocation. A persisted election epoch fences obsolete election completions
after observed leadership loss. Failed election work gates ordinary hooks for
that election, while commit-only recovery can still finish. The service reports
authority; Charmd neither obtains nor renews a leadership lease.

Both service managers own their reconnecting subscription activities, persist
incoming notifications under the shared state lock, and cancel/wait at shutdown.
These source protocols carry checksum notifications, without durable replay
cursors or controller acknowledgements. A reconnect alone does not synthesize
notifications, though a source may emit initial entries again. Real controller
snapshot/replay semantics remain part of the resident integration design.

### Periodic update-status

The local adapter supports `update-status` for development/test use. This
does not establish a supported Juju deployment path for the adapter. Policy:

- The runtime manager reconciles deadlines through `Ensure`/`EnsureBefore`; it
  creates a separate bounded `update-status` change with one ordinary `run-hook`
  task. No independent timer loop or long-running task is introduced.
- Match Juju's nominal five-minute interval and uniform ±20% jitter on every
  timer reset. The local `update-status-hook-interval` setting accepts durations
  from 1m to 60m, matching Juju's documented model setting. The runtime manager's
  `SetUpdateStatusInterval` boundary resets active timers when an interval update
  arrives, without emitting a tick. Controller model-config watching is not yet
  wired; local configuration supplies the initial interval.
- Timer expiry increments an in-memory version and schedules the next jittered
  interval independently of hook completion. The timer begins when an installation
  is first observed/prepared, not when start commits. Only started installations
  are eligible for a periodic hook. Delay coalesces into one observed tick, never
  a burst of missed intervals.
- Update-status is idle work, behind other pending work for the same checksum.
  Every successful hook commit consumes the timer version captured when that
  hook was selected/prepared. A tick observed during execution remains pending;
  a tick already covered by another successful hook does not run update-status.
- Persist invocation progress and pending task identity, not timer deadlines or
  versions. Restart starts a fresh jittered timer and discards timer debt, as does
  Juju's remote watcher. Ignore old prototype `next-update-status` fields. An
  unprepared periodic task can be skipped when its transient tick no longer
  exists; recognized-cancellation retries retain their queued invocation intent.
- Use the latest successful installation for each checksum. Skip obsolete queued
  updates if a newer successful installation supersedes them. At execution, use
  the most recently completed successful configuration hook's snapshot for that
  installation (falling back to startup's snapshot), and the usual freshly read
  leadership snapshot. Preserve election priority and global serialization.
- Ordinary hook failures and uncertain execution keep the existing gates. A
  failed or aborted update remains the pending task and pauses periodic work;
  no recurring tasks accumulate behind it. Known success recovers commit-only;
  recognized cancellation retains the existing adapter requeue policy. Manager
  scheduling stops with the overlord, and task shutdown uses the existing runner.
  Juju's operator-resolution and automatic hook-retry machinery remain outside
  the current local adapter; timer ticks do not bypass hook errors. Charmd has no
  controller executing-status writes to suppress for update-status.

### Explicit stop (local adapter contract)

`charmd stop <sha256>` submits `POST /v1/charms` with action `stop` through the
Go client, just as install does. The HTTP handler validates/decodes and delegates
to the runtime manager. Under the shared state lock the manager selects the latest
successful installation, records terminal stop intent and its stop task, and
creates one `stop-charm` change. Repeated requests return the same change, even
when failed or aborted; they do not authorize another hook attempt. A checksum
without a successful installation is rejected. A later explicit reinstall creates
a new installation lifecycle; stopping the old one does not stop the new one.

The behavioural reference is Juju revision
`e6f3f111e92af9141f3025c2710ae41ca2529093`,
`internal/worker/uniter/resolver.go` (`nextOp`, `nextOpHookError`) and
`operation/runhook.go` (`Commit`): teardown follows outstanding hook/error
resolution, stop runs only after start, and successful commit records stopped.
Juju's relation teardown precedes stop on unit removal; relations, remove,
controller lifecycle/status writes and operator resolution are outside this slice.

The inspected Pebble references at
`075b2c47ba39f157030188b0757829ac377e1ab9` are
`internals/overlord/servstate/request.go` (`Stop`) and `handlers.go` (`doStop`,
`serviceForStop`, `serviceData.stop`): manager-owned bounded tasks, shared-state
request data, serialization, and external work outside the state lock. No source
is copied. Unlike Pebble's service stop, this operation delivers a charm hook;
there is no resident process to signal or supervise. Durable terminal intent and
the existing hook journal define recovery instead of Pebble's process state machine.

- Persist `stop-requested`, `stop-task`, and `stopped` in installation lifecycle
  state. Intent stays set on failure, cancellation, abort, and uncertain execution.
- Hooks already durably entered may finish and commit. Hooks still queued are
  successfully skipped, with an explicit skipped journal flag so they cannot
  manufacture startup progress. Recheck intent after leadership I/O before
  checkpointing execution. A config commit after stop intent must not create start.
- Configuration notifications for the stopping installation are consumed without
  creating changes, leadership creates no new election hooks, and periodic timers
  create no further updates. Existing queued hooks can finish as skipped work;
  known executed hooks still recover commit-only. Existing hook-error gates also
  apply to stop, including failed current leadership elections.
- After active work finishes, stop uses the latest successful configuration
  snapshot and the normal fresh leadership read, without scheduling a new election.
  If start never succeeded, commit stopped without invoking stop or reading services.
- Successful stop (including a missing hook) commits stopped once. Uncertain
  pending execution fails without replay; known success is commit-only. Recognized
  graceful cancellation retains the adapter's existing queued retry policy.
- Match uniter `beforeHook`/`afterHook`: the invocation starts with workload status
  `maintenance` and message `stopping charm software`. Success, including a missing
  handler, overwrites any charm status with `maintenance` and an empty message.
  Failure retains the last invocation status. The adapter exposes this through
  hookd and its durable hook result; controller status reporting remains separate.
  Stop commit sets `stopped` without clearing `started`, as Juju does.
- Daemon shutdown only stops managers and handlers; it does not request charm
  stop. Stop leaves archives, instance files, and history available. Explicit
  remove is a separate request, described below; resident lifecycle semantics
  remain separate future work.

### Explicit remove (local adapter contract)

`charmd remove <sha256>` submits action `remove` through the same
CLI/client/HTTP/runtime-manager boundary as stop. This is another bounded local
development/test adapter slice, not a supported deployment-path decision or the
resident/controller removal protocol. No new scheduler or persistence store is
introduced.

The inspected Juju behavioural reference is
`3010e1d6739f0d9664da17a6c92f9a2b3a4e690b`,
`internal/worker/uniter/resolver.go` (`nextOp`) and `operation/runhook.go`
(`beforeHook`, `afterHook`, `Commit`): stop follows successful start, remove
follows successful install, and remove commit records `Removed`. These files
match the earlier hook reference `e6f3f111e92af9141f3025c2710ae41ca2529093`.
Pebble's `servstate.Stop`, `doStop`, and `serviceForStop` were inspected at the
pinned `075b2c47ba39f157030188b0757829ac377e1ab9` revision: compose bounded tasks
under shared state and do external work outside the lock. The adapter uses hook
journaling rather than Pebble's resident service state machine; no source is copied.

- Select the latest successful install task for the checksum, including an already
  stopped/removed installation. Reject missing/unsuccessful installations.
- Under one state lock, persist `remove-requested`, `remove-task`, and the bounded
  `remove-charm` change. Repeated requests return that same change after failure,
  abort, or restart; they never authorize a retry.
- Require explicit stop intent, committed `stopped` state, and the original stop
  task in `Done` status before accepting the first remove request. Missing,
  running, failed, or aborted stop returns an error without creating tasks,
  changes, or removal intent. Remove never implicitly requests or retries stop.
  Its sole hook task depends on the existing successful stop task. Repeated stop
  requests continue to return the original stop change.
  This intentionally exposes teardown as two explicit local requests; Juju's
  dying-unit resolver schedules the stop/remove sequence automatically.
- Stop intent quiesces ordinary config/leadership/start/status work immediately.
  Active hooks and commit-only recovery finish before stop. If start never
  succeeded, explicit stop is skipped, but must complete before remove can be
  requested for the successful installation.
- Remove validates its installation/task ownership and completed stop, uses the
  latest genuinely successful config snapshot and fresh leadership, and does not
  synthesize a new election. Known successful recovery uses saved inputs/results
  without service reads. Existing leadership and hook-error gates still apply.
- Use `queued/pending/done/committed` journaling. Persist `removed` atomically with
  local remove commit; retain `started`, `stopped`, and teardown intent. A missing
  remove handler succeeds. Uncertain interruption fails without replay; recognized
  graceful cancellation retains the existing adapter requeue policy.
- Match Juju workload status: before execution, `maintenance` with message
  `cleaning up prior to charm deletion`; success (including a missing handler)
  overrides charm status with `terminated` and an empty message. Failure retains
  the invocation's last status.
- Keep archive, unpacked directory, and task history. Hooks currently execute in
  the artifact directory, so safe instance/artifact cleanup needs a separate
  ownership design. A fresh explicit reinstall has a new lifecycle identity;
  stale notifications cannot revive a removed installation. Daemon shutdown alone
  requests neither stop nor remove. Relations, storage, controller acknowledgement,
  resident supervision, and physical artifact cleanup are outside this slice.

### Explicit upgrade (local adapter contract)

This additional local development/test slice provides
`charmd upgrade <sha256> <new-sha256>` and the corresponding client/API operation.
The first checksum continues to select the latest successful **original
installation**, including after upgrades. Configuration and leadership services
retain that selector. The install-hook task remains the lifecycle identity;
active artifact checksum and working directory are separate durable fields. This
is a compatibility boundary for the local prototype, not the resident unit model.
Future relation operations will be API-driven, without relation CLI commands.

The inspected Juju reference is `3010e1d6739f0d9664da17a6c92f9a2b3a4e690b`:
`internal/worker/uniter/operation/deploy.go`, `operation/runhook.go`, and
`charm/manifest_deployer.go`. Deployment precedes `upgrade-charm`; successful
upgrade-hook commit queues `config-changed` without clearing installed/started
flags or repeating install/start. The manifest deployer overwrites packaged files
and removes obsolete packaged paths. Pebble's `servstate/request.go` at
`075b2c47ba39f157030188b0757829ac377e1ab9` supplies the bounded, dependency-ordered
task composition pattern. No source is copied.

The upgrade audit also inspected `leadership/resolver.go`, `operation/state.go`,
`op_callbacks.go`, and `runner/context/context.go` at that Juju revision. Leadership
acceptance requires `Continue`, so it cannot insert leader-elected between the
queued upgrade/config hooks. There is no upgrade-specific CommitHook callback.
Juju obtains hook unit identity from its unit, independently of charm metadata.
The local adapter retains its synthetic initial `<metadata-name>/0` identity in
the lifecycle when preparing an upgrade and saves it with subsequent invocation
inputs. Changing the new charm's metadata name does not change JUJU_UNIT_NAME.
This does not introduce real controller unit identities or select a resident
identity protocol.
Directory-mode comparison includes Juju's `domain/deployment/charm/charmarchive.go`
and its `github.com/juju/utils/v4/zip` v4.1.0 dependency: implicit parent creation
retains existing permissions, while explicit directory entries apply packaged
permissions, independently of archive entry order.

Intentional scope differences remain: Juju's controller selects upgrades and can
refresh the same revision, upgrade before start, force changes through hook errors,
and resolve/revert conflicts. This API requires a started, idle installation and
returns an existing change for repeated targets. Juju deploys in-place; the local
adapter publishes private revisions and retains more untracked data beneath old
packaged directories. Existing local archive restrictions (including rejecting
packaged symlinks and requiring executable handlers rather than repairing hook
permissions) remain separate adapter compatibility limits. These are not claims
of complete Juju charm deployment compatibility.

- Require a successfully started, idle installation without teardown intent or
  unresolved work. Reject invalid/same-active targets and conflicting requests
  without creating work. There is no forced upgrade, rollback, or hook resolution.
- Atomically reserve the installation and record one change per requested target.
  Repeated requests for that target return the original change, including after
  failure, abort, completion, or restart; they do not retry hooks or select an old
  revision again. Another target, stop, and reinstall of that selector are rejected
  while the upgrade is outstanding. Notifications remain buffered; automatic
  config/election/status work resumes only after the follow-up config task succeeds.
- Use bounded tasks: fetch archive -> prepare/activate revision -> fetch config ->
  upgrade-charm -> fetch config -> config-changed. Both config fetches use the
  installation's existing service selector; new charm defaults come from the new
  revision. Each hook reads fresh authority without inserting an election between
  the two upgrade hooks. Subsequent reconciliation handles leadership changes.
- Prepare a private revision under
  `instances/<install-task>/revisions/<deployment-task>/charm`, outside the artifact
  cache. Extract verified new bytes, retain untracked charm-written files and
  symlinks without following them, omit obsolete packaged files, and let new
  packaged paths win collisions. Empty obsolete directories are not copied.
  Retained directory permissions are preserved unless the new archive explicitly
  supplies that directory, in which case the new packaged permissions apply.
  Unlike Juju's explicit-directory manifest deletion, untracked data beneath an
  obsolete packaged directory is retained. Untracked special files fail
  preparation. The original directory and cached archives are retained.
- Publish the prepared revision atomically before checkpointing its active path
  and checksum. An interrupted preparation can reconcile its task-owned published
  directory without re-copying mutable data. Hooks/deployment are serialized by
  the shared runner; external filesystem work takes place outside the state lock.
  Filesystem publication and the state checkpoint are separate recovery boundaries.
- Keep the new revision active if a subsequent hook fails; do not silently revert
  it. Outstanding upgrade intent fences ordinary work and teardown after failure
  or abort. Existing queued/pending/done/committed recovery and adapter-specific
  recognized-cancellation policy apply. Known success recovers commit-only and
  uncertain execution is not automatically replayed. Upgrade does not impose
  stop/remove workload statuses or create another startup lifecycle.

## State, scheduling, and recovery

The overlord owns one `State`. Callers must hold its lock while reading or
modifying state. Unlocking modified state synchronously checkpoints it; the
backend writes and syncs a temporary JSON file, renames it over `state.json`,
and syncs the parent directory.

The state engine runs registered managers' `Ensure` methods. The task runner
is registered after the domain managers so their work can be scheduled in the
same pass. `EnsureBefore` requests an earlier pass when new work or a task
transition makes progress possible; a periodic pass also runs every five
minutes.

The generic task runner supports concurrent runnable tasks, dependencies,
scheduled retries, waits, aborts, optional undo handlers, and cleanup handlers.
Charm fetch, unpack, hook execution, and config fetch register only forward
handlers. Ordinary handler errors fail the task; retry support in the engine
does not mean charm download or hook failures are automatically retried.

On restart, the overlord loads the checkpoint and handlers may be entered again.
Fetch/unpack reconcile existing files. Hooks use a durable phase journal that
is separate from task-runner status:

| Hook phase | Meaning and recovery |
| --- | --- |
| `queued` | Execution has not begun; prepare and execute normally. |
| `pending` | Invocation inputs were checkpointed before runtime execution; after interruption its outcome is uncertain, so fail rather than blindly replay. |
| `done` | Success or an intentional skip and its result were checkpointed; perform local commit only. |
| `committed` | Local lifecycle bookkeeping and result propagation were recorded; finish task bookkeeping without executing the charm again. |

Commit-only recovery uses saved inputs/results without querying services. Old
in-flight hook tasks without phases are conservatively treated as uncertain.
Hook errors gate later execution for that checksum, with leadership election
gates managed separately by epoch. The prototype requeues recognized context
cancellation; abrupt interruption leaves `pending`. This cancellation policy is
specific to the adapter and is not a general guarantee that external effects
can safely be retried. A user-facing hook retry/resolve API is not implemented.

State checkpoints, filesystem operations, charm effects, and any future
controller acknowledgement are separate commits. The hook's `committed` phase
is local bookkeeping, not a controller acknowledgement. Shutdown stops ensure
scheduling and task handlers, cancels/waits for subscriptions, removes state
observers, and checkpoints the resulting state.

## API and observability

The daemon exposes:

| Endpoint | Operations |
| --- | --- |
| `/v1/charms` | Submit an asynchronous install, upgrade, stop, or remove. |
| `/v1/changes` | List changes, filtered by readiness. |
| `/v1/changes/{id}` | Inspect or abort a change. |
| `/v1/changes/{id}/wait` | Wait for a terminal outcome, optionally with a timeout. |
| `/v1/notices` | List or long-poll notices; create custom notices. |
| `/v1/notices/{id}` | Inspect a notice. |
| `/health`, `/ready` | Process health and daemon readiness. |

Change creation and status transitions generate `change-update` notices.
Notices also support custom events and warnings. Notice acknowledgement in the
CLI is tracked per socket in the user's configuration directory, separately
from daemon state.

On Linux, Unix peer credentials identify the caller, with UID 0 treated as an
administrator. Notice handlers enforce user visibility and require an
authenticated UID. The charm and change endpoints currently do not apply those
per-user checks; access to the local socket is their access boundary.

## Current scope and next milestones

The implemented local lifecycle includes archive installation, install/config/
leadership/start/update-status/stop/remove/upgrade-charm hooks, local artifact upgrades,
and hook recovery. Resident charm execution,
real Juju controller integration, a resident event protocol, relations,
resident upgrade/removal operations and resident activation are not implemented.
There is also no instance inventory API.

Go tests cover the service clients, managers, adapter, startup gates, and
restoration of actual hook checkpoints. The LXD-backed scenarios in
[tests/spread/README.md](tests/spread/README.md) exercise real daemon processes,
generated hook-based charms, ordering, serialization, cancellation/interruption,
and recovery. They do not demonstrate resident execution or Juju integration.

Update-status Spread scenarios have a five-second per-scenario limit. A Go build
overlay substitutes only the runtime manager's clock/deadline-wakeup provider in
a separate test binary. The fixture advances that clock explicitly and the test
provider bounds ensure wakeups to 5ms; the production binary uses real time and
normal ensure deadlines. Interval validation, jitter, version consumption, hook
execution, and recovery use the same code in both binaries. There is no production
test endpoint, shortened model interval, or extra scheduling loop.

The next resident-runtime work is to finish the Juju 4.1 and Pebble baseline
assessment, define the adapter's compatibility role, define the resident process
contract and instance state, implement supervision, and prove a controller-driven
resident lifecycle.
[PLAN.md](PLAN.md) records the staged milestones, acceptance criteria, and
subsequent capability coverage.
