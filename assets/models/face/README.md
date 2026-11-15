# Face models

ONNX conversions of the three models in Google's MediaPipe Face Landmarker
bundle (`face_landmarker.task`, float16 v1), made by
`tools/clayface/fetch_models.sh` with tf2onnx (opset 17). The script checks
every converted model against its TFLite original before writing it here.

| File | Input | Outputs |
| --- | --- | --- |
| `face_detector.onnx` | BlazeFace short-range, 1x128x128x3, RGB in [-1, 1] | `regressors` 1x896x16, `classificators` 1x896x1 |
| `face_landmarks_detector.onnx` | Face Mesh V2, 1x256x256x3, RGB in [0, 1] | `Identity` 478x(x, y, z) in crop pixels, `Identity_1` presence logit, `Identity_2` unused |
| `face_blendshapes.onnx` | 1x146x2 landmark pixels | 52 weights, MediaPipe channel order |

The models are © Google LLC under the Apache License 2.0 (`LICENSE`).
`SHA256SUMS` lists the committed files.
