#!/bin/sh
# The gchat pack's own check, for this pack's service.
set -eu
: "${GC_PACK_DIR:?gchat-2 doctor: missing Gas City pack context}"
if ! GC_PACK_DIR=$(CDPATH='' cd -- "$GC_PACK_DIR/../gchat" 2>/dev/null && pwd -P); then
    printf '%s\n' 'gchat-2 doctor: the gchat pack is not beside this one; import both from the same commit' >&2
    exit 2
fi
export GC_PACK_DIR
exec sh "$GC_PACK_DIR/doctor/gchat/run.sh" --service gchat-2
