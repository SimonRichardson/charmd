#!/usr/bin/env bash
# Build Charmd and run a local daemon with file-backed services.

set -euo pipefail

example_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_dir=$(dirname -- "$example_dir")

make -C "$repo_dir" build

CHARMD=${CHARMD:-"$example_dir/.runtime"}
mkdir -p "$CHARMD/charm-source"
CHARMD=$(cd -- "$CHARMD" && pwd)
export CHARMD

if [[ ! -e "$CHARMD/config.yaml" ]]; then
    cat > "$CHARMD/config.yaml" <<EOF
update-status-hook-interval: 5m
services:
  charm-api:
    path: "$CHARMD/charm-source"
  config-api:
    path: "$CHARMD/charm-config.yaml"
  leadership-api:
    path: "$CHARMD/charm-leadership.yaml"
EOF
fi

for service in config leadership; do
    if [[ ! -e "$CHARMD/charm-$service.yaml" ]]; then
        printf 'charms: {}\n' > "$CHARMD/charm-$service.yaml"
    fi
done

printf 'Charmd runtime: %s\n' "$CHARMD"
exec "$repo_dir/bin/charmd" "$@"
