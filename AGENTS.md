# Repository instructions

These instructions apply throughout this repository.

## Required reading and direction

Before planning or implementing a change, read [PLAN.md](PLAN.md) and
[DESIGN.md](DESIGN.md). Following both documents is mandatory. The plan defines
the goal, milestones, and acceptance criteria; the design defines the
architecture, current behaviour, and unresolved decisions.

Implement within that direction. Do not silently replace the architecture,
invent answers to open design questions, or mark planned features as already
implemented. When a requested change alters the architecture or scope, record
the decision and update the relevant documents before implementing behaviour
that depends on it. Keep the plan and design consistent with the code.

## Project goal

Charmd is the new persistent charm runtime path for Juju 4.1. The existing
`juju/juju` uniter remains the legacy path. Charmd follows the architecture of
`canonical/pebble` and manages resident charm processes whose desired lifetime
extends from activation until removal.

The current implementation installs archives and runs a local legacy hook
adapter, including configuration/leadership notifications, startup ordering,
periodic update-status, explicit stop/remove, local upgrades, and durable hook recovery. It still launches
a subprocess per hook. Do not confuse that prototype with a resident charm runtime,
the existing Juju uniter, or completed controller integration.

## Architectural rules

### Pebble alignment

- Follow Pebble's daemon -> overlord -> managers/shared state/task runner model.
  Align behaviour as well as terminology.
- Before extending lifecycle management, process supervision, state, or API
  machinery, inspect the relevant Pebble implementation at the reference
  revision recorded in the design. If no baseline has been selected, resolve
  that prerequisite rather than claiming upstream parity.
- Reuse or adapt established patterns where appropriate. Document intentional
  differences and retain attribution for adapted source.
- Do not introduce a parallel scheduler, persistence store, process supervisor,
  or uncoordinated background loop that bypasses manager lifecycle and state
  ownership. Manager-owned background activities must have explicit shutdown
  and reconciliation behaviour.

### Responsibility boundaries

- Keep HTTP handlers thin: validate/decode, delegate, and encode responses.
  Keep runtime policy out of handlers, the CLI, and the client library.
- The overlord owns the shared state and coordinates manager lifecycle.
  Managers own domain policy and reconciliation; the task runner executes
  bounded operations.
- Keep generic state/task machinery independent of Juju-specific policy and
  protocol details. Put controller integration behind explicit interfaces.
- Keep SHA-addressed artifacts separate from unit identity, mutable instance
  data, active charm selection, and process identity.
- The current checksum-keyed service state, initially artifact-local hook execution, and
  global hook serialization are prototype constraints. Do not turn them into
  assumptions of the resident instance model. `Runtime.RunHook` describes the
  current adapter, not an established resident-process protocol.

### Persistent execution and legacy coexistence

- Charmd is a resident daemon. CLI commands are clients of it, not owners of a
  running charm's lifetime.
- A charm on the new path is a resident process that handles successive events.
  Do not substitute one subprocess per event or reproduce the legacy hook loop
  as the target execution model.
- Use changes/tasks for bounded install, activation, upgrade, and removal
  transitions. Do not keep a task running for the lifetime of the charm.
  Ongoing supervision belongs to a manager.
- Preserve the existing uniter as a separate legacy path. Runtime selection
  must leave exactly one execution owner per unit; never run both paths for the
  same unit simultaneously.
- Keep the in-tree `internals/runtime/legacy` adapter distinct from the existing
  Juju uniter. Document and decide its compatibility role before expanding it
  into a supported deployment path. Preserve meaningful existing coverage while
  evolving the runtime boundary.
- Process restart is not instance removal. A removed instance must not be
  restarted by reconciliation or a stale event.

### State, concurrency, and recovery

- Hold the shared state lock for state reads and mutations. Release it around
  external I/O, process waits, and event exchanges; checkpointing performed by
  state unlock remains part of the persistence contract.
- Persist the intent and progress needed to reconcile interrupted operations.
  Treat controller notifications and reconnect snapshots as inputs to
  reconciliation, not unconditional commands to repeat work.
- Define authoritative state and local journal ownership before introducing a
  second representation of controller state.
- Serialize conflicting transitions for an instance. Do not assume task
  dependencies within one change prevent conflicts with another change.
- Do not assume state checkpoints, filesystem effects, process execution, and
  controller acknowledgement form one transaction. Distinguish known completed
  work from uncertain outcomes and define duplicate/retry handling.
- Do not promise exactly-once external effects or blindly retry arbitrary charm
  events. Retry, resolution, acknowledgement, and shutdown policies must follow
  the documented runtime contract.
- Preserve the distinction between unstarted, uncertain, executed, and committed
  work. The prototype's local hook commit is not a controller acknowledgement;
  its recognized-cancellation retry policy must not be generalized to resident
  events without an explicit contract.
- Keep service subscription lifecycle owned by managers: persist notifications,
  reconcile through shared state/runner, cancel subscriptions, and wait at stop.
  Respect existing source semantics: config comparison belongs to its source,
  while the leadership service reports authority rather than granting Charmd a
  lease. Versioning/replay changes must be documented as protocol decisions.

## Implementation and verification

- Use the milestones in `PLAN.md` to choose the next slice. Resolve prerequisite
  contracts before implementing dependent runtime behaviour.
- Keep current behaviour, target architecture, and proposals clearly labelled
  in documentation. Pin the Juju 4.1 and Pebble reference revisions before
  making version-specific compatibility claims.
- Keep changes consistent with existing Go package structure and conventions.
  Prefer narrow dependency interfaces over coupling generic machinery to Juju.
- For behaviour changes, run relevant Go tests; `go test ./...` is the repository
  suite. Add meaningful coverage for lifecycle ordering, repeated inputs,
  interruption, recovery, and removal when those behaviours are introduced.
- Use [tests/spread/README.md](tests/spread/README.md) for the LXD-backed legacy
  lifecycle scenarios and their requirements. They do not establish resident
  runtime or Juju 4.1 integration support. Do not use the manual LXC helper with
  a container that must be retained; it deletes the selected container unless
  `--keep` is supplied.
- For documentation-only changes, review claims and links and run whitespace
  checks. Report verification performed and any checks that could not run.
- Mark plan items complete only after their acceptance criteria are verified.
