// rig-inspect prints a rig's reference frames and, for each gait clip (plus
// any clips named after the rig path), the swing about each model axis and
// the twist every joint reaches relative to the reference pose. Joint limits
// in the rig YAML must contain these ranges.
//
//	go run ./cmd/rig-inspect data/rigs/humanoid.yaml Death01
package main

import (
	"fmt"
	"math"
	"os"

	"raytracer/internal/character"
	"raytracer/internal/vec"
)

func main() {
	path := "data/rigs/humanoid.yaml"
	extra := []string{}
	if len(os.Args) > 1 {
		path = os.Args[1]
		extra = os.Args[2:]
	}
	r, err := character.LoadRig(path, ".")
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Printf("hip height %.3f\n", r.HipHeight)
	for i, j := range r.Joints {
		ref := r.Reference[i]
		ax := func(v vec.V) string { w := ref.Rot.Rotate(v); return fmt.Sprintf("(%+.2f %+.2f %+.2f)", w.X, w.Y, w.Z) }
		fmt.Printf("%-11s pos (%+.3f %+.3f %+.3f) len %.3f bone%s x%s z%s\n", j.Name, ref.Pos.X, ref.Pos.Y, ref.Pos.Z, j.Length, ax(j.Axis), ax(vec.New(1, 0, 0)), ax(vec.New(0, 0, 1)))
	}
	clips := []string{}
	for _, g := range r.Gaits {
		clips = append(clips, g.Clip)
	}
	clips = append(clips, extra...)
	for _, name := range clips {
		c := r.Clips[name]
		if c == nil {
			continue
		}
		fmt.Printf("\n%s (%.2fs): joint  swingX  swingY  swingZ  twist  (deg about model axes, ranges)\n", name, c.Duration)
		type rng struct{ lo, hi [4]float64 }
		rs := make([]rng, len(r.Joints))
		for i := range rs {
			rs[i] = rng{[4]float64{999, 999, 999, 999}, [4]float64{-999, -999, -999, -999}}
		}
		for t := 0.0; t < c.Duration; t += 1.0 / 30 {
			w := r.ModelPoses(r.SampleClip(name, t, nil))
			for i, j := range r.Joints {
				if j.Parent < 0 {
					continue
				}
				P0, P, C0, C := r.Reference[j.Parent], w[j.Parent], r.Reference[i], w[i]
				d := P0.Rot.Mul(P.Rot.Conj()).Mul(C.Rot).Mul(C0.Rot.Conj()).Normalize()
				if d.W < 0 {
					d = vec.Quat{X: -d.X, Y: -d.Y, Z: -d.Z, W: -d.W}
				}
				tw := C0.Rot.Rotate(j.Axis)
				// swing-twist decomposition about tw
				p := vec.V{X: d.X, Y: d.Y, Z: d.Z}
				proj := tw.Scale(p.Dot(tw))
				twist := vec.Quat{X: proj.X, Y: proj.Y, Z: proj.Z, W: d.W}.Normalize()
				swing := d.Mul(twist.Conj()).Normalize()
				ta := 2 * math.Atan2(vec.V{X: twist.X, Y: twist.Y, Z: twist.Z}.Dot(tw), twist.W)
				sv := vec.V{X: swing.X, Y: swing.Y, Z: swing.Z}
				sa := 2 * math.Atan2(sv.Len(), swing.W)
				var sx, sy, sz float64
				if sv.Len() > 1e-9 {
					sd := sv.Normalize()
					sx, sy, sz = sa*sd.X, sa*sd.Y, sa*sd.Z
				}
				const k2d = 180 / math.Pi
				v := [4]float64{sx * k2d, sy * k2d, sz * k2d, ta * k2d}
				for k := 0; k < 4; k++ {
					rs[i].lo[k] = math.Min(rs[i].lo[k], v[k])
					rs[i].hi[k] = math.Max(rs[i].hi[k], v[k])
				}
			}
		}
		for i, j := range r.Joints {
			if j.Parent < 0 {
				continue
			}
			fmt.Printf("  %-11s", j.Name)
			for k := 0; k < 4; k++ {
				fmt.Printf(" [%+5.0f %+5.0f]", rs[i].lo[k], rs[i].hi[k])
			}
			fmt.Println()
		}
	}
}
