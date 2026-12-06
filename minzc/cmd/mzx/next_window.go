//go:build !mzx_headless

package main

// The --model next window: Ebitengine at 50 ticks per second, one emulated
// frame per tick (nextLive), the TurboSound and beeper mix played through oto.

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
	keyMap  map[ebiten.Key][]spectrum.SpecKey
	title   string
	player  *oto.Player
	startup int
	state   [2]bool // paused, turbo at the last title update
}

func runNextWindow(c *nextConfig) error {
	live, err := newNextLive(c, !c.noAudio)
	if err != nil {
		return err
	}
	defer live.close()
	g := &nextGame{
		live:   live,
		screen: ebiten.NewImage(nextzx.ScreenW, nextzx.ScreenH),
		keyMap: buildKeyMap(),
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
	m := g.live.m
	m.ReleaseKeys()
	pressPCKeys(g.keyMap, func(row, bit int) { m.SetKey(row, bit, true) })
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

func (g *nextGame) Draw(screen *ebiten.Image) {
	g.screen.WritePixels(g.live.m.Framebuffer())
	sw, sh := screen.Bounds().Dx(), screen.Bounds().Dy()
	k := min(float64(sw)/nextzx.ScreenW, float64(sh)/nextzx.ScreenH)
	op := &ebiten.DrawImageOptions{Filter: ebiten.FilterNearest}
	op.GeoM.Scale(k, k)
	op.GeoM.Translate((float64(sw)-k*nextzx.ScreenW)/2, (float64(sh)-k*nextzx.ScreenH)/2)
	screen.DrawImage(g.screen, op)
}

// Layout works in device pixels, so the nearest-neighbour scaling in Draw is
// the only scaling.
func (g *nextGame) Layout(w, h int) (int, int) {
	s := ebiten.Monitor().DeviceScaleFactor()
	return int(float64(w) * s), int(float64(h) * s)
}
