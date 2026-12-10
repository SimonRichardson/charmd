# charmd

`charmd` is a small Pebble-inspired changes-and-tasks service. State is stored
as an atomic JSON checkpoint in `state.json` (or in `$CHARMD/state.json`).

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

`example/download-juju-charm.sh` can populate the current directory from Juju:

```bash
example/download-juju-charm.sh juju-qa-test
```

It takes the charm name as its only argument, runs `juju download`, calculates
the archive SHA-256, and publishes `<sha256>` with `<sha256>.manifest` beside
it in the current directory.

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
`$CHARMD/charms/<sha256>`.

The read-only commands deliberately follow Pebble's command names and table
layout:

```text
charmd changes
charmd tasks <change-id>
charmd install <sha256>
charmd notices [--type TYPE] [--key KEY] [--timeout DURATION]
charmd notice <id>
charmd notice <type> <key>
charmd okay
```

With no command, `charmd` runs the daemon and serves the changes and notices API on
`charmd.sock` in the state directory. On Linux, notice access uses Unix peer
credentials; callers without authenticated credentials are denied notice access.
Interrupted handlers may run again after a restart; handlers must therefore be
idempotent or reconcile external side effects.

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
