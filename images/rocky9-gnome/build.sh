#!/usr/bin/env bash
set -euo pipefail
# SHA-256 of the Rocky Linux release signing key.
exec "$(dirname -- "$0")/../build.sh" rocky 9 3a66e521e7a4abac9768d889c7cd60a8250f59512b275cf576c8a10ff34624c1 "$@"
