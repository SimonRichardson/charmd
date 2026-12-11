# Run Charmd locally

These steps run the current local legacy hook adapter. You need Go 1.27 or
newer, Make, and the Juju CLI for the download helper. Run hooks from a charm
whose dependencies are available on your machine; downloading an archive does
not install its runtime dependencies.

## 1. Build and start the daemon

Start in the repository root:

```bash
make build
cd example
./run.sh
```

Keep this terminal open. `run.sh` builds the binary (so the initial `make build`
is optional), creates missing file-service configuration, and runs the daemon in
the foreground. It preserves existing configuration and state. Its generated
configuration uses absolute paths, as required by the file sources.

Runtime configuration, the socket, checkpoint, and archives live in the ignored
`example/.runtime/` directory. The checked-in `config.yaml` is a separate template
for the default `/var/lib/charmd/default` layout. To choose another runtime
directory, use `CHARMD=/absolute/path ./run.sh` and set the same value for clients.

## 2. Download a charm and initialize its service data

In a second terminal, enter this repository's `example/` directory. Set the same
runtime directory, then download a charm into the current directory:

```bash
export CHARMD="$PWD/.runtime"
./download-juju-charm.sh juju-qa-test
```

The helper prints `published <checksum>`. Set `SHA` to that 64-character
checksum, then create the configuration and leadership entries:

```bash
SHA=replace-with-the-printed-checksum

cat > "$CHARMD/charm-config.yaml" <<EOF
charms:
  "$SHA": {}
EOF

cat > "$CHARMD/charm-leadership.yaml" <<EOF
charms:
  "$SHA": false
EOF
```

The empty configuration map uses the charm's packaged defaults. Add overrides
under its checksum if needed. The leadership entry starts it as a non-leader.
The launcher initially creates empty service files; these edits notify the
running daemon.

Alternatively, put an existing charm archive at
`./<checksum>` and write a sibling `<checksum>.manifest`
containing `name: <charm-name>`. Use the archive's SHA-256 as `SHA` above.

## 3. Install and inspect the charm

In the second terminal, using the `CHARMD` and `SHA` values set above:

```bash
../bin/charmd install --dir . "$SHA"
../bin/charmd changes
../bin/charmd tasks <change-id>
```

`--dir .` (or `-d .`) moves the archive and manifest from this directory into the
configured local charm source before submitting the install request. If the files
are already in `$CHARMD/charm-source/`, omit the flag.

Replace `<change-id>` with the ID printed by install or listed by `changes`.
Install is asynchronous. Once it succeeds, configuration delivery creates a
separate change that runs `config-changed` and then `start`. Check `changes`
and `tasks` until startup has completed successfully.

Edit `$CHARMD/charm-config.yaml` to deliver later configuration changes, or
change the leadership entry to `true` to trigger `leader-elected`.

To test an upgrade, publish another archive and manifest into the same source
directory, then run:

```bash
../bin/charmd upgrade "$SHA" <new-archive-checksum>
```

Keep using the **original installation checksum** in `SHA` for service data,
further upgrades, stop, and remove.

To stop and remove the installation:

```bash
../bin/charmd stop "$SHA"
../bin/charmd tasks <stop-change-id>
# Wait for the stop change to finish successfully before requesting remove.
../bin/charmd remove "$SHA"
```

Press Ctrl+C in the daemon terminal to shut down Charmd. This preserves local
state and files; starting the daemon again with the same `CHARMD` resumes from
its checkpoint. Daemon shutdown by itself does not request charm stop or remove.
