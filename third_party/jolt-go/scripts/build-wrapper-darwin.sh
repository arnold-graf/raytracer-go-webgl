#!/bin/zsh
# Rebuilds only libjolt_wrapper.a for darwin/arm64 against the checked-in
# libJolt.a (third_party/JoltPhysics must be the same Jolt version).
# Flags must match scripts/build-libs.sh exactly (ABI compatibility).
set -e
ROOT=${0:A:h:h:h:h}
JOLT_SRC=$ROOT/third_party/JoltPhysics
WRAPPER=$ROOT/third_party/jolt-go/jolt/wrapper
OUT=$ROOT/third_party/jolt-go/jolt/lib/darwin_arm64
OBJ=$(mktemp -d)
for src in $WRAPPER/*.cpp; do
  echo "compiling ${src:t}"
  clang++ -std=c++17 -O2 -arch arm64 -I"$JOLT_SRC" -DNDEBUG \
    -DJPH_DISABLE_CUSTOM_ALLOCATOR -DJPH_PROFILE_ENABLED -DJPH_DEBUG_RENDERER -DJPH_OBJECT_STREAM \
    -c "$src" -o "$OBJ/${${src:t}%.cpp}.o"
done
rm -f "$OUT/libjolt_wrapper.a"
ar rcs "$OUT/libjolt_wrapper.a" $OBJ/*.o
rm -rf "$OBJ"
ls -l "$OUT/libjolt_wrapper.a"
