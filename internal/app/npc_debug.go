package app

import (
	"fmt"
	"image/color"
	"os"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"
	"github.com/hajimehoshi/ebiten/v2/vector"

	"raytracer/internal/npc"
)

func (g *Game) handleNPCDebugKeys() {
	if inpututil.IsKeyJustPressed(ebiten.KeyN) {
		g.npcDebug = !g.npcDebug
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyP) {
		g.dumpNPCPoses()
	}
}

func (g *Game) drawNPCDebug(screen *ebiten.Image) {
	if !g.npcDebug || g.npcs == nil {
		return
	}
	lines := g.npcs.DebugLines()
	for _, ln := range lines {
		x0, y0, ok0 := g.cam.ProjectPoint(g.rw, g.rh, ln.From)
		x1, y1, ok1 := g.cam.ProjectPoint(g.rw, g.rh, ln.To)
		if !ok0 || !ok1 {
			continue
		}
		vector.StrokeLine(screen, float32(x0), float32(y0), float32(x1), float32(y1), 1.5, debugLineColor(ln.Kind), true)
	}
}

func (g *Game) dumpNPCPoses() {
	if g.npcs == nil {
		return
	}
	frame := int(g.elapsed * 60)
	path := fmt.Sprintf("npc_pose_%d.jsonl", frame)
	f, err := os.Create(path)
	if err == nil {
		err = npc.WritePoseRecords(f, g.npcs.PoseRecords(frame))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		g.reloadMsg = fmt.Sprintf("pose dump failed: %v", err)
	} else {
		g.reloadMsg = fmt.Sprintf("pose dump → %s", path)
	}
	g.reloadMsgAt = time.Now()
}

func debugLineColor(kind string) color.RGBA {
	switch kind {
	case "travel":
		return color.RGBA{255, 120, 180, 230}
	default:
		return color.RGBA{120, 180, 255, 220}
	}
}
