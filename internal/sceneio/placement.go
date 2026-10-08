package sceneio

import "fmt"

// placementDTO places an extent-based primitive (box, hole, cylinder, cone,
// document, screen). Two spellings:
//
//   - vectors: pos = [x, y, z] (minimum corner) or center = [x, y, z]
//     (geometric center). With pos, anchor = [ax, ay, az] says which point of
//     the extent pos marks, as a fraction per axis: 0 the minimum, 0.5 the
//     middle, 1 the maximum (default [0, 0, 0]). So pos + anchor [0.5, 0, 0.5]
//     is the bottom center.
//   - scalars (older files and tests): pos_* or center_* per axis, at most one
//     of the two on each axis; axes may be mixed. Omitted axes are 0.
//
// A table uses one spelling or the other, not both.
type placementDTO struct {
	Pos    *vec3 `toml:"pos"`
	Center *vec3 `toml:"center"`
	Anchor *vec3 `toml:"anchor"`

	PosX    *float64 `toml:"pos_x"`
	PosY    *float64 `toml:"pos_y"`
	PosZ    *float64 `toml:"pos_z"`
	CenterX *float64 `toml:"center_x"`
	CenterY *float64 `toml:"center_y"`
	CenterZ *float64 `toml:"center_z"`
}

func (p placementDTO) hasScalar() bool {
	return p.PosX != nil || p.PosY != nil || p.PosZ != nil ||
		p.CenterX != nil || p.CenterY != nil || p.CenterZ != nil
}

func (p placementDTO) validate() error {
	if p.Pos != nil && p.Center != nil {
		return fmt.Errorf("cannot set both pos and center")
	}
	if p.Anchor != nil && p.Pos == nil {
		return fmt.Errorf("anchor needs pos")
	}
	if (p.Pos != nil || p.Center != nil) && p.hasScalar() {
		return fmt.Errorf("cannot mix pos/center vectors with pos_*/center_* fields")
	}
	if p.PosX != nil && p.CenterX != nil {
		return fmt.Errorf("cannot set both pos_x and center_x")
	}
	if p.PosY != nil && p.CenterY != nil {
		return fmt.Errorf("cannot set both pos_y and center_y")
	}
	if p.PosZ != nil && p.CenterZ != nil {
		return fmt.Errorf("cannot set both pos_z and center_z")
	}
	return nil
}

// corner returns the minimum-corner position from placement and positive
// extents along +X, +Y, +Z.
func (p placementDTO) corner(extX, extY, extZ float64) (x, y, z float64, err error) {
	if err = p.validate(); err != nil {
		return 0, 0, 0, err
	}
	ext := [3]float64{extX, extY, extZ}
	switch {
	case p.Pos != nil:
		var c [3]float64
		for i := range c {
			c[i] = p.Pos[i]
			if p.Anchor != nil && p.Anchor[i] != 0 {
				c[i] -= p.Anchor[i] * ext[i]
			}
		}
		return c[0], c[1], c[2], nil
	case p.Center != nil:
		return p.Center[0] - extX/2, p.Center[1] - extY/2, p.Center[2] - extZ/2, nil
	}
	if p.PosX != nil {
		x = *p.PosX
	} else if p.CenterX != nil {
		x = *p.CenterX - extX/2
	}
	if p.PosY != nil {
		y = *p.PosY
	} else if p.CenterY != nil {
		y = *p.CenterY - extY/2
	}
	if p.PosZ != nil {
		z = *p.PosZ
	} else if p.CenterZ != nil {
		z = *p.CenterZ - extZ/2
	}
	return x, y, z, nil
}

// extentSize resolves size = [w, h, d] against the scalar width / height /
// depth fields; a table sets one spelling or the other.
func extentSize(size *vec3, w, h, d float64) (float64, float64, float64, error) {
	if size == nil {
		return w, h, d, nil
	}
	if w != 0 || h != 0 || d != 0 {
		return 0, 0, 0, fmt.Errorf("cannot set both size and width/height/depth")
	}
	return size[0], size[1], size[2], nil
}
