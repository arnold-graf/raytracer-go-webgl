"""Runs official MediaPipe Face Landmarker on a recorded take's video.mov and
writes the landmarks for `clayface landmarkcheck` to compare against.

  tmp/clayface-venv/bin/python -I tools/clayface/mp_reference.py sessions/<take> [frames]

Writes <take>/reference/mediapipe_image.json (image mode: detection on every
frame) and mediapipe_video.json (video mode: tracking across frames), with
landmarks in camera pixels. frames defaults to 200.
"""
import json
import os
import sys

import cv2
import mediapipe as mp
from mediapipe.tasks.python import BaseOptions
from mediapipe.tasks.python import vision

take = sys.argv[1]
limit = int(sys.argv[2]) if len(sys.argv) > 2 else 200
here = os.path.dirname(os.path.abspath(__file__))
task = os.path.join(here, "..", "..", "tmp", "clayface-fetch", "face_landmarker.task")
if not os.path.exists(task):
    sys.exit(f"{task} missing: run tools/clayface/fetch_models.sh")

frames = []
cap = cv2.VideoCapture(os.path.join(take, "video.mov"))
while len(frames) < limit:
    ok, bgr = cap.read()
    if not ok:
        break
    frames.append(cv2.cvtColor(bgr, cv2.COLOR_BGR2RGB))
if not frames:
    sys.exit("no frames")
h, w = frames[0].shape[:2]
out_dir = os.path.join(take, "reference")
os.makedirs(out_dir, exist_ok=True)

for mode in ("image", "video"):
    opts = vision.FaceLandmarkerOptions(
        base_options=BaseOptions(model_asset_path=task),
        running_mode=vision.RunningMode.IMAGE if mode == "image" else vision.RunningMode.VIDEO,
        num_faces=1,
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
            rows.append({"found": True, "lm": pts})
    path = os.path.join(out_dir, f"mediapipe_{mode}.json")
    with open(path, "w") as f:
        json.dump({"width": w, "height": h, "frames": rows}, f)
    found = sum(r["found"] for r in rows)
    print(f"{mode}: {found}/{len(rows)} frames with a face -> {path}", flush=True)
