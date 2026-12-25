#!/bin/sh
set -eu

exec python3 -B "${GC_PACK_DIR:?run this through gc: gc windows-hands go-on}/tool.py" go-on "$@"
