package app

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
)

// inspectMaxDist bounds the inspect ray; far enough for any authored scene.
const inspectMaxDist = 2000

// handleInspect names the primitive under the crosshair and logs its include
// chain, innermost first. It never launches an editor: the log is the whole
// output.
func (g *Game) handleInspect() {
	if g.sc == nil || !inpututil.IsKeyJustPressed(ebiten.KeyI) {
		return
	}
	fwd, right, up := g.cam.Basis()
	aspect := float64(g.rw) / float64(g.rh)
	ray := g.cam.Ray(fwd, right, up, 0, 0, aspect, camera.FOVScale)
	hit, ok := g.sc.PickPrimitive(ray, inspectMaxDist)
	if !ok {
		g.inspectMsg("inspect: nothing under the crosshair")
		return
	}
	chain := scene.SourceChain(hit.Src)
	if len(chain) == 0 {
		g.inspectMsg(fmt.Sprintf("inspect: %s #%d has no source line", hit.Kind, hit.Index))
		return
	}
	log.Printf("inspect: %s #%d at %.2f m", hit.Kind, hit.Index, hit.Dist)
	for i, r := range chain {
		arrow := "  "
		if i > 0 {
			arrow = "  <- "
		}
		log.Printf("%s%s %s:%d", arrow, r.Kind, displayPath(r.File), r.Line)
	}
}

func (g *Game) inspectMsg(msg string) {
	log.Print(msg)
	g.reloadMsg = msg
	g.reloadMsgAt = time.Now()
}

// displayPath shortens path to be relative to the working directory when it
// lies inside it.
func displayPath(path string) string {
	wd, err := os.Getwd()
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(wd, path)
	if err != nil || len(rel) >= len(path) {
		return path
	}
	return rel
}
