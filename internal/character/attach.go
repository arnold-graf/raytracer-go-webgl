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
	Tori      [2]int
	prims     []spawnedPrim
	eyes      [2]vec.V // look: where the eyeballs sit, in the rig's reference pose
	joints    []vec.Pose
}

type primKind uint8

const (
	primBox primKind = iota
	primCylinder
	primSphere
	primTorus
)

type spawnedPrim struct {
	kind  primKind
	index int              // into the scene slice of that kind
	joint int              // a rig joint, or past those a joint of the face (look.go)
	local *scene.Transform // shape frame in the joint frame
}

// SpawnAttachments appends every joint shape to sc as a primitive centred on
// its local origin; ApplyPose places them.
func SpawnAttachments(rig *Rig, sc *scene.Scene) SpawnedBody {
	body := SpawnedBody{
		Boxes:     [2]int{len(sc.Boxes), len(sc.Boxes)},
		Cylinders: [2]int{len(sc.Cylinders), len(sc.Cylinders)},
		Spheres:   [2]int{len(sc.Spheres), len(sc.Spheres)},
		Tori:      [2]int{len(sc.Tori), len(sc.Tori)},
	}
	for ji, j := range rig.Joints {
		for _, s := range j.Shapes {
			surf := scene.Surface{Mat: scene.MatDiffuse, Albedo: s.Albedo, Rough: s.Rough, Reflect: s.Reflect, IOR: 1.5}
			p := spawnedPrim{joint: ji, local: poseTransform(s.Local)}
			switch s.Kind {
			case ShapeBox:
				half := s.Size.Scale(0.5)
				p.kind, p.index = primBox, len(sc.Boxes)
				sc.Boxes = append(sc.Boxes, scene.Box{Min: half.Neg(), Max: half, Surface: surf})
			case ShapeLimb:
				p.kind, p.index = primCylinder, len(sc.Cylinders)
				sc.Cylinders = append(sc.Cylinders, scene.Cylinder{
					Radius: s.Radius, YMin: -s.Length / 2, YMax: s.Length / 2, Surface: surf,
				})
			case ShapeSphere:
				p.kind, p.index = primSphere, len(sc.Spheres)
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
		case primBox:
			sc.Boxes[p.index].Xform = xf
		case primCylinder:
			sc.Cylinders[p.index].Xform = xf
		case primSphere:
			sc.Spheres[p.index].Xform = xf
		case primTorus:
			sc.Tori[p.index].Xform = xf
		}
	}
}

func poseTransform(p vec.Pose) *scene.Transform {
	return scene.RigidFromBasis(p.Pos, scene.Mat3(p.Rot.Rows()))
}
