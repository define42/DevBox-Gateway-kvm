#!/usr/bin/env bash
set -euo pipefail
# Use the signed release stream for this Ubuntu codename.
exec "$(dirname -- "$0")/../build.sh" ubuntu 26.04 resolute "$@"
