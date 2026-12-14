#!/usr/bin/env bash
set -euo pipefail
# SHA-256 of the Rocky Linux release signing key.
exec "$(dirname -- "$0")/../build.sh" rocky 10 be8c4f070b696e64d8ce40e59a95a57e8b5c776f0015c2fd64e14b896622bdb4 "$@"
