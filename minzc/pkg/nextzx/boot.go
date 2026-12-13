package nextzx

// Booting the real system from an SD card image.
//
// On the machine the FPGA's boot ROM loads the firmware (TBBLUE.FW) from
// the card; the firmware ("config mode") reads machines/next/config.ini and
// menu.ini (or menu.def), loads the ROMs of the chosen personality into the
// ROM memory, sets the peripheral NextRegs, writes the machine type to
// NextReg $03 and soft-resets into the machine. The model does not run the
// boot ROM or the firmware: BootFromCard does what the firmware's boot path
// does (firmware sources in the distribution repository
// gitlab.com/thesmog358/tbblue, src/firmware/app/src/boot.c main(),
// load_roms(), init_registers(), config.c load_config() and the defaults
// table, hardware.h; read, nothing copied) and then resets as the core does
// after the firmware's NextReg $02 write. From the reset on, the system's
// own ROMs run on the modelled hardware: the DivMMC ROM maps in at $0000,
// finds the card through the SPI port and loads the rest itself.
//
// What the firmware does that is not reproduced: the video mode test and the
// boot screen, the "press SPACE for menu" wait and the menu editor (the
// config.ini "default=" entry is booted), the core version check, alternative
// cores, the keymap upload ($28-$2B: the model maps keys to the matrix
// directly), the key-joystick tables, the Multiface ROM (the Multiface is not
// modelled) and NextReg $11 (one video timing family is modelled, see
// --video). Settings missing from config.ini take the firmware defaults.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// sysBoot keeps what a hard reset (NextReg $02 bit 1) needs to boot again.
type sysBoot struct {
	cfg  BootConfig
	next []byte
	div  []byte
}

// BootConfig is the personality the firmware would start.
type BootConfig struct {
	Title    string // menu entry title
	Mode     int    // 0 48K, 1 128K, 2 +3 / Next, 3 Pentagon
	ROMFile  string // in machines/next/
	DivFile  string // DivMMC ROM file, "" for none
	MFFile   string // Multiface ROM file (not used: no Multiface)
	Settings map[string]int
}

// Firmware setting defaults (config.c settingDefaults).
var fwDefaults = map[string]int{
	"scandoubler": 1, "50_60hz": 0, "timex": 1, "psgmode": 1, "intsnd": 1, "stereomode": 0,
	"turbosound": 1, "divmmc": 0, "mf": 0, "joystick1": 1, "joystick2": 3, "ps2": 1, "dma": 0,
	"scanlines": 0, "turbokey": 1, "default": 0, "timing": 8, "keyb_issue": 0, "divports": 1,
	"dac": 1, "ay48": 0, "uart_i2c": 1, "kmouse": 1, "ulaplus": 1, "hdmisound": 1, "beepmode": 0,
	"buttonswap": 0, "mousedpi": 1, "espreset": 0,
}

// fwMax is config.c settingMaxValue (values are clamped to 0..max).
var fwMax = map[string]int{
	"scandoubler": 1, "50_60hz": 1, "timex": 1, "psgmode": 3, "intsnd": 1, "stereomode": 1,
	"turbosound": 1, "divmmc": 1, "mf": 1, "joystick1": 7, "joystick2": 7, "ps2": 1, "dma": 1,
	"scanlines": 3, "turbokey": 1, "default": 255, "timing": 8, "keyb_issue": 1, "divports": 1,
	"dac": 1, "ay48": 1, "uart_i2c": 1, "kmouse": 1, "ulaplus": 1, "hdmisound": 1, "beepmode": 1,
	"buttonswap": 1, "mousedpi": 3, "espreset": 1,
}

// ParseBootConfig reads config.ini (may be empty) and menu.ini / menu.def
// as the firmware's load_config does and returns the default entry.
func ParseBootConfig(configINI, menu []byte) (BootConfig, error) {
	set := map[string]int{}
	for k, v := range fwDefaults {
		set[k] = v
	}
	for _, line := range fwLines(configINI) {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if mx, known := fwMax[k]; known {
			n := fwAtoi(v)
			if n < 0 {
				n = 0
			}
			if n > mx {
				n = mx
			}
			set[k] = n
		}
	}
	var menus []BootConfig
	for _, line := range fwLines(menu) {
		if !strings.HasPrefix(line, "menu=") || len(menus) >= 24 {
			continue
		}
		f := strings.Split(line[5:], ",")
		get := func(i, max int) string {
			if i >= len(f) {
				return ""
			}
			s := f[i]
			if len(s) > max-1 {
				s = s[:max-1]
			}
			return s
		}
		e := BootConfig{Title: get(0, 31), Mode: fwAtoi(get(1, 16)) & 0xFF, ROMFile: get(3, 15),
			DivFile: get(4, 15), MFFile: get(5, 15)}
		if e.ROMFile != "" {
			menus = append(menus, e)
		}
	}
	if len(menus) == 0 {
		return BootConfig{}, errors.New("menu.ini/menu.def: no menu line")
	}
	d := set["default"]
	if d >= len(menus) {
		d = len(menus) - 1
	}
	c := menus[d]
	// boot.c main(): a ROM file named in the menu line forces the device on;
	// "<none>" forces it off.
	if c.DivFile != "" {
		if strings.HasPrefix(c.DivFile, "<none>") {
			set["divmmc"], c.DivFile = 0, ""
		} else {
			set["divmmc"] = 1
		}
	} else if set["divmmc"] == 1 {
		c.DivFile = "esxmmc.bin"
	}
	if c.MFFile != "" {
		if strings.HasPrefix(c.MFFile, "<none>") {
			set["mf"], c.MFFile = 0, ""
		} else {
			set["mf"] = 1
		}
	}
	if c.Mode > 3 {
		return BootConfig{}, fmt.Errorf("menu entry %q: machine mode %d is not one the firmware knows", c.Title, c.Mode)
	}
	c.Settings = set
	return c, nil
}

func fwLines(b []byte) []string {
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		out = append(out, strings.TrimRight(l, "\r"))
	}
	return out
}

// fwAtoi is C atoi: leading digits, 0 when none.
func fwAtoi(s string) int {
	s = strings.TrimLeft(s, " \t")
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, _ := strconv.Atoi(s[:i])
	return n
}

// fwRegs returns the NextReg values the firmware's init_registers() and
// main() leave for the personality (boot.c), in write order.
func (c BootConfig) fwRegs() [][2]byte {
	s := c.Settings
	on := func(k string) bool { return s[k] != 0 }
	var r05, r06, r08, r09, r0a byte
	r05 = byte(s["joystick1"]&3)<<6 | byte(s["joystick2"]&3)<<4
	if s["joystick1"]&4 != 0 {
		r05 |= 0x08
	}
	if on("50_60hz") {
		r05 |= 0x04
	}
	if s["joystick2"]&4 != 0 {
		r05 |= 0x02
	}
	if on("scandoubler") {
		r05 |= 0x01
	}
	r06 = byte(s["psgmode"])
	if on("turbokey") {
		r06 |= 0x80
	}
	if on("beepmode") {
		r06 |= 0x40
	}
	if on("divmmc") {
		r06 |= 0x10
	}
	if on("mf") {
		r06 |= 0x08
	}
	if on("ps2") {
		r06 |= 0x04
	}
	for _, b := range []struct {
		k   string
		bit byte
	}{{"stereomode", 0x20}, {"intsnd", 0x10}, {"dac", 0x08}, {"timex", 0x04}, {"turbosound", 0x02}, {"keyb_issue", 0x01}} {
		if on(b.k) {
			r08 |= b.bit
		}
	}
	r09 = byte(s["scanlines"] & 3)
	if !on("hdmisound") {
		r09 |= 0x04
	}
	var mftype byte
	if on("mf") {
		switch c.Mode {
		case 0:
			mftype = 3
		case 1, 3:
			mftype = 1
		}
		if f := strings.ToLower(c.MFFile); strings.HasPrefix(f, "mf128v1.rom") || strings.HasPrefix(f, "mf128v12.rom") {
			mftype = 2
		}
	}
	r0a = byte(s["mousedpi"]&3) | mftype<<6
	if on("buttonswap") {
		r0a |= 0x08
	}
	if on("divmmc") {
		r0a |= 0x10
	}
	var hw [4]byte
	if on("ulaplus") {
		hw[3] |= 0x01
	}
	if on("dma") {
		hw[3] |= 0x02
	}
	hw[2] = 0x01
	if on("dac") {
		hw[2] = 0xFF
	}
	if on("divports") {
		hw[1] |= 0x09
	}
	if on("mf") {
		hw[1] |= 0x02
	}
	if on("uart_i2c") {
		hw[1] |= 0x14
	}
	if on("kmouse") {
		hw[1] |= 0x20
	}
	switch c.Mode {
	case 0:
		hw[0] = 0xC0
		if !on("ay48") {
			hw[2] &= 0xFE
		}
	case 1:
		hw[0] = 0xC2
	case 2:
		hw[0] = 0xDA
	case 3:
		hw[0] = 0xC6
		hw[2] &= 0xFB
	}
	m := byte(c.Mode + 1)
	return [][2]byte{{0x05, r05}, {0x06, r06}, {0x08, r08}, {0x09, r09}, {0x0A, r0a},
		{0x82, hw[0]}, {0x83, hw[1]}, {0x84, hw[2]}, {0x85, hw[3]},
		{0x03, 0x80 | m<<4 | m}}
}

// BootFromCard boots the system on the card image as the firmware would:
// it reads the configuration and the personality's ROMs from the card's FAT
// (machines/next/), installs them, sets the firmware's registers, inserts
// the card as SD card 0 and resets. nextROM / divROM, when not nil, replace
// the ROM files from the card (host copies).
func (m *Machine) BootFromCard(img *SDImage, nextROM, divROM []byte) (BootConfig, error) {
	v, err := openFAT(img)
	if err != nil {
		return BootConfig{}, err
	}
	const dir = "/machines/next/"
	cfgINI, err := v.readFile(dir + "config.ini")
	hostROMs := nextROM != nil && divROM != nil
	if err != nil && !errors.Is(err, errFATNotFound) {
		if !hostROMs {
			return BootConfig{}, err
		}
		cfgINI = nil // unreadable: the firmware's defaults
	}
	menu, err := v.readFile(dir + "menu.ini")
	if errors.Is(err, errFATNotFound) {
		menu, err = v.readFile(dir + "menu.def")
	}
	var c BootConfig
	switch {
	case err == nil:
		c, err = ParseBootConfig(cfgINI, menu)
		if err != nil {
			return c, err
		}
	case hostROMs:
		// Both ROMs given on the host and no menu on the card: boot the
		// standard Next personality (the distribution's first menu line,
		// with the Multiface ROM named so the firmware enables it).
		c, _ = ParseBootConfig(cfgINI, []byte("menu=ZX Spectrum Next,2,8,(host),(host),(host)\n"))
	default:
		return BootConfig{}, fmt.Errorf("menu.ini/menu.def: %v", err)
	}
	if nextROM == nil {
		if nextROM, err = v.readFile(dir + c.ROMFile); err != nil {
			return c, err
		}
	}
	if divROM == nil && c.DivFile != "" {
		if divROM, err = v.readFile(dir + c.DivFile); err != nil {
			return c, err
		}
	}
	if err := m.BootSystem(c, nextROM, divROM); err != nil {
		return c, err
	}
	m.AttachSDCard(img)
	return c, nil
}

// BootSystem installs the personality's ROMs and registers as the firmware
// leaves them and resets into the machine. romImg holds 16 KB per ROM (1 for
// 48K, 2 for 128K and Pentagon, 4 for +3 and Next); divImg is the 8 KB DivMMC
// ROM or nil.
func (m *Machine) BootSystem(c BootConfig, romImg, divImg []byte) error {
	want := map[int]int{0: 1, 1: 2, 2: 4, 3: 2}[c.Mode] * 0x4000
	if len(romImg) < want {
		return fmt.Errorf("%s: %d bytes, the personality needs %d", c.ROMFile, len(romImg), want)
	}
	if divImg != nil && len(divImg) < PageSize {
		return fmt.Errorf("%s: %d bytes, want 8192", c.DivFile, len(divImg))
	}
	if c.Settings == nil {
		c.Settings = map[string]int{}
		for k, v := range fwDefaults {
			c.Settings[k] = v
		}
		if divImg != nil {
			c.Settings["divmmc"] = 1
		}
	}
	if m.fs != nil {
		return errors.New("a system boot cannot be combined with the esxDOS file traps (--sd)")
	}
	m.sys = &sysBoot{cfg: c, next: romImg, div: divImg}
	m.hardReset()
	return nil
}

// hardReset is the firmware's path again: ROMs, registers, soft reset.
func (m *Machine) hardReset() {
	s := m.sys
	for i := range m.rom {
		m.rom[i] = 0xFF
	}
	n := map[int]int{0: 1, 1: 2, 2: 4, 3: 2}[s.cfg.Mode]
	copy(m.rom[:n*0x4000], s.next)
	for i := range m.div.rom {
		m.div.rom[i] = 0xFF
	}
	if s.div != nil {
		copy(m.div.rom[:], s.div)
	}
	m.romLoaded = true
	m.resetRegs() // a hard reset of the core, then the firmware's writes
	m.Regs[0x8C] = 0
	m.machType = 0
	for _, rv := range s.cfg.fwRegs() {
		if rv[0] == 0x03 {
			// config mode: the type is taken (zxnext.vhd nr_03_config_mode)
			m.machType = rv[1] & 7
			m.Regs[0x03] = rv[1]&0x70 | m.machType
			continue
		}
		m.Regs[rv[0]] = rv[1]
	}
	m.Regs[0x11] = 0 // firmware set_video_mode(): timing from config "timing=" (8: mode 0)
	if t := s.cfg.Settings["timing"]; t < 8 {
		m.Regs[0x11] = byte(t)
	}
	m.softReset()
	m.Regs[0x02] = 0x01 // the last reset was a soft reset
}

// resetFromReg handles a NextReg $02 write with bit 0 or 1 set.
func (m *Machine) resetFromReg(v byte) {
	if v&2 != 0 {
		m.hardReset() // reboot: the firmware's path again, which ends in a soft reset
		return
	}
	m.softReset()
	m.Regs[0x02] = 0x01
}

// write03 applies a NextReg $03 write outside config mode (nextreg.txt $03,
// zxnext.vhd): bit 7 with bit 3 clear and no user lock changes the display
// timing (bits 6-4), bit 3 toggles the user lock, the machine type changes
// only in config mode (not modelled: the type stays). It returns the
// read-back value.
func (m *Machine) write03(v byte) byte {
	if m.machType == machLegacy {
		return v
	}
	cur := m.Regs[0x03]
	lock := cur & 0x08
	if v&0x80 != 0 && lock == 0 && v&0x08 == 0 {
		t := v >> 4 & 7
		switch {
		case t == 0:
			t = 1
		case t > 4:
			t = 3
		}
		cur = cur&^0x70 | t<<4
	}
	cur ^= v & 0x08
	return cur&0x78 | m.machType
}

// softReset resets the CPU and the registers a soft reset resets
// (zxnext.vhd: the reset branch of the NextReg state process, the MMU and
// the paging ports, port $E3, the SPI select, NextReg $8C bits 3-0 copied to
// bits 7-4) and keeps RAM, ROM, DivMMC memory, palettes, sprite and copper
// memory, and the hard-reset-only registers.
func (m *Machine) softReset() {
	keep := m.Regs
	m.resetRegs()
	for _, r := range []byte{0x03, 0x05, 0x08, 0x09, 0x0A, 0x0F, 0x11, 0x28, 0x29, 0x2A, 0x2B, 0x8F} {
		m.Regs[r] = keep[r]
	}
	m.Regs[0x06] = keep[0x06] | 0xA0 // hotkey enables (bits 7, 5) reset to 1, the rest kept
	m.Regs[0x08] &^= 0x40            // contention enable reset
	m.Regs[0x09] &^= 0x10            // sprite tie reset
	m.Regs[0x8C] = keep[0x8C]&0x0F<<4 | keep[0x8C]&0x0F
	if keep[0x85]&0x80 == 0 { // $82-$85 keep their values (bit 31 = 0)
		for r := 0x82; r <= 0x85; r++ {
			m.Regs[r] = keep[r]
		}
	}
	if keep[0x89]&0x80 != 0 { // $86-$89 keep theirs (bit 31 = 1)
		for r := 0x86; r <= 0x89; r++ {
			m.Regs[r] = keep[r]
		}
	}
	m.p7ffd, m.p1ffd, m.pdffd, m.portFF = 0, 0, 0, 0
	m.l2Port, m.l2Off = 0, 0
	m.sel = 0
	m.palIdx, m.pal44 = 0, false
	m.clip = [4][4]byte{{0, 255, 0, 191}, {0, 255, 0, 191}, {0, 255, 0, 191}, {0, 159, 0, 255}}
	m.clipIdx = [4]int{}
	m.cop.mode, m.cop.pc, m.cop.wr, m.cop.waiting = 0, 0, 0, false
	m.im2 = im2State{lastAck: -1}
	m.ctc.reset()
	m.uartReset(false)
	m.dma = dmaState{}
	m.div.e3, m.div.held, m.div.mapped = 0, false, false
	m.spi.cs, m.spi.miso = 0xFF, 0xFF
	m.i2c = [2]byte{1, 1}
	m.intPending, m.afterEI = false, false
	m.beep.spkOff = m.Regs[0x08]&0x10 == 0
	m.ayCur = 0
	t := m.CPU.Tstates
	m.CPU.Reset() // PC = 0, DI, IM 0
	m.CPU.Tstates = t
	m.dot = nil
}
