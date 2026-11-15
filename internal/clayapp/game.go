// Package clayapp is clayface's ebiten.Game: Update handles input, Draw
// renders the latest ClayFrame through clayrender and draws the overlay.
package clayapp

import (
	"fmt"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/ebitenutil"

	"raytracer/internal/clay"
	"raytracer/internal/clayrender"
)

// FrameSource supplies the pose to draw at time t (seconds since start). M0
// uses clay.Dummy; M4 replaces it with the clay layer's latest held frame.
type FrameSource func(t float64) clay.Frame

// Game is the live view.
type Game struct {
	ren    *clayrender.Renderer
	source FrameSource
	start  time.Time
	frame  *ebiten.Image
	last   clay.Frame
	err    error
	// Overlay hooks: extra lines below the built-in status, and something
	// drawn over the frame (M1's camera preview).
	Status  func() []string
	Overlay func(screen *ebiten.Image)
	// OnUpdate runs once per Update before input handling; returning an error
	// ends the game with it.
	OnUpdate func() error
}

// New makes the game. The window should be a multiple of the renderer's size.
func New(ren *clayrender.Renderer, source FrameSource) *Game {
	return &Game{
		ren:    ren,
		source: source,
		start:  time.Now(),
		frame:  ebiten.NewImage(ren.W, ren.H),
	}
}

// SetSource replaces the frame source; call it before RunGame.
func (g *Game) SetSource(s FrameSource) { g.source = s }

// Update implements ebiten.Game.
func (g *Game) Update() error {
	if g.err != nil {
		return g.err
	}
	if g.OnUpdate != nil {
		if err := g.OnUpdate(); err != nil {
			return err
		}
	}
	if ebiten.IsKeyPressed(ebiten.KeyEscape) {
		return ebiten.Termination
	}
	return nil
}

// Draw implements ebiten.Game.
func (g *Game) Draw(screen *ebiten.Image) {
	t := time.Since(g.start).Seconds()
	g.last = g.source(t)
	buf, err := g.ren.Render(g.last, t)
	if err != nil {
		g.err = fmt.Errorf("render: %w", err)
		return
	}
	g.frame.WritePixels(buf)
	sw, sh := screen.Bounds().Dx(), screen.Bounds().Dy()
	op := &ebiten.DrawImageOptions{}
	op.GeoM.Scale(float64(sw)/float64(g.ren.W), float64(sh)/float64(g.ren.H))
	op.Filter = ebiten.FilterLinear
	screen.DrawImage(g.frame, op)
	if g.Overlay != nil {
		g.Overlay(screen)
	}
	msg := fmt.Sprintf("%.0f fps  GPU %.1f ms  held %d  jawOpen %.2f  cheekPuff %.2f",
		ebiten.ActualFPS(), g.ren.GPUms(), g.last.HeldFrameIndex,
		g.last.Weights[clay.JawOpen], g.last.Weights[clay.CheekPuff])
	if e := g.ren.FaceStatus(); e != "" {
		msg += "\nFACE NOT RELOADED: " + e
	}
	if g.Status != nil {
		for _, s := range g.Status() {
			msg += "\n" + s
		}
	}
	ebitenutil.DebugPrintAt(screen, msg, 6, 4)
}

// textScale is how much larger than the debug font's native size the
// overlay text appears: the screen is the window at 1/textScale of its
// size, scaled up as a whole.
const textScale = 1.5

// Layout implements ebiten.Game.
func (g *Game) Layout(outsideW, outsideH int) (int, int) {
	return max(1, int(float64(outsideW)/textScale)), max(1, int(float64(outsideH)/textScale))
}
