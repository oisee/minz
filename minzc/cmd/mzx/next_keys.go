package main

// --keys for --model next: scripted key presses for headless runs (and the
// window's first frames), e.g. --keys 300:SPACE --keys 420:DOWN/10 --keys
// 500:CS+5. Each entry is FRAME:KEY[+KEY...][/HOLD]: the keys are held from
// frame FRAME (counted from 0) for HOLD frames (default 5, 100 ms).

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/nextzx"
)

// nextKeyDefaultHold is how long a scripted key is held (100 ms).
const nextKeyDefaultHold = 5

type nextKeyEvent struct {
	from, to int // frames [from, to)
	matrix   [][2]int
	ext      uint16
}

// nextMatrixKeys names the 40 keys of the Spectrum matrix: row, bit.
var nextMatrixKeys = func() map[string][2]int {
	rows := [8][5]string{
		{"CS", "Z", "X", "C", "V"},
		{"A", "S", "D", "F", "G"},
		{"Q", "W", "E", "R", "T"},
		{"1", "2", "3", "4", "5"},
		{"0", "9", "8", "7", "6"},
		{"P", "O", "I", "U", "Y"},
		{"ENTER", "L", "K", "J", "H"},
		{"SPACE", "SS", "M", "N", "B"},
	}
	t := map[string][2]int{}
	for r, row := range rows {
		for b, k := range row {
			t[k] = [2]int{r, b}
		}
	}
	return t
}()

// nextExtKeyNames names the Next's extra keys (NextRegs $B0/$B1).
var nextExtKeyNames = map[string]uint16{
	"UP": nextzx.ExtUp, "DOWN": nextzx.ExtDown, "LEFT": nextzx.ExtLeft, "RIGHT": nextzx.ExtRight,
	"EDIT": nextzx.ExtEdit, "BREAK": nextzx.ExtBreak, "DELETE": nextzx.ExtDelete,
	"EXTEND": nextzx.ExtExtend, "GRAPH": nextzx.ExtGraph, "CAPSLOCK": nextzx.ExtCapsLock,
	"TRUEVIDEO": nextzx.ExtTrueVideo, "INVVIDEO": nextzx.ExtInvVideo,
	"PERIOD": nextzx.ExtPeriod, "COMMA": nextzx.ExtComma, "QUOTE": nextzx.ExtQuote,
	"SEMICOLON": nextzx.ExtSemicolon,
}

func parseNextKeys(specs []string) ([]nextKeyEvent, error) {
	var out []nextKeyEvent
	for _, s := range specs {
		bad := fmt.Errorf("--keys %q: want FRAME:KEY[+KEY...][/HOLD] (keys: A-Z, 0-9, ENTER, SPACE, CS, SS, UP, DOWN, LEFT, RIGHT, EDIT, BREAK, DELETE, EXTEND, GRAPH, CAPSLOCK, TRUEVIDEO, INVVIDEO, PERIOD, COMMA, QUOTE, SEMICOLON)", s)
		f, rest, ok := strings.Cut(s, ":")
		if !ok {
			return nil, bad
		}
		from, err := strconv.Atoi(f)
		if err != nil || from < 0 {
			return nil, bad
		}
		hold := nextKeyDefaultHold
		if k, h, ok := strings.Cut(rest, "/"); ok {
			if hold, err = strconv.Atoi(h); err != nil || hold < 1 {
				return nil, bad
			}
			rest = k
		}
		e := nextKeyEvent{from: from, to: from + hold}
		for _, k := range strings.Split(strings.ToUpper(rest), "+") {
			if rb, ok := nextMatrixKeys[k]; ok {
				e.matrix = append(e.matrix, rb)
			} else if x, ok := nextExtKeyNames[k]; ok {
				e.ext |= x
			} else {
				return nil, bad
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// applyNextKeys sets the keys held during frame (0-based) when any event is
// due or has just ended; with no events it leaves the keyboard alone.
func applyNextKeys(m *nextzx.Machine, evs []nextKeyEvent, frame int) {
	if len(evs) == 0 {
		return
	}
	m.ReleaseKeys()
	var ext uint16
	for _, e := range evs {
		if frame >= e.from && frame < e.to {
			for _, rb := range e.matrix {
				m.SetKey(rb[0], rb[1], true)
			}
			ext |= e.ext
		}
	}
	m.SetExtendedKeys(ext)
}
