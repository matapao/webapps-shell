#!/usr/bin/env bash
# Usage: installers/smoke.sh PROGRAM [127.0.0.1:PORT]. DATA keeps a test profile,
# SHIPPED selects a carried app and NAME tests renaming its menu entry.
set -euo pipefail
python=python3
if ! command -v python3 >/dev/null; then python=python; fi
exec "$python" "$(dirname "$0")/smoke.py" "$@"
