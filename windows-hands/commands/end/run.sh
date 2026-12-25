#!/bin/sh
set -eu

exec python3 -B "${GC_PACK_DIR:?run this through gc: gc windows-hands end}/tool.py" end "$@"
