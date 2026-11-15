"""Checks each converted ONNX model against its TFLite original on random
input. Usage: check_conversion.py <tflite dir> <onnx dir>"""
import sys
import numpy as np
import onnxruntime as ort
import tensorflow as tf

tfl_dir, onnx_dir = sys.argv[1], sys.argv[2]
rng = np.random.default_rng(1)
ok = True
for m in ["face_detector", "face_landmarks_detector", "face_blendshapes"]:
    it = tf.lite.Interpreter(model_path=f"{tfl_dir}/{m}.tflite")
    it.allocate_tensors()
    ind, outd = it.get_input_details(), it.get_output_details()
    sess = ort.InferenceSession(f"{onnx_dir}/{m}.onnx")
    x = rng.uniform(0, 1, size=ind[0]["shape"]).astype(np.float32)
    if m == "face_blendshapes":
        x *= 256  # landmark pixel coordinates
    it.set_tensor(ind[0]["index"], x)
    it.invoke()
    got = sess.run(None, {sess.get_inputs()[0].name: x})
    for g, d in zip(got, outd):
        r = it.get_tensor(d["index"])
        rel = float(np.abs(g.reshape(-1) - r.reshape(-1)).max() / max(1e-6, np.abs(r).max()))
        print(f"  {m} {d['name']}: max relative difference {rel:.2e}")
        ok &= rel < 1e-3
sys.exit(0 if ok else 1)
