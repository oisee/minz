//go:build !mzx_headless

package main

// The --model next window: Ebitengine at 50 ticks per second, one emulated
// frame per tick (nextLive), the TurboSound and beeper mix played through oto.
// The host mouse over the picture drives the Kempston mouse.

import (
	"errors"
	"log"
	"time"

	"github.com/ebitengine/oto/v3"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"github.com/minz/minzc/pkg/nextzx"
	"github.com/minz/minzc/pkg/spectrum"
)

// nextWindowBuild: the graphical build can open a window for --model next.
const nextWindowBuild = true

type nextGame struct {
	live    *nextLive
	screen  *ebiten.Image
	wide    *ebiten.Image // the 640x256 output, drawn when a 640-wide mode is shown
	keyMap  map[ebiten.Key][]spectrum.SpecKey
	title   string
	player  *oto.Player
	startup int
	state   [2]bool // paused, turbo at the last title update
	w, h    int     // screen size from Layout (device pixels)
}

func runNextWindow(c *nextConfig) error {
	c.wide = true
	live, err := newNextLive(c, !c.noAudio)
	if err != nil {
		return err
	}
	defer live.close()
	g := &nextGame{
		live:   live,
		screen: ebiten.NewImage(nextzx.ScreenW, nextzx.ScreenH),
		wide:   ebiten.NewImage(nextzx.WideW, nextzx.ScreenH),
		keyMap: nextKeyMap(),
	}
	if live.audio != nil {
		ctx, ready, err := oto.NewContext(&oto.NewContextOptions{
			SampleRate:   nextzx.SampleRate,
			ChannelCount: 2,
			Format:       oto.FormatSignedInt16LE,
			BufferSize:   40 * time.Millisecond,
		})
		if err != nil {
			log.Printf("Warning: audio init failed: %v", err)
			live.audio = nil
		} else {
			<-ready
			g.player = ctx.NewPlayer(live.audio)
			g.player.SetBufferSize(nextzx.SampleRate / 50 * 4 * 2) // 40 ms
			g.player.Play()
		}
	}
	ebiten.SetTPS(50)
	ebiten.SetWindowSize(nextzx.ScreenW*c.scale, nextzx.ScreenH*c.scale)
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	g.title = live.title()
	ebiten.SetWindowTitle(g.title)
	suppressStderr()
	err = ebiten.RunGame(g)
	if g.player != nil {
		g.player.Pause()
	}
	if errors.Is(err, ebiten.Termination) {
		return nil
	}
	return err
}

func (g *nextGame) Update() error {
	g.startup++
	if g.startup == 3 {
		restoreStderr()
	}
	in := nextInput{
		pause:   inpututil.IsKeyJustPressed(ebiten.KeyF1),
		step:    inpututil.IsKeyJustPressed(ebiten.KeyF6),
		restart: inpututil.IsKeyJustPressed(ebiten.KeyF5),
		turbo:   ebiten.IsKeyPressed(ebiten.KeyF4),
		quit:    inpututil.IsKeyJustPressed(ebiten.KeyF10),
	}
	in.mouseIn, in.mouseX, in.mouseY = g.cursor()
	for b, eb := range []ebiten.MouseButton{ebiten.MouseButtonLeft, ebiten.MouseButtonRight, ebiten.MouseButtonMiddle} {
		if ebiten.IsMouseButtonPressed(eb) {
			in.mouseButtons |= 1 << b
		}
	}
	if _, wy := ebiten.Wheel(); wy > 0 {
		in.mouseWheel = 1
	} else if wy < 0 {
		in.mouseWheel = -1
	}
	m := g.live.m
	m.ReleaseKeys()
	pressPCKeys(g.keyMap, func(row, bit int) { m.SetKey(row, bit, true) })
	m.SetExtendedKeys(nextExtendedKeys())
	more, err := g.live.tick(in)
	if err != nil {
		log.Printf("restart: %v", err)
	}
	// The title shows the frame number every 10 frames and follows state
	// changes at once.
	state := [2]bool{g.live.paused, g.live.turbo}
	if t := g.live.title(); t != g.title && (g.live.m.Frames()%10 == 0 || state != g.state || in.step || in.restart) {
		g.title = t
		ebiten.SetWindowTitle(t)
	}
	g.state = state
	if !more {
		return ebiten.Termination
	}
	return nil
}

// cursor returns the cursor position in Next pixels and whether it is over
// the picture of a focused window (the same placement as Draw).
func (g *nextGame) cursor() (bool, float64, float64) {
	if !ebiten.IsFocused() || g.w == 0 {
		return false, 0, 0
	}
	cx, cy := ebiten.CursorPosition()
	k := min(float64(g.w)/nextzx.ScreenW, float64(g.h)/nextzx.ScreenH)
	x := (float64(cx) - (float64(g.w)-k*nextzx.ScreenW)/2) / k
	y := (float64(cy) - (float64(g.h)-k*nextzx.ScreenH)/2) / k
	if x < 0 || y < 0 || x >= nextzx.ScreenW || y >= nextzx.ScreenH {
		return false, 0, 0
	}
	return true, x, y
}

// Draw shows the 320x256 frame, or the 640x256 one when the frame had a
// 640-wide source (the 80-column tilemap, Layer 2 640x256), in the same
// rectangle: a wide pixel is half as wide.
func (g *nextGame) Draw(screen *ebiten.Image) {
	m := g.live.m
	img, kx := g.screen, 1.0
	if m.WideActive() {
		img, kx = g.wide, 0.5
		g.wide.WritePixels(m.WideFramebuffer())
	} else {
		g.screen.WritePixels(m.Framebuffer())
	}
	sw, sh := screen.Bounds().Dx(), screen.Bounds().Dy()
	k := min(float64(sw)/nextzx.ScreenW, float64(sh)/nextzx.ScreenH)
	op := &ebiten.DrawImageOptions{Filter: ebiten.FilterNearest}
	op.GeoM.Scale(k*kx, k)
	op.GeoM.Translate((float64(sw)-k*nextzx.ScreenW)/2, (float64(sh)-k*nextzx.ScreenH)/2)
	screen.DrawImage(img, op)
}

// Layout works in device pixels, so the nearest-neighbour scaling in Draw is
// the only scaling.
func (g *nextGame) Layout(w, h int) (int, int) {
	s := ebiten.Monitor().DeviceScaleFactor()
	g.w, g.h = int(float64(w)*s), int(float64(h)*s)
	return g.w, g.h
}
