# charmd

`charmd` is a small Pebble-inspired changes-and-tasks service. State is stored
as an atomic JSON checkpoint in `state.json` (or in `$CHARMD/state.json`).

The goal is a Pebble-aligned persistent charm runtime for Juju 4.1, retaining
the existing uniter as the legacy path. Resident charm execution is planned;
the current implementation installs archives and runs a local legacy hook
adapter with config/leadership notifications, startup ordering, periodic
`update-status`, explicit stop/remove and upgrades, and recovery.
That adapter launches a subprocess per hook and is distinct from the existing
Juju uniter.

See [DESIGN.md](DESIGN.md) for the architecture and persistence model,
[PLAN.md](PLAN.md) for goals and milestones, and [AGENTS.md](AGENTS.md) for
development rules.

## Build and run locally

With Go 1.27 or newer and Make installed, build from the repository root:

```bash
make build
```

The binary is written to `bin/charmd`. Start a local daemon with file-backed
services using:

```bash
cd example
./run.sh
```

The launcher builds the binary and initializes missing configuration in
`example/.runtime/`. Follow the [example walkthrough](example/README.md) to
download, install, and inspect a charm from another terminal.

## Configuration and lifecycle

Set `$CHARMD` to the runtime directory. Charmd reads its configuration from
`$CHARMD/config.yaml`, stores its checkpoint in `$CHARMD/state.json`, and
listens on `$CHARMD/charmd.sock`. When unset, `/var/lib/charmd/default` is
used.
Charmd discovers SHA-addressed archives through exactly one configured source:
an HTTP charm discovery service or a local source directory.

```yaml
services:
  charm-api:
    url: https://charm-discovery.example.test
  config-api:
    url: https://charm-config.example.test
  leadership-api:
    url: https://charm-leadership.example.test
```

The HTTP service receives:

```text
GET /v1/charms/<sha256>
```

and returns:

```json
{
  "name": "postgresql-k8s",
  "sha256": "<sha256>",
  "download-url": "https://archive.example.test/postgresql-k8s.charm"
}
```

Charmd downloads and verifies `download-url` against `sha256`.

For a local source, configure an absolute directory:

```yaml
services:
  charm-api:
    path: /srv/charm-source
  config-api:
    path: /srv/charm-config.yaml
  leadership-api:
    path: /srv/charm-leadership.yaml
```

For SHA `abc...`, the directory must contain both:

```text
/srv/charm-source/abc...
/srv/charm-source/abc....manifest
```

The manifest is YAML and provides the charm name plus optional metadata:

```yaml
name: postgresql-k8s
metadata:
  revision: 42
  channel: 14/stable
```

The local source archive is moved into Charmd's cache. Configured URLs must be
HTTP or HTTPS and may not include credentials.

All three services are required. The local configuration file maps archive
checksums to overrides; for example:

```yaml
charms:
  <sha256>:
    greeting: hello
```

The local leadership file maps checksums to booleans:

```yaml
charms:
  <sha256>: false
```

Use the actual 64-character checksum as the key and configuration options
defined by the charm. Local file sources emit initial entries and semantic
changes. HTTP sources supply their own notifications. See
[DESIGN.md](DESIGN.md#current-hook-adapter-and-service-contracts) for the
service contracts and [example/config.yaml](example/config.yaml) for local
endpoint configuration.

`example/download-juju-charm.sh` can populate the current directory from Juju:

```bash
example/download-juju-charm.sh juju-qa-test
```

It takes the charm name as its only argument, runs `juju download`, calculates
the archive SHA-256, and publishes `<sha256>` with `<sha256>.manifest` beside
it in the current directory.

To stage files downloaded into another directory, use:

```bash
charmd install --dir ./example <sha256>
# Short form: charmd install -d ./example <sha256>
```

The CLI moves both `<sha256>` and `<sha256>.manifest` into the local
`services.charm-api.path` from `$CHARMD/config.yaml`, then sends the usual install
request. Both files must exist, and the move requires the same filesystem. Omit
the flag when the files are already in the configured source directory.

Charm installation is asynchronous. `POST /v1/charms` accepts:

```json
{
  "action": "install",
  "sha256": "64-character hexadecimal checksum"
}
```

`sha256` is required and identifies the archive. It is persisted with the
install change.

Fetched archives are stored atomically beneath `$CHARMD/charms` as
`<sha256>.charm`. The fetch task persists the resolved download metadata and
local archive path. The install task securely unpacks the archive into
`$CHARMD/charms/<sha256>`, then a dependent task runs the legacy install hook.
The install change succeeds only after that hook completes. Configuration
notifications create separate changes; the first successful config hook
schedules start once per installation. When elected leader, `leader-elected`
takes priority over ordinary hooks. A successful start hook does not leave a
resident charm process running.

Update-status follows Juju's idle-hook scheduling: a configurable nominal interval
(default five minutes) has ±20% jitter, and the timer advances independently of
hook completion. Successful hooks consume the timer version observed when they
were selected; only an outstanding tick with no other pending work runs
`update-status`. Each update uses the latest successful configuration snapshot and
a fresh leadership read. Timer state resets on daemon restart; hook execution
progress and error gates remain durable.

Set the initial interval in `$CHARMD/config.yaml` using Juju's setting name and
documented range (1m–60m):

```yaml
update-status-hook-interval: 5m
```

Controller model-config watching is not yet connected. The runtime manager exposes
an interval-update boundary for that integration.
See [DESIGN.md](DESIGN.md#periodic-update-status) for recovery and older-checkpoint
behaviour.

Stop the latest successful installation with `charmd stop <sha256>`, or post
`{"action":"stop","sha256":"<sha256>"}` to `/v1/charms`. Like install, this
returns an asynchronous change ID; inspect it using `charmd tasks <change-id>`.
Repeated stop requests return the original change, including on failure.

Stop persists terminal intent, lets an active hook finish, and quiesces queued
and future ordinary hooks. It invokes `stop` only if `start` succeeded. Following
Juju's uniter hook semantics, workload status is set to `maintenance: stopping charm
software` before stop and becomes `maintenance` with an empty message on success,
including a missing hook. Successful commit records stopped without clearing
started. Existing hook errors still gate teardown. Restart does not resume normal
hooks or replay an uncertain stop. Daemon shutdown alone does not request charm
stop; archives and files remain available. See
[DESIGN.md](DESIGN.md#explicit-stop-local-adapter-contract) for the local contract.

After the stop change has finished successfully, remove that installation using
`charmd remove <sha256>` or `{"action":"remove","sha256":"<sha256>"}` on
`/v1/charms`. Calling remove before explicit stop completes, including while stop
is running or after stop fails, returns an error without creating removal work.
An installed charm that never started still needs a completed explicit stop
change; its stop hook is skipped, and its remove hook runs normally.

Remove returns a separate asynchronous change ID. Repeated requests return that
same change, including after failure, abort, or restart. Before the hook, workload
status is `maintenance: cleaning up prior to charm deletion`; success (including
a missing hook) sets `terminated` with an empty message. Successful commit records
terminal removal. Uncertain execution is not replayed automatically, and later
service notifications cannot resume ordinary hooks. Archives, unpacked files,
and history are retained. See
[DESIGN.md](DESIGN.md#explicit-remove-local-adapter-contract).

Upgrade an idle, successfully started installation with
`charmd upgrade <sha256> <new-sha256>`, or post this to `/v1/charms`:

```json
{"action":"upgrade","sha256":"<original-installation-sha256>","new-sha256":"<new-archive-sha256>"}
```

The returned change fetches the new archive, prepares and activates a private
revision directory, and runs `upgrade-charm` followed by `config-changed`. It keeps
the original installation's identity and started state; install/start do not run
again. Hook unit identity remains stable even if the new metadata name changes.
Untracked charm-written files and retained directory permissions are preserved,
while new packaged files
replace old content and obsolete packaged files are omitted.

**Continue using the original checksum** for configuration, leadership, further
upgrades, stop, and remove. The active artifact is recorded separately. Repeating
a target returns its original change, including after failure or restart; it does
not retry a hook or roll back to an old revision. An outstanding/failed upgrade
fences conflicting lifecycle requests and buffers ordinary notifications. The new
revision remains active after hook failure. See
[DESIGN.md](DESIGN.md#explicit-upgrade-local-adapter-contract) for recovery and the
local-adapter scope. Future relation operations will use the API, without a
relation CLI.

The CLI uses Pebble-style command names and table layouts:

```text
charmd changes
charmd tasks <change-id>
charmd install [--dir directory] <sha256>
charmd upgrade <sha256> <new-sha256>
charmd stop <sha256>
charmd remove <sha256>
charmd notices [--type TYPE] [--key KEY] [--timeout DURATION]
charmd notice <id>
charmd notice <type> <key>
charmd okay
```

With no command, `charmd` runs the daemon and serves the changes and notices API on
`charmd.sock` in the state directory. On Linux, notice access uses Unix peer
credentials; callers without authenticated credentials are denied notice access.
Handlers may be entered again after a restart. Hook recovery distinguishes
unstarted work, uncertain execution, and known success awaiting local commit;
uncertain hooks enter an error state rather than being blindly replayed. This
local commit is not a Juju controller acknowledgement.

## Continuous integration

GitHub Actions runs [Go unit tests](.github/workflows/unit-tests.yaml), the
[Spread lifecycle suite](.github/workflows/spread.yaml),
[golangci-lint](.github/workflows/golangci-lint.yaml), and
[govulncheck](.github/workflows/govulncheck.yaml) on pull requests and pushes.
All workflows also support manual runs; the vulnerability scan additionally runs
every Monday at 06:23 UTC to detect newly published advisories.

All workflows select the latest Go patch release for the version in `go.mod`.
Action revisions and tool versions are pinned in the workflows. The unit-test job
runs `go test -race -count=1 ./...`, enabling race detection and bypassing cached
test results. The Spread job configures LXD on an Ubuntu 24.04 runner and executes
all LXD scenarios. The lint job checks all packages, including tests, with
golangci-lint v2.16.0 and the repository's [configuration](.golangci.yaml). It
enables the standard linters (`errcheck`, `govet`, `ineffassign`, `staticcheck`,
and `unused`) and `gofmt`. With that golangci-lint version installed, run the same
checks locally:

```bash
golangci-lint config verify
golangci-lint run ./...
```

The vulnerability job runs `govulncheck ./...` and fails on reachable vulnerabilities.
To run the same scanner locally with an up-to-date Go toolchain:

```bash
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
```

## Lifecycle integration tests

See [tests/spread/README.md](tests/spread/README.md) for the LXD-backed legacy
hook lifecycle and recovery scenarios. These test the current local adapter,
not resident charm execution or Juju 4.1 integration.

## Testing a local charm in LXC

Run the script with a container name and a local charm archive:

```bash
./scripts/test-lxc.sh my-container ./my-charm.charm
```

If the container does not exist, the script creates it from `ubuntu:22.04`.
Existing stopped containers are started; running containers are reused.
Existing containers must contain Bash and coreutils. The container is deleted
on exit, including after failures and when an existing container was reused.
Pass `--keep` to preserve the container and its runtime files for inspection:

```bash
./scripts/test-lxc.sh --keep my-container ./my-charm.charm
```

The script builds a static Linux binary for the container's architecture
(amd64 or arm64), copies it and the charm archive into a fresh
`/var/tmp/charmd-test.*` directory, and sets `CHARMD` to that directory for
both the daemon and CLI commands. It configures the local file backend with
a SHA-addressed archive and manifest, then runs `charmd install <sha256>`
and waits for the change to complete. No charm service is needed.

The script exits unsuccessfully if startup or installation fails or times
out. Set `TIMEOUT=300` to increase the default 120-second timeout. It prints
changes and tasks and stops the daemon on exit. With `--keep`, the runtime
directory, installed charm, state, and `daemon.log` remain available. The host
requires Go (the version specified by `go.mod`), `lxc`, and `sha256sum`, with
permission to execute commands and push files into the container.

## License

Charmd contains modified source code from Canonical Pebble and is licensed
under the GNU General Public License, version 3.
