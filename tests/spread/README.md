# Lifecycle integration tests

Run `spread -v` from the repository root with Go, Python 3, Spread, and a configured LXD
installation available on the host. Use `spread -list` to list scenarios, or
`spread -v tests/spread/initial-leader` to run one scenario. For scheduling
regressions, use `spread -repeat 5`.

The [Spread GitHub Actions workflow](../../.github/workflows/spread.yaml) installs
the pinned Spread version, configures LXD 5.21/stable on an Ubuntu 24.04 runner,
and runs `spread -v lxd:` on pull requests, pushes, and manual dispatches. Go is
selected from `go.mod` using the latest patch release. The LXD setup action grants
the runner socket access and configures the bridge firewall rules required for
containers on GitHub-hosted runners.

Run `spread -v tests/spread/update-status` for periodic status hooks through
dispatch and standalone entry points, including failure, cancellation, interruption,
ordinary-work priority and tick consumption, unprepared-tick loss on restart,
and commit-only recovery variants. Every variant
has a five-second execution timeout and advances a controlled clock instantly.

Run `spread -v tests/spread/stop` for explicit stop through the CLI, with dispatch
and standalone handlers, missing handlers, unstarted and actively starting charms,
queued-work quiescence, failure/prior-error gates, cancellation/interruption, and
queued/executed/committed recovery. Each variant also has a five-second execution
timeout. These scenarios verify uniter stop workload-status semantics and persistent
stop intent across daemon restart and later configuration/leadership notifications.

Run `spread -v tests/spread/remove` for explicit removal after successful stop.
These five-second variants reject removal before stop and during running/failed
stop without creating work; exercise dispatch, standalone, missing, and unstarted
handlers; and check workload status, failure, cancellation/interruption,
queued/executed/committed recovery, repeated requests, and terminal quiescence
across restarts and service notifications. Archive and unpacked directory retention
are also checked.

Run `spread -v tests/spread/upgrade` for upgrade-charm followed by config-changed
on a new private revision, with dispatch/standalone/missing handlers, new config
defaults, preserved mutable data, unchanged startup identity, conflicting requests,
failure, cancellation/interruption, and queued/executed/committed recovery for both
hooks. Fifteen five-second variants also check buffered notifications, deferred
leadership elections, and subsequent configuration and stop/remove on the active
revision. The original checksum remains the installation's service/CLI selector.
The renamed-charm variant verifies that JUJU_UNIT_NAME remains stable through
upgrade, restart, later configuration, and stop/remove.

Spread builds the current charmd source into a static Linux binary on the host
and runs it in an isolated Ubuntu 24.04 container of the same architecture.
Guests need Python 3, which is included in the Ubuntu image. No charm download
or Go installation is needed in the guest.

Each task starts a fresh daemon with a generated executable charm archive and
real filesystem charm, config, and leadership APIs. The charm invokes hookd's
`config-get`, `is-leader`, `juju-log`, and `status-set` commands. Both dispatch
and standalone hook entry points are exercised. The scenarios check complete
hook histories and terminal change statuses, including:

- Install before config before start, with start occurring once per installation.
- Install before leader-elected before initial config before start when already leader.
- Leadership gain during a blocked hook, immutable leadership and config within
  that hook, election priority over queued config, loss, and reelection.
- Semantic config deduplication, invalid updates, and watcher recovery.
- Failed install preventing all subsequent lifecycle hooks.
- Global hook serialization across two different charm installations.
- Graceful cancellation checkpointing queued work for retry after restart.
- Abrupt install/config interruption entering an error state and blocking later hooks.
- Queued, executed, and committed checkpoints resuming at the appropriate phase.
- Failed configuration preventing start, failed/interrupted start blocking later
  configuration, cancellation recovery, and persistent startup across restarts.
- Periodic update-status using the latest successful configuration, serialized
  with queued config hooks, resetting timer state on restart, pausing on error, and
  recovering queued/uncertain/executed/committed work without duplicate updates.
- Explicit stop waiting for active work, quiescing queued hooks, preserving terminal
  intent across restart, and setting maintenance before and after the stop hook.
- Explicit remove requiring completed stop, recording terminal removal, and setting
  terminated status only after success without replaying uncertain hooks.
- Explicit upgrade changing active code, retaining data and lifecycle identity,
  and running upgrade-charm then config-changed without repeating install/start.

A shared nonblocking file lock detects overlapping hooks. Gate files let the
leadership scenario queue work while a hook is demonstrably running. Polls have
deadlines; quiet windows are used only when checking that no work occurs.

The harness stops and reaps the daemon even if a scenario fails. Spread prints
the daemon log and hook history on failure before removing task scratch data.
Use Spread's `-debug` option to inspect failures interactively.

The interruption scenarios kill the daemon and active hook process group to
simulate process-tree loss. Commit-boundary scenarios restore a checkpoint derived
from a real completed invocation while the daemon is stopped. This makes the tiny
execution/commit window deterministic without adding production failpoints. The
Go recovery tests separately restore every checkpoint actually written by the
backend during hook execution.

The update-status scenarios configure Juju's minimum nominal interval (1m), then
advance a test-only clock past its jitter window (48–72 seconds) without sleeping.
Spread builds a separate `charmd-clock` binary using a Go build overlay for the
runtime clock/wakeup provider in `tests/spread/clock/timing.go`, selected with the
`spreadclock` build tag; the normal binary retains real-time scheduling.
The fixture still exercises production interval validation, jitter, manager
reconciliation, and real hook subprocesses. Recovery variants edit only stopped
checkpoints, including historical expired deadlines to verify those are ignored.
Go tests additionally verify jitter bounds, interval-change resets, idle priority,
and timer-version consumption before and during hook execution. LXD provisioning
and host binary builds are outside the per-scenario five-second execution limit.
