package character

import (
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// SpawnedBody records which scene primitives render one character.
type SpawnedBody struct {
	Boxes     [2]int
	Cylinders [2]int
	Spheres   [2]int
	prims     []spawnedPrim
}

type spawnedPrim struct {
	kind  ShapeKind
	index int // into the scene slice of that kind
	joint int
	local *scene.Transform // shape frame in the joint frame
}

// SpawnAttachments appends every joint shape to sc as a primitive centred on
// its local origin; ApplyPose places them.
func SpawnAttachments(rig *Rig, sc *scene.Scene) SpawnedBody {
	body := SpawnedBody{
		Boxes:     [2]int{len(sc.Boxes), len(sc.Boxes)},
		Cylinders: [2]int{len(sc.Cylinders), len(sc.Cylinders)},
		Spheres:   [2]int{len(sc.Spheres), len(sc.Spheres)},
	}
	for ji, j := range rig.Joints {
		for _, s := range j.Shapes {
			surf := scene.Surface{Mat: scene.MatDiffuse, Albedo: s.Albedo, Rough: s.Rough, Reflect: s.Reflect, IOR: 1.5}
			p := spawnedPrim{kind: s.Kind, joint: ji, local: poseTransform(s.Local)}
			switch s.Kind {
			case ShapeBox:
				half := s.Size.Scale(0.5)
				p.index = len(sc.Boxes)
				sc.Boxes = append(sc.Boxes, scene.Box{Min: half.Neg(), Max: half, Surface: surf})
			case ShapeLimb:
				p.index = len(sc.Cylinders)
				sc.Cylinders = append(sc.Cylinders, scene.Cylinder{
					Radius: s.Radius, YMin: -s.Length / 2, YMax: s.Length / 2, Surface: surf,
				})
			case ShapeSphere:
				p.index = len(sc.Spheres)
				sc.Spheres = append(sc.Spheres, scene.Sphere{Radius: s.Radius, Surface: surf})
			}
			body.prims = append(body.prims, p)
		}
	}
	body.Boxes[1] = len(sc.Boxes)
	body.Cylinders[1] = len(sc.Cylinders)
	body.Spheres[1] = len(sc.Spheres)
	return body
}

// ApplyPose writes primitive transforms from world joint poses.
func ApplyPose(sc *scene.Scene, body SpawnedBody, joints []vec.Pose) {
	for _, p := range body.prims {
		if p.joint >= len(joints) {
			continue
		}
		xf := poseTransform(joints[p.joint]).Compose(p.local)
		switch p.kind {
		case ShapeBox:
			sc.Boxes[p.index].Xform = xf
		case ShapeLimb:
			sc.Cylinders[p.index].Xform = xf
		case ShapeSphere:
			sc.Spheres[p.index].Xform = xf
		}
	}
}

func poseTransform(p vec.Pose) *scene.Transform {
	return scene.RigidFromBasis(p.Pos, scene.Mat3(p.Rot.Rows()))
}
