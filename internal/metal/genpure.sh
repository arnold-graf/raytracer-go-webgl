#!/bin/sh
# Builds the Metal shader library from internal/metal/msl/.
#
# The .metal and .h files under msl/ are the source, edited by hand, and this
# only compiles them. Run it after editing anything under msl/, then commit pure.metallib and
# pure.sha256 together.
set -eu
cd "$(dirname "$0")/../.."
OUT=internal/metal
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

xcrun -sdk macosx metal -std=metal3.0 -c "$OUT/msl/tracer.metal" -o "$TMP/pure.air"
xcrun -sdk macosx metallib "$TMP/pure.air" -o "$OUT/pure.metallib"

# A staleness stamp over msl/, so an unbuilt edit is a startup warning rather than a shader change that silently
# does nothing. Mirrors pureSourcesSHA256 in pure.go -- byte order, hence
# LC_ALL=C: a locale-aware sort puts trace_decl.h before trace_main.h.
( cd "$OUT/msl" && for f in $(ls *.h *.metal | LC_ALL=C sort); do printf '%s\n' "$f"; cat "$f"; done ) \
    | shasum -a 256 | cut -d' ' -f1 > "$OUT/pure.sha256"
printf 'wrote %s (%s) and %s\n' "$OUT/pure.metallib" \
    "$(du -h "$OUT/pure.metallib" | cut -f1)" "$OUT/pure.sha256"
