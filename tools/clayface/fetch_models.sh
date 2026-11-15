#!/bin/zsh
# Fetches MediaPipe Face Landmarker and converts its models to ONNX into
# assets/models/face/, and unpacks ONNX Runtime into third_party/ (gitignored).
# Needs uv. The Python environment lives in tmp/clayface-venv.
#   tools/clayface/fetch_models.sh            # convert + runtime
#   tools/clayface/fetch_models.sh --runtime  # runtime only (models are committed)
set -eu
root=${0:A:h:h:h}
cd "$root"

task_url=https://storage.googleapis.com/mediapipe-models/face_landmarker/face_landmarker/float16/1/face_landmarker.task
task_sha=64184e229b263107bc2b804c6625db1341ff2bb731874b0bcc2fe6544e0bc9ff
ort_ver=1.31.0  # must match internal/track.ORTVersion and the onnxruntime_go headers
ort_url=https://github.com/microsoft/onnxruntime/releases/download/v$ort_ver/onnxruntime-osx-arm64-$ort_ver.tgz
ort_sha=1031b36dd3bdaa8d976a6130d9cf2a05e9be320b93ae804f8427b91dc3432afc

work=tmp/clayface-fetch
mkdir -p "$work"

check() { # file sha
  local got=$(shasum -a 256 "$1" | cut -d' ' -f1)
  [[ $got == $2 ]] || { print -u2 "$1: sha256 $got, want $2"; exit 1 }
}

if [[ ! -e third_party/onnxruntime-osx-arm64-$ort_ver/lib/libonnxruntime.$ort_ver.dylib ]]; then
  print "onnxruntime $ort_ver: downloading"
  curl -fsSL -o "$work/ort.tgz" "$ort_url"
  check "$work/ort.tgz" $ort_sha
  tar xzf "$work/ort.tgz" -C third_party
fi
print "onnxruntime $ort_ver: third_party/onnxruntime-osx-arm64-$ort_ver"
[[ ${1:-} == --runtime ]] && exit 0

print "face_landmarker.task: downloading"
curl -fsSL -o "$work/face_landmarker.task" "$task_url"
check "$work/face_landmarker.task" $task_sha
rm -rf "$work/task" && mkdir -p "$work/task"
unzip -q -o "$work/face_landmarker.task" -d "$work/task"

venv=tmp/clayface-venv
if [[ ! -x $venv/bin/python ]]; then
  print "python env: creating $venv"
  uv venv -q -p 3.11 "$venv"
fi
VIRTUAL_ENV=$PWD/$venv uv pip install -q -r tools/clayface/requirements.txt

out=assets/models/face
mkdir -p "$out"
for m in face_detector face_landmarks_detector face_blendshapes; do
  print "converting $m"
  "$venv/bin/python" -m tf2onnx.convert --tflite "$work/task/$m.tflite" \
    --output "$out/$m.onnx" --opset 17 2>&1 | grep -E "ERROR|Successfully" || true
done
"$venv/bin/python" -I tools/clayface/check_conversion.py "$work/task" "$out"
"$venv/bin/python" -I tools/clayface/face_geometry.py "$work/task/geometry_pipeline_metadata_landmarks.binarypb" "$out/face_geometry.json"
(cd "$out" && shasum -a 256 *.onnx face_geometry.json > SHA256SUMS)
print "done: $out"
