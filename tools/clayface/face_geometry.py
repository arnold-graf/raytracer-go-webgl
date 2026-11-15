"""Decodes MediaPipe's geometry_pipeline_metadata_landmarks.binarypb (from
face_landmarker.task) into JSON: the canonical face mesh (468 vertices, cm,
y up, z towards the viewer) and the weighted landmark basis MediaPipe's
Procrustes solver uses for head pose.

  face_geometry.py <binarypb> <out.json>

The proto (mediapipe/tasks/cc/vision/face_geometry/proto) is small enough to
read with a hand-written wire-format decoder, so no protoc is needed:
GeometryPipelineMetadata { Mesh3d canonical_mesh = 1;
repeated WeightedLandmarkRef procrustes_landmark_basis = 2; }
Mesh3d { repeated float vertex_buffer = 3; repeated uint32 index_buffer = 4; }
WeightedLandmarkRef { uint32 landmark_id = 1; float weight = 2; }
"""
import json
import struct
import sys


def varint(b, i):
    v = s = 0
    while True:
        c = b[i]
        i += 1
        v |= (c & 0x7F) << s
        s += 7
        if c < 0x80:
            return v, i


def fields(b):
    """Yields (field number, wire type, value) for one message."""
    i = 0
    while i < len(b):
        key, i = varint(b, i)
        num, wt = key >> 3, key & 7
        if wt == 0:
            v, i = varint(b, i)
        elif wt == 1:
            v, i = b[i : i + 8], i + 8
        elif wt == 2:
            n, i = varint(b, i)
            v, i = b[i : i + n], i + n
        elif wt == 5:
            v, i = b[i : i + 4], i + 4
        else:
            raise ValueError(f"wire type {wt}")
        yield num, wt, v


def floats(wt, v):
    if wt == 2:  # packed
        return list(struct.unpack(f"<{len(v) // 4}f", v))
    return [struct.unpack("<f", v)[0]]


def uints(wt, v):
    if wt == 0:
        return [v]
    out, i = [], 0
    while i < len(v):
        x, i = varint(v, i)
        out.append(x)
    return out


data = open(sys.argv[1], "rb").read()
verts, tris, basis = [], [], []
for num, wt, v in fields(data):
    if num == 1:
        for n2, w2, v2 in fields(v):
            if n2 == 3:
                verts += floats(w2, v2)
            elif n2 == 4:
                tris += uints(w2, v2)
    elif num == 2:
        ref = {"id": 0, "weight": 0.0}
        for n2, w2, v2 in fields(v):
            if n2 == 1:
                ref["id"] = v2
            elif n2 == 2:
                ref["weight"] = floats(w2, v2)[0]
        basis.append([ref["id"], ref["weight"]])

# VERTEX_PT: x, y, z, u, v per vertex.
canonical = [[round(verts[k], 6), round(verts[k + 1], 6), round(verts[k + 2], 6)] for k in range(0, len(verts), 5)]
if len(canonical) != 468 or not basis:
    sys.exit(f"unexpected metadata: {len(canonical)} vertices, {len(basis)} basis landmarks")
with open(sys.argv[2], "w") as f:
    json.dump({"source": "MediaPipe geometry_pipeline_metadata_landmarks.binarypb",
               "units": "cm", "canonical": canonical, "triangles": tris,
               "procrustes_basis": basis}, f, separators=(",", ":"))
print(f"  face geometry: {len(canonical)} vertices, {len(tris) // 3} triangles, {len(basis)} basis landmarks")
