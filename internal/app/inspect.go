package app

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
)

// inspectMaxDist bounds the inspect ray; far enough for any authored scene.
const inspectMaxDist = 2000

// handleInspect names the primitive under the crosshair and opens its scene
// file at the authored line in VS Code: I opens the primitive's own line,
// Shift+I the outermost [[include]] that placed it (the line to edit to move
// or swap the whole object). The full include chain goes to the log.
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

	target := chain[0]
	if ebiten.IsKeyPressed(ebiten.KeyShiftLeft) || ebiten.IsKeyPressed(ebiten.KeyShiftRight) {
		target = chain[len(chain)-1]
	}
	msg := fmt.Sprintf("%s → %s:%d", hit.Kind, displayPath(target.File), target.Line)
	if len(chain) > 1 {
		msg += fmt.Sprintf("  (%d includes deep; Shift+I = outermost)", len(chain)-1)
	}
	if err := openInEditor(target.File, target.Line); err != nil {
		msg += "  [open failed: " + err.Error() + "]"
	}
	g.inspectMsg(msg)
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

// openInEditor opens file at line through the editor's URL handler, which
// works without the `code` CLI on PATH. RAYTRACER_EDITOR_SCHEME picks another
// VS Code–style handler (vscode-insiders, cursor, windsurf).
func openInEditor(file string, line int) error {
	scheme := os.Getenv("RAYTRACER_EDITOR_SCHEME")
	if scheme == "" {
		scheme = "vscode"
	}
	u := (&url.URL{Scheme: scheme, Host: "file", Path: file + ":" + strconv.Itoa(line)}).String()
	opener := "open"
	if runtime.GOOS == "linux" {
		opener = "xdg-open"
	}
	cmd := exec.Command(opener, u)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // reap; the opener exits as soon as it hands off the URL
	return nil
}
