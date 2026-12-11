# Charmd implementation plan

## Goal

Introduce Charmd as the persistent charm runtime for **Juju 4.1**, providing a
new execution path alongside the existing uniter in `juju/juju`. The existing
uniter remains supported as the **legacy path**.

On the Charmd path, a charm runs as a resident process whose desired lifetime
extends from activation until removal. Events are delivered to that process;
finishing an event does not end the process. Failures, restarts, and upgrades
may replace a process without ending the charm instance's lifecycle.

Charmd must align with `canonical/pebble`: a daemon exposing an API over an
overlord, shared persistent state, managers, an ensure loop, and a task runner.
Pebble's process supervision patterns are the architectural reference for
managing resident charms.

Read this plan together with [DESIGN.md](DESIGN.md), which describes the
architecture and current implementation, and [AGENTS.md](AGENTS.md), which sets
the repository's development rules. Implementation must follow both this plan
and the design. Unresolved choices below are not implied decisions.

## Outcomes

- Juju explicitly selects either the legacy uniter or the Charmd runtime for a
  unit. Only one execution path owns that unit at a time.
- Charmd runs as a persistent daemon, independently of individual CLI requests.
- An activated charm runs continuously under supervision, serving multiple
  events within the same process until removal or a lifecycle transition.
- Desired instance state, operations, and recovery progress survive restarts.
- Bounded lifecycle operations are observable through changes and tasks;
  ongoing process health is observable separately.
- Controller integration delivers the Juju capabilities required by the
  supported deployment scope without moving controller concerns into the
  generic state engine.
- Existing deployments using the legacy uniter retain their execution behaviour.

## Current foundation

The repository already provides:

- Daemon startup, a Unix-socket HTTP API, a Go client, and CLI commands.
- An overlord, state engine, managers, and dependency-aware task execution.
- Atomic JSON checkpoints, change inspection, notices, and wait/abort APIs.
- SHA-addressed discovery, archive verification, and ZIP extraction through
  dependent `fetch-charm` and `install-charm` tasks.
- A hook-oriented `Runtime.RunHook` interface and an in-tree legacy adapter,
  currently selected by the overlord, that executes `install`, `leader-elected`,
  `config-changed`, `start`, `update-status`, `stop`, `remove`, and `upgrade-charm` in separate
  subprocesses.
- Per-invocation hook tools for configuration, leadership, logging, and status,
  with configuration/leadership snapshots and locally persisted hook results.
- Configuration and leadership service clients with HTTP/SSE and local YAML
  sources, plus manager-owned subscriptions and durable notification handling.
- Durable hook phases, commit-only recovery, interruption/error gates, and
  startup state that schedules start after the first successful configuration,
  manager-owned periodic update-status scheduling, and durable terminal teardown intent.
- Go lifecycle/recovery tests, LXD-backed Spread scenarios, and a manual LXC
  helper. See [tests/spread/README.md](tests/spread/README.md) for scenario scope.

The install change now ends after the legacy install hook; configuration,
leadership, startup, and periodic status hooks are scheduled separately. This is a
local hook-execution prototype, not the resident runtime or the existing Juju uniter.
There is no runtime selector in the current overlord, resident charm supervision,
or Juju unit-agent/controller integration.

The prototype addresses configuration and leadership by original archive checksum,
executes initially in the unpacked artifact directory and after local upgrade in
a private revision directory, and serializes all hooks globally.
Its installation-task identity and startup journal are useful recovery work,
but do not yet provide independent unit identities or a resident mutable-data
model. Each configuration notification produces a change; reconnect and
duplicate semantics for the target controller protocol remain to be designed.

These additions provide reusable patterns and test coverage, not evidence that
the resident-runtime milestones below are complete. No milestone is marked
complete solely because a similarly named hook or manager exists.

## Architectural commitments

1. **Retain the legacy uniter.** Introduce a distinct execution path instead of
   rewriting the existing uniter to behave like Charmd. The in-tree legacy
   adapter is a separate local implementation, not a replacement for the Juju
   uniter or proof of compatibility with all existing charms. Its supported role
   alongside the resident runtime must be explicitly decided.
2. **Use resident charm processes.** Do not implement the new runtime as a
   command or hook subprocess launched for every event.
3. **Follow Pebble structurally and behaviourally.** Compare upstream patterns
   before extending lifecycle, supervision, state, or API machinery. Record
   deliberate differences and the reason for them.
4. **Separate operations from lifetimes.** An activation task completes when
   activation succeeds. A manager supervises the running charm after that task
   completes; a task must not remain running for the charm's entire lifetime.
5. **Reconcile durable intent with observed state.** Controller notifications
   trigger reconciliation, not an unconditional second execution of work.
6. **Keep artifacts distinct from instances.** A checksum identifies immutable
   archive content, not a unit, process, or mutable instance directory.

## Milestones

### Local adapter slice: periodic update-status

Ahead of the resident-runtime milestones, the local hook prototype now supports
`update-status`. The adapter remains a local development/test path; this does not
select it as a supported Juju deployment path or change the resident target.

- [x] Schedule bounded `update-status` changes through the runtime manager after
  successful startup, using the shared ensure loop.
- [x] Verify repeated ensures, serialization, configuration snapshots, error gates,
  stale installations, and recovery across actual persisted checkpoints.

- [x] Align timing and idle scheduling with the pinned current Juju uniter:
  configurable intervals, ±20% jitter, independent ticks, successful-hook version
  consumption, ordinary-work priority, and transient timer state on restart.

**Acceptance:** A nominal five-minute timer has ±20% jitter and can be reset by
interval updates. Update-status runs only when idle and a tick is still pending;
successful hooks consume only the version observed when they were selected.
Ticks during execution remain eligible. There is at most one pending update per
installation, no timer-debt replay after restart, and no replay of an uncertain
invocation. Go and Spread coverage verify these rules. See `DESIGN.md` for the
reference and current integration boundaries.

The order establishes dependencies. Within a milestone, implement small,
verifiable slices. Check items only when their outcomes have been demonstrated.

### Local adapter slice: explicit stop

The local adapter supports `charmd stop <sha256>` through the same
CLI/client/HTTP/change architecture as install. This is a terminal local-adapter
transition for the latest successful installation, not removal, artifact deletion,
or resident-process supervision.

- [x] Persist stop intent and a single stop change/task atomically; repeated
  requests return that change, including after failure or restart.
- [x] Finish active hooks, quiesce queued config/leadership/start/status work, and
  run stop only if startup actually succeeded. Preserve existing hook-error gates.
- [x] Verify teardown ordering, snapshots, failure, cancellation, uncertain
  interruption, commit-only recovery, and no normal-work resurrection on restart.
- [x] Exercise the CLI and real daemon in Spread variants limited to five seconds.

**Acceptance:** Stop is manager-owned bounded work using shared state and the
runner. A successful stop remains stopped across daemon restart and later service
notifications; an unstarted installation is stopped without invoking charm code.
Daemon shutdown alone never requests charm stop. See `DESIGN.md` for the contract.

### Local adapter slice: explicit remove

The local adapter supports `charmd remove <sha256>` as a bounded transition after
an explicit, successfully completed stop of the latest successful local
installation. This extends the development/test adapter; its deployment
compatibility role and the resident-runtime milestones remain open. The selected
local contract is in `DESIGN.md`.

- [x] Reject remove before explicit stop has completed successfully, without
  creating work; persist removal intent and one removal change atomically.
- [x] Run remove after successful stop bookkeeping, including for installed charms
  that never started; preserve error gates and quiesce later ordinary work.
- [x] Verify stop preconditions, repeated requests, failures, abort, cancellation,
  interruption, every persisted phase, and independent reinstall identity.
- [x] Exercise CLI/API, dispatch/standalone/missing hooks, workload status, and
  restart recovery in Go and five-second Spread variants.

**Acceptance:** Successful removal records a durable terminal marker. Requests,
service notifications, and daemon restarts cannot replay completed remove or
resurrect ordinary work. Uncertain execution is not automatically replayed.
Artifact/directory deletion and controller unit removal are separate work.

### Local adapter slice: explicit upgrade

Add `charmd upgrade <sha256> <new-sha256>` and equivalent client/API support under
the local contract in `DESIGN.md`. This is a bounded adapter extension, not resident
upgrade support. Future relation operations are API-driven, without a relation CLI.

- [x] Preserve installation lifecycle identity while recording active artifact and
  private revision directory separately; preserve untracked charm data.
- [x] Reserve upgrades atomically, serialize conflicting transitions, and buffer
  ordinary notifications until upgrade and follow-up configuration succeed.
- [x] Fetch/activate the new revision, run upgrade-charm then config-changed, and
  preserve startup flags without repeating install/start.
- [x] Verify CLI/API, repeated targets, failure/abort, cancellation/interruption,
  filesystem publication recovery, and every durable hook phase in Go and Spread.

**Acceptance:** An already-started local charm upgrades to new archive content and
processes later hooks there with preserved data. Completed hooks do not replay on
restart; uncertain hooks and failed transitions remain fenced. Stop/remove act on
the active revision after successful upgrade. Old revisions and archives remain.

### 1. Establish the Juju and Pebble baselines

- [ ] Pin the Juju 4.1 reference revision and a `canonical/pebble` reference
  revision. Do not assume an arbitrary checkout of `main` represents 4.1.
- [ ] Map the uniter's responsibilities and agent integration points, including
  controller state, leadership, charm-directory coordination, shutdown,
  migration, and platform-specific workers.
- [ ] Compare Charmd with Pebble's daemon, overlord, managers, task runner,
  service supervision, checks, and notices. Identify reusable code/patterns and
  intentional differences, retaining source attribution where code is adapted.
- [ ] Assess the in-tree hook prototype: decide its compatibility role, which
  service/recovery components to reuse, and how to separate its hook contract
  from resident execution without changing the existing Juju uniter path.
- [ ] Choose the first deployment scope: IAAS or CAAS, and the capabilities its
  first supported charm requires.
- [ ] Record the runtime selection mechanism, daemon supervision/ownership,
  number of units per daemon, and boundary of the Juju integration layer.

**Acceptance:** The design identifies concrete reference revisions, ownership
boundaries, and a bounded first integration target. The legacy path remains
available and there is no simultaneous ownership by both runtimes.

### 2. Define the resident charm contract and instance state

- [ ] Specify charm entry point, launch environment, working/data directories,
  readiness handshake, identity, and protocol version negotiation.
- [ ] Specify event envelopes, ordering, acknowledgement, duplicate handling,
  backpressure, disconnect/reconnect, and error reporting.
- [ ] Define how the charm obtains configuration, relation data, leadership,
  secrets, and other capabilities required by the initial deployment scope.
- [ ] Define durable instance state: unit identity, artifact checksum, desired
  lifecycle, observed runtime state, operation progress, and event progress.
  Replace the prototype's checksum-addressed unit assumptions and artifact-local
  working directories with explicit instance ownership; define compatibility
  for existing hook checkpoints if that prototype remains supported.
- [ ] Decide which state is authoritative in Juju and which is a local journal,
  including reconstruction and reconciliation after local state loss.
- [ ] Specify restart, graceful stop, removal, and the fate of charm processes
  when Charmd or its supervising agent stops or restarts.
- [ ] Define which hook recovery ideas transfer to resident events. The current
  `queued/pending/done/committed` journal commits local bookkeeping, not controller
  acknowledgements; its cancellation/retry policy is not a resident-event contract.

**Acceptance:** A documented protocol and state-transition model explain both
normal operation and interruption. Known completed work awaiting acknowledgement
is distinguished from work whose outcome is uncertain. No exactly-once promise
is made for arbitrary external side effects.

### 3. Implement Pebble-aligned supervision and lifecycle operations

- [ ] Introduce instance lifecycle and supervision responsibilities through
  overlord managers, following the Pebble comparison from milestone 1.
- [ ] Extend archive installation with instance preparation and activation;
  keep the SHA-addressed artifact cache separate from mutable runtime data.
- [ ] Manage process identity, readiness, exit detection, restart policy and
  backoff, graceful termination, and eventual forced termination.
- [ ] Reconcile persisted intent with actual processes after daemon restart,
  following the process ownership policy from milestone 2. Prevent duplicate
  instances and identity mistakes caused by stale process records.
- [ ] Serialize conflicting instance transitions and coordinate shared artifact
  access. Use bounded changes/tasks for transitions and managers for ongoing
  supervision.
- [ ] Expose instance desired/observed state, process health, and useful logs
  alongside operation history.

**Acceptance:** A test charm becomes ready, stays alive after activation's change
completes, recovers according to policy after failure, and stops on removal.
Restart reconciliation does not launch a duplicate instance.

### 4. Integrate Juju state and event delivery

- [ ] Add a Juju integration boundary that turns controller state into durable
  desired instance state and pending events.
- [ ] Reconcile initial snapshots, repeated notifications, reconnects, and
  controller changes arriving during an operation.
  Existing config/leadership service clients are integration building blocks,
  not controller facades or a complete durable event stream. Specify initial
  delivery, versions/cursors or equivalent recovery, and duplicate handling.
- [ ] Deliver and acknowledge events using the resident protocol, preserving
  the ordering and capability semantics agreed for the selected scope.
- [ ] Report charm readiness, unit/agent status, event outcomes, and errors to
  Juju. Define how failed events are retried or resolved by an operator.
- [ ] Wire runtime selection into the appropriate Juju agent path while keeping
  the legacy uniter path intact. Initially select the runtime at deployment;
  live switching requires a separate ownership-transfer design.

**Acceptance:** A controller-managed unit starts its assigned charm through
Charmd, processes successive events in the same process, and reports outcomes.
Repeated snapshots do not duplicate activation or completed events. A legacy
unit continues to use the existing uniter.

### 5. Prove a complete resident lifecycle

- [ ] Exercise deployment, readiness, multiple events, status reporting, and
  removal with a real Juju-managed test charm in the selected platform scope.
- [ ] Exercise charm-process failure, Charmd restart, controller disconnect, and
  agent shutdown at meaningful lifecycle and event-delivery boundaries.
- [ ] Demonstrate recovery when external work completed before its local result
  or controller acknowledgement was persisted.
- [ ] Demonstrate graceful removal and escalation when the charm does not stop,
  without allowing a removed instance to restart.
- [ ] Verify legacy-path behaviour alongside the new path and document the
  supported Juju 4.1 deployment configuration and capabilities.

**Acceptance:** One repeatable end-to-end scenario proves residency, recovery,
single runtime ownership, observability, and removal. A successful archive
installation or one successful event alone is not sufficient. Existing Spread
scenarios exercise the local legacy adapter, not resident-process or real Juju
integration acceptance.

### 6. Expand capability coverage for the 4.1 target

Use the baseline assessment to turn these potential workstreams into a concrete
release scope. Each needs protocol semantics, durable state, recovery behaviour,
and integration coverage before being described as supported.

| Workstream | Questions and outcomes |
| --- | --- |
| Relations | Membership, data visibility, event ordering, departure, and removal. |
| Leadership | Changes of leader and authority checks during execution. |
| Configuration | Versioned updates and their visibility to the running charm. |
| Actions and exec | Invocation context, results, cancellation, and coordination with events. |
| Storage and resources | Availability, attachment lifecycle, and instance access. |
| Secrets | Access, change events, rotation, expiry, and ownership. |
| Charm upgrades | Artifact activation, process replacement, protocol compatibility, and recovery. |
| Unit lifecycle | Stop/removal ordering, subordinate coordination, reboot, and migration. |
| Platform integration | Remaining IAAS/CAAS differences and workload/Pebble integration. |

- [ ] Agree the required 4.1 capability matrix and track implementation against it.
- [ ] Define upgrade and compatibility policy for the daemon, protocol, and
  persisted state.
- [ ] Define retention and cleanup for artifacts, instance data, and operation
  history.
- [ ] Validate the supported matrix while retaining legacy-path coverage.

**Acceptance:** Supported capabilities and remaining legacy-only behaviours are
explicit. An initial vertical slice is not described as full uniter replacement.

## Scope boundaries

- Preserving the legacy path is required; deleting the uniter is not a milestone.
- Live migration between execution paths is not part of the initial slice.
- Charmd's generic execution engine must not absorb Juju controller policy.
- Additional CLI commands or archive sources are secondary to proving the
  persistent runtime and controller integration.
- Full Pebble API compatibility, reuse strategy, and support for every Juju
  feature are not assumed merely from architectural alignment.

## Keeping the plan current

Record architectural decisions in `DESIGN.md` before implementing dependent
behaviour. Update this plan when scope, sequencing, or acceptance criteria
change, and keep implemented behaviour distinct from intended behaviour. Follow
the repository rules in `AGENTS.md` for every implementation change.
