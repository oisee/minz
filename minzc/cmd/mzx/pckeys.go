//go:build !mzx_headless

package main

import (
	"github.com/hajimehoshi/ebiten/v2"

	"github.com/minz/minzc/pkg/nextzx"
	"github.com/minz/minzc/pkg/spectrum"
)

// pressPCKeys presses, through press(row, bit), the Spectrum keys that the
// PC keys held now stand for (keyMap from buildKeyMap, plus the US-layout
// shifted punctuation and the Shift/Ctrl modifiers). Shared by the Spectrum
// machines and the --model next window.
func pressPCKeys(keyMap map[ebiten.Key][]spectrum.SpecKey, press func(row, bit int)) {
	// Detect PC modifier state
	pcShift := ebiten.IsKeyPressed(ebiten.KeyShiftLeft) || ebiten.IsKeyPressed(ebiten.KeyShiftRight)
	pcCtrl := ebiten.IsKeyPressed(ebiten.KeyControlLeft) || ebiten.IsKeyPressed(ebiten.KeyControlRight)

	// Track whether PC Shift has been "consumed" by a shifted-punctuation combo.
	// If consumed, we don't pass it through as Caps Shift.
	shiftConsumed := false

	// --- Shifted punctuation (US keyboard layout) ---
	// When PC Shift is held with a key that produces a different character,
	// translate to the correct Spectrum Symbol Shift combo.
	if pcShift {
		// Shift + number keys → symbols on US keyboard
		shiftNumMap := []struct {
			key  ebiten.Key
			spec []spectrum.SpecKey // Spectrum equivalent
		}{
			{ebiten.KeyDigit1, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key1}},    // ! → SS+1
			{ebiten.KeyDigit2, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key2}},    // @ → SS+2
			{ebiten.KeyDigit3, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key3}},    // # → SS+3
			{ebiten.KeyDigit4, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key4}},    // $ → SS+4
			{ebiten.KeyDigit5, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key5}},    // % → SS+5
			{ebiten.KeyDigit6, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key6}},    // ^ → SS+6 (↑)
			{ebiten.KeyDigit7, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key6}},    // & → SS+6 (closest)
			{ebiten.KeyDigit8, []spectrum.SpecKey{spectrum.KeySym, spectrum.KeyB}},    // * → SS+B
			{ebiten.KeyDigit9, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key8}},    // ( → SS+8
			{ebiten.KeyDigit0, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key9}},    // ) → SS+9
			{ebiten.KeyMinus, []spectrum.SpecKey{spectrum.KeySym, spectrum.Key0}},     // _ → SS+0
			{ebiten.KeyEqual, []spectrum.SpecKey{spectrum.KeySym, spectrum.KeyK}},     // + → SS+K
			{ebiten.KeySemicolon, []spectrum.SpecKey{spectrum.KeySym, spectrum.KeyZ}}, // : → SS+Z
			{ebiten.KeyQuote, []spectrum.SpecKey{spectrum.KeySym, spectrum.KeyP}},     // " → SS+P
			{ebiten.KeyComma, []spectrum.SpecKey{spectrum.KeySym, spectrum.KeyR}},     // < → SS+R
			{ebiten.KeyPeriod, []spectrum.SpecKey{spectrum.KeySym, spectrum.KeyT}},    // > → SS+T
			{ebiten.KeySlash, []spectrum.SpecKey{spectrum.KeySym, spectrum.KeyC}},     // ? → SS+C
		}
		for _, entry := range shiftNumMap {
			if ebiten.IsKeyPressed(entry.key) {
				for _, sk := range entry.spec {
					press(sk.Row, sk.Bit)
				}
				shiftConsumed = true
			}
		}
	}

	// --- Unshifted key mappings ---
	// Only apply when the key ISN'T already handled by a shift combo above.
	for key, specKeys := range keyMap {
		if !ebiten.IsKeyPressed(key) {
			continue
		}
		// Skip keys that were handled by shift combos
		if pcShift && isShiftComboKey(key) {
			continue
		}
		for _, sk := range specKeys {
			press(sk.Row, sk.Bit)
		}
	}

	// --- Modifiers ---
	// Left Shift → Caps Shift (only if not consumed by a shifted-punctuation combo)
	if ebiten.IsKeyPressed(ebiten.KeyShiftLeft) && !shiftConsumed {
		press(spectrum.KeyShift.Row, spectrum.KeyShift.Bit)
	}
	// Right Shift → Symbol Shift (standalone, for direct Spectrum SS use)
	// Only if not consumed by a shifted-punctuation combo
	if ebiten.IsKeyPressed(ebiten.KeyShiftRight) && !shiftConsumed {
		press(spectrum.KeySym.Row, spectrum.KeySym.Bit)
	}
	// Ctrl → Symbol Shift (always, for explicit SS combos)
	if pcCtrl {
		press(spectrum.KeySym.Row, spectrum.KeySym.Bit)
	}
}

// isShiftComboKey returns true if this key produces a different character
// when Shift is held on a US keyboard layout.
func isShiftComboKey(key ebiten.Key) bool {
	switch key {
	case ebiten.KeyDigit0, ebiten.KeyDigit1, ebiten.KeyDigit2,
		ebiten.KeyDigit3, ebiten.KeyDigit4, ebiten.KeyDigit5,
		ebiten.KeyDigit6, ebiten.KeyDigit7, ebiten.KeyDigit8,
		ebiten.KeyDigit9,
		ebiten.KeyMinus, ebiten.KeyEqual,
		ebiten.KeySemicolon, ebiten.KeyQuote,
		ebiten.KeyComma, ebiten.KeyPeriod, ebiten.KeySlash:
		return true
	}
	return false
}

// nextExtHostKeys are the PC keys that stand for keys of the Next's
// keyboard outside the 8x5 matrix (nextzx Ext*): the same keys and
// meanings as buildKeyMap gives them (Esc = EDIT, Tab = EXTEND), so the
// machine's matrix entry for each extra key is the combination these keys
// pressed before. Punctuation counts only without Shift (with Shift it is
// another character).
var nextExtHostKeys = []struct {
	key       ebiten.Key
	ext       uint16
	unshifted bool
}{
	{ebiten.KeyArrowUp, nextzx.ExtUp, false},
	{ebiten.KeyArrowDown, nextzx.ExtDown, false},
	{ebiten.KeyArrowLeft, nextzx.ExtLeft, false},
	{ebiten.KeyArrowRight, nextzx.ExtRight, false},
	{ebiten.KeyBackspace, nextzx.ExtDelete, false},
	{ebiten.KeyEscape, nextzx.ExtEdit, false},
	{ebiten.KeyTab, nextzx.ExtExtend, false},
	{ebiten.KeyCapsLock, nextzx.ExtCapsLock, false},
	{ebiten.KeySemicolon, nextzx.ExtSemicolon, true},
	{ebiten.KeyComma, nextzx.ExtComma, true},
	{ebiten.KeyPeriod, nextzx.ExtPeriod, true},
}

// nextKeyMap is buildKeyMap without the keys in nextExtHostKeys: on the
// Next those reach the matrix through the machine's extended keys.
func nextKeyMap() map[ebiten.Key][]spectrum.SpecKey {
	m := buildKeyMap()
	for _, e := range nextExtHostKeys {
		delete(m, e.key)
	}
	return m
}

// nextExtendedKeys returns the extended keys the PC keys held now stand
// for.
func nextExtendedKeys() uint16 {
	shift := ebiten.IsKeyPressed(ebiten.KeyShiftLeft) || ebiten.IsKeyPressed(ebiten.KeyShiftRight)
	var mask uint16
	for _, e := range nextExtHostKeys {
		if ebiten.IsKeyPressed(e.key) && !(e.unshifted && shift) {
			mask |= e.ext
		}
	}
	return mask
}
