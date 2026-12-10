#!/usr/bin/env bash
# Download a named charm and publish its archive and manifest in the current directory.

set -euo pipefail

if (( $# != 1 )); then
    printf 'usage: %s <charm-name>\n' "$0" >&2
    exit 2
fi

charm_name=$1
if [[ ! $charm_name =~ ^[a-z0-9][a-z0-9-]*$ ]]; then
    printf 'invalid charm name %q\n' "$charm_name" >&2
    exit 2
fi

work_directory=$(mktemp -d)
trap 'rm -rf "$work_directory"' EXIT

(
    cd "$work_directory"
    juju download "$charm_name"
)

shopt -s nullglob
archives=("$work_directory"/*.charm)
if (( ${#archives[@]} != 1 )); then
    printf 'expected one downloaded charm archive, got %d\n' "${#archives[@]}" >&2
    exit 1
fi

checksum=$(sha256sum "${archives[0]}" | cut -d ' ' -f 1)
mv "${archives[0]}" "$checksum"
printf 'name: %s\n' "$charm_name" >"$checksum.manifest"
printf 'published %s\n' "$checksum"
