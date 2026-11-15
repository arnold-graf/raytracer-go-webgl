"""Runs official MediaPipe Face Landmarker on a recorded take's video.mov and
writes the landmarks for `claytool landmarkcheck` to compare against.

  claytool frames sessions/<take>       # decode with AVFoundation, as Go does
  tmp/clayface-venv/bin/python -I tools/clayface/mp_reference.py sessions/<take> [frames]

Writes <take>/reference/mediapipe_image.json (image mode: detection on every
frame) and mediapipe_video.json (video mode: tracking across frames), with
landmarks in camera pixels, the 52 blendshape scores with their category
names, and the facial transformation matrix (row-major 4x4, cm). frames
defaults to 200.
"""
import json
import os
import sys

import numpy as np
import mediapipe as mp
from mediapipe.tasks.python import BaseOptions
from mediapipe.tasks.python import vision

take = sys.argv[1]
limit = int(sys.argv[2]) if len(sys.argv) > 2 else 200
here = os.path.dirname(os.path.abspath(__file__))
task = os.path.join(here, "..", "..", "tmp", "clayface-fetch", "face_landmarker.task")
if not os.path.exists(task):
    sys.exit(f"{task} missing: run tools/clayface/fetch_models.sh")

# The frames come from `claytool frames`, decoded by AVFoundation exactly as
# the Go side sees them: OpenCV's decoder converts YUV differently by a few
# levels, which alone moves blendshapes by more than the 0.05 bar. The raw
# file is large and derived, so it is removed once read.
out_dir = os.path.join(take, "reference")
raw = os.path.join(out_dir, "frames.rgb")
if not os.path.exists(raw):
    sys.exit(f"{raw} missing: run `claytool frames {take}` first")
dims = json.load(open(os.path.join(out_dir, "frames.json")))
w, h = dims["width"], dims["height"]
data = np.fromfile(raw, dtype=np.uint8)
n = min(limit, data.size // (w * h * 3))
frames = [np.ascontiguousarray(data[i * w * h * 3 : (i + 1) * w * h * 3].reshape(h, w, 3)) for i in range(n)]
if not frames:
    sys.exit("no frames")

for mode in ("image", "video"):
    opts = vision.FaceLandmarkerOptions(
        base_options=BaseOptions(model_asset_path=task),
        running_mode=vision.RunningMode.IMAGE if mode == "image" else vision.RunningMode.VIDEO,
        num_faces=1,
        output_face_blendshapes=True,
        output_facial_transformation_matrixes=True,
    )
    rows = []
    with vision.FaceLandmarker.create_from_options(opts) as lm:
        for i, rgb in enumerate(frames):
            img = mp.Image(image_format=mp.ImageFormat.SRGB, data=rgb)
            if mode == "image":
                r = lm.detect(img)
            else:
                r = lm.detect_for_video(img, int(i * 1000 / 30))
            if not r.face_landmarks:
                rows.append({"found": False})
                continue
            pts = [[p.x * w, p.y * h, p.z * w] for p in r.face_landmarks[0]]
            bs = r.face_blendshapes[0]
            rows.append({"found": True, "lm": pts,
                         "blendshapes": [c.score for c in bs],
                         "names": [c.category_name for c in bs],
                         "matrix": [float(v) for v in r.facial_transformation_matrixes[0].reshape(-1)]})
    path = os.path.join(out_dir, f"mediapipe_{mode}.json")
    with open(path, "w") as f:
        json.dump({"width": w, "height": h, "frames": rows}, f)
    found = sum(r["found"] for r in rows)
    print(f"{mode}: {found}/{len(rows)} frames with a face -> {path}", flush=True)
os.remove(raw)
