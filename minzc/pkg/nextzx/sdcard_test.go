package nextzx

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fatFile is one file of a synthetic FAT16 volume.
type fatFile struct {
	path string // '/'-separated, directories created as needed
	data []byte
	long bool // also write a long-name entry with the path's own case
}

// buildFAT16 makes a small FAT16 volume (512-byte clusters) behind an MBR
// whose partition starts at LBA 1, or with no MBR when bare is set.
func buildFAT16(t *testing.T, files []fatFile, bare bool) []byte {
	t.Helper()
	const (
		bps      = 512
		reserved = 1
		rootEnts = 512
		clusters = 4200
	)
	fatSecs := ((clusters+2)*2 + bps - 1) / bps
	rootSecs := rootEnts * 32 / bps
	total := reserved + 2*fatSecs + rootSecs + clusters
	vol := make([]byte, total*bps)
	b := vol[:bps]
	b[0], b[1], b[2] = 0xEB, 0x3C, 0x90
	copy(b[3:], "MZTEST  ")
	binary.LittleEndian.PutUint16(b[11:], bps)
	b[13] = 1
	binary.LittleEndian.PutUint16(b[14:], reserved)
	b[16] = 2
	binary.LittleEndian.PutUint16(b[17:], rootEnts)
	binary.LittleEndian.PutUint16(b[19:], uint16(total))
	b[21] = 0xF8
	binary.LittleEndian.PutUint16(b[22:], uint16(fatSecs))
	b[510], b[511] = 0x55, 0xAA
	fat := vol[reserved*bps : (reserved+fatSecs)*bps]
	binary.LittleEndian.PutUint16(fat[0:], 0xFFF8)
	binary.LittleEndian.PutUint16(fat[2:], 0xFFFF)
	rootOff := (reserved + 2*fatSecs) * bps
	dataOff := rootOff + rootSecs*bps
	next := uint16(2)
	alloc := func(data []byte) uint16 {
		if len(data) == 0 {
			return 0
		}
		first := next
		n := (len(data) + bps - 1) / bps
		for i := 0; i < n; i++ {
			c := next
			next++
			copy(vol[dataOff+int(c-2)*bps:], data[i*bps:min(len(data), (i+1)*bps)])
			v := uint16(0xFFFF)
			if i < n-1 {
				v = c + 1
			}
			binary.LittleEndian.PutUint16(fat[int(c)*2:], v)
		}
		return first
	}
	type dir struct {
		off, used, cap int // byte offset of the entries, entries used, capacity
	}
	dirs := map[string]*dir{"": {off: rootOff, cap: rootEnts}}
	short := func(name string) []byte {
		base, ext, _ := strings.Cut(strings.ToUpper(name), ".")
		e := []byte("           ")
		copy(e[:8], base)
		copy(e[8:], ext)
		return e
	}
	put := func(d *dir, ent []byte) {
		if d.used >= d.cap {
			t.Fatal("synthetic FAT: directory full")
		}
		copy(vol[d.off+32*d.used:], ent)
		d.used++
	}
	var mkdir func(p string) *dir
	mkdir = func(p string) *dir {
		if d, ok := dirs[p]; ok {
			return d
		}
		parent, name := "", p
		if i := strings.LastIndex(p, "/"); i >= 0 {
			parent, name = p[:i], p[i+1:]
		}
		pd := mkdir(parent)
		c := alloc(make([]byte, 4*bps)) // 64 entries
		ent := make([]byte, 32)
		copy(ent, short(name))
		ent[11] = 0x10
		binary.LittleEndian.PutUint16(ent[26:], c)
		put(pd, ent)
		d := &dir{off: dataOff + int(c-2)*bps, cap: 64}
		dirs[p] = d
		return d
	}
	for _, f := range files {
		parent, name := "", f.path
		if i := strings.LastIndex(f.path, "/"); i >= 0 {
			parent, name = f.path[:i], f.path[i+1:]
		}
		d := mkdir(parent)
		sn := short(name)
		if f.long {
			var sum byte
			for _, c := range sn {
				sum = (sum>>1 | sum<<7) + c
			}
			u := []uint16{}
			for _, r := range name {
				u = append(u, uint16(r))
			}
			u = append(u, 0)
			for len(u)%13 != 0 {
				u = append(u, 0xFFFF)
			}
			parts := len(u) / 13
			for p := parts; p >= 1; p-- {
				ent := make([]byte, 32)
				ent[0] = byte(p)
				if p == parts {
					ent[0] |= 0x40
				}
				ent[11], ent[13] = 0x0F, sum
				for i, o := range []int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30} {
					binary.LittleEndian.PutUint16(ent[o:], u[(p-1)*13+i])
				}
				put(d, ent)
			}
		}
		ent := make([]byte, 32)
		copy(ent, sn)
		ent[11] = 0x20
		binary.LittleEndian.PutUint16(ent[26:], alloc(f.data))
		binary.LittleEndian.PutUint32(ent[28:], uint32(len(f.data)))
		put(d, ent)
	}
	copy(vol[(reserved+fatSecs)*bps:], fat) // second FAT
	if bare {
		return vol
	}
	img := make([]byte, bps+len(vol))
	copy(img[bps:], vol)
	p := img[446:]
	p[4] = 0x06
	binary.LittleEndian.PutUint32(p[8:], 1)
	binary.LittleEndian.PutUint32(p[12:], uint32(total))
	img[510], img[511] = 0x55, 0xAA
	return img
}

func TestFATReader(t *testing.T) {
	big := bytes.Repeat([]byte("0123456789abcdef"), 100) // 1600 bytes: 4 clusters
	files := []fatFile{
		{path: "machines/next/menu.def", data: []byte("menu=X,2,8,a.rom\n")},
		{path: "machines/next/enNextZX.rom", data: big, long: true},
		{path: "top.txt", data: []byte("hi")},
		{path: "empty.bin"},
	}
	for _, bare := range []bool{false, true} {
		img := buildFAT16(t, files, bare)
		v, err := openFAT(bytes.NewReader(img))
		if err != nil {
			t.Fatal(err)
		}
		if v.fat32 {
			t.Fatal("FAT16 volume read as FAT32")
		}
		for _, f := range files {
			got, err := v.readFile(strings.ToUpper(f.path))
			if err != nil {
				t.Fatalf("bare %v %s: %v", bare, f.path, err)
			}
			if !bytes.Equal(got, f.data) {
				t.Fatalf("bare %v %s: %d bytes, want %d", bare, f.path, len(got), len(f.data))
			}
		}
		ents, err := v.list(0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		if mn, err := v.find("machines/next"); err == nil {
			es, _ := v.list(mn.clus)
			for _, e := range es {
				if e.name == "enNextZX.rom" && e.short == "ENNEXTZX.ROM" {
					found = true
				}
			}
		}
		if !found || len(ents) != 3 {
			t.Fatalf("long name not read or root entries wrong: %v %d", found, len(ents))
		}
		if _, err := v.readFile("machines/none"); err == nil {
			t.Fatal("missing file found")
		}
	}
}

// spiCmd sends one command frame through port $EB and returns the R1 byte
// and the bytes after it (n more), reading with the one-byte read delay of
// the Next's SPI master: each IN returns the previous exchange.
func spiCmd(m *Machine, idx byte, arg uint32, n int) (byte, []byte) {
	m.out(0x00EB, 0x40|idx)
	m.out(0x00EB, byte(arg>>24))
	m.out(0x00EB, byte(arg>>16))
	m.out(0x00EB, byte(arg>>8))
	m.out(0x00EB, byte(arg))
	m.out(0x00EB, 0x95)
	m.in(0x00EB) // starts the first response exchange; returns the CRC exchange
	r1 := byte(0xFF)
	for i := 0; i < 8 && r1 == 0xFF; i++ {
		r1 = m.in(0x00EB)
	}
	var rest []byte
	for i := 0; i < n; i++ {
		rest = append(rest, m.in(0x00EB))
	}
	return r1, rest
}

// spiBlock waits for the $FE token and reads a 512-byte block and its CRC.
func spiBlock(t *testing.T, m *Machine, first []byte) ([]byte, uint16) {
	t.Helper()
	buf := append([]byte(nil), first...)
	for len(buf) < 600 {
		buf = append(buf, m.in(0x00EB))
		if i := bytes.IndexByte(buf, 0xFE); i >= 0 && len(buf) >= i+1+514 {
			blk := buf[i+1 : i+513]
			return blk, uint16(buf[i+513])<<8 | uint16(buf[i+514])
		}
	}
	t.Fatal("no data token")
	return nil, 0
}

func sdTestImage(blocks int) []byte {
	d := make([]byte, blocks*512)
	for i := range d {
		d[i] = byte(i/512) ^ byte(i)
	}
	return d
}

func initCard(t *testing.T, m *Machine) {
	t.Helper()
	m.out(0x00E7, 0xFF)
	for i := 0; i < 10; i++ {
		m.out(0x00EB, 0xFF)
	}
	m.out(0x00E7, 0xFE) // select SD card 0
	if r1, _ := spiCmd(m, 0, 0, 0); r1 != 0x01 {
		t.Fatalf("CMD0: R1 %02X", r1)
	}
	if r1, r7 := spiCmd(m, 8, 0x1AA, 4); r1 != 0x01 || r7[2] != 0x01 || r7[3] != 0xAA {
		t.Fatalf("CMD8: %02X % X", r1, r7)
	}
	ready := false
	for i := 0; i < 10 && !ready; i++ {
		spiCmd(m, 55, 0, 0)
		r1, _ := spiCmd(m, 41, 0x40000000, 0)
		ready = r1 == 0
	}
	if !ready {
		t.Fatal("ACMD41 never left idle")
	}
	if r1, ocr := spiCmd(m, 58, 0, 4); r1 != 0 || ocr[0]&0xC0 != 0xC0 {
		t.Fatalf("CMD58: %02X % X (want power-up and CCS)", r1, ocr)
	}
}

func TestSDCardSPI(t *testing.T) {
	data := sdTestImage(2048) // 1 MB
	m := New()
	img := NewSDImage(bytes.NewReader(data), int64(len(data)), nil)
	m.AttachSDCard(img)

	// No card selected: MISO high.
	m.out(0x00E7, 0xFF)
	m.out(0x00EB, 0x40)
	if v := m.in(0x00EB); v != 0xFF {
		t.Fatalf("deselected exchange read %02X", v)
	}
	initCard(t, m)

	// CMD17: block 5, data and CRC.
	r1, rest := spiCmd(m, 17, 5, 0)
	if r1 != 0 {
		t.Fatalf("CMD17 R1 %02X", r1)
	}
	blk, crc := spiBlock(t, m, rest)
	if !bytes.Equal(blk, data[5*512:6*512]) {
		t.Fatal("CMD17 block differs from the image")
	}
	if crc != crc16(blk) {
		t.Fatal("block CRC wrong")
	}
	// CMD18 from block 7, two blocks, then CMD12.
	r1, rest = spiCmd(m, 18, 7, 0)
	if r1 != 0 {
		t.Fatalf("CMD18 R1 %02X", r1)
	}
	b1, _ := spiBlock(t, m, rest)
	b2, _ := spiBlock(t, m, nil)
	if !bytes.Equal(b1, data[7*512:8*512]) || !bytes.Equal(b2, data[8*512:9*512]) {
		t.Fatal("CMD18 blocks differ")
	}
	if r1, _ := spiCmd(m, 12, 0, 2); r1 != 0 {
		t.Fatalf("CMD12 R1 %02X", r1)
	}
	// CSD: capacity from C_SIZE.
	r1, rest = spiCmd(m, 9, 0, 0)
	csd, _ := func() ([]byte, uint16) {
		buf := append([]byte(nil), rest...)
		for len(buf) < 40 {
			buf = append(buf, m.in(0x00EB))
		}
		i := bytes.IndexByte(buf, 0xFE)
		return buf[i+1 : i+17], 0
	}()
	cs := uint32(csd[7]&0x3F)<<16 | uint32(csd[8])<<8 | uint32(csd[9])
	if r1 != 0 || csd[0]>>6 != 1 || (cs+1)*1024 != 2048 {
		t.Fatalf("CSD: R1 %02X version %d C_SIZE %d", r1, csd[0]>>6, cs)
	}
	// Out of range read: parameter error.
	if r1, _ := spiCmd(m, 17, 4096, 0); r1&0x40 == 0 {
		t.Fatalf("read past the end: R1 %02X", r1)
	}
	// Unknown command: illegal.
	if r1, _ := spiCmd(m, 60, 0, 0); r1&0x04 == 0 {
		t.Fatalf("CMD60: R1 %02X", r1)
	}
}

func TestSDCardWriteOverlay(t *testing.T) {
	data := sdTestImage(64)
	orig := append([]byte(nil), data...)
	m := New()
	img := NewSDImage(bytes.NewReader(data), int64(len(data)), nil)
	m.AttachSDCard(img)
	initCard(t, m)
	block := bytes.Repeat([]byte{0xA5, 0x5A}, 256)

	write := func(tok byte) byte {
		m.out(0x00EB, 0xFF)
		m.out(0x00EB, tok)
		for _, b := range block {
			m.out(0x00EB, b)
		}
		m.out(0x00EB, 0xFF) // CRC
		m.out(0x00EB, 0xFF)
		m.in(0x00EB)
		resp := m.in(0x00EB)
		for i := 0; i < 8 && m.in(0x00EB) != 0xFF; i++ {
		}
		return resp
	}
	if r1, _ := spiCmd(m, 24, 3, 0); r1 != 0 {
		t.Fatalf("CMD24 R1 %02X", r1)
	}
	if resp := write(0xFE); resp&0x1F != 0x05 {
		t.Fatalf("data response %02X", resp)
	}
	// CMD25: blocks 10, 11, then stop.
	if r1, _ := spiCmd(m, 25, 10, 0); r1 != 0 {
		t.Fatalf("CMD25 R1 %02X", r1)
	}
	write(0xFC)
	write(0xFC)
	m.out(0x00EB, 0xFD)
	for i := 0; i < 4; i++ {
		m.in(0x00EB)
	}
	for _, lba := range []uint32{3, 10, 11} {
		r1, rest := spiCmd(m, 17, lba, 0)
		got, _ := spiBlock(t, m, rest)
		if r1 != 0 || !bytes.Equal(got, block) {
			t.Fatalf("block %d not read back from the overlay", lba)
		}
	}
	if !bytes.Equal(data, orig) {
		t.Fatal("the source image was written")
	}
	if img.Dirty() != 3 || m.card.Writes != 3 {
		t.Fatalf("overlay %d blocks, %d writes", img.Dirty(), m.card.Writes)
	}
	var b [512]byte
	img.ReadAt(b[:], 10*512)
	if !bytes.Equal(b[:], block) {
		t.Fatal("ReadAt does not see the overlay")
	}
}

func TestSDImageFileWritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "card.img")
	if err := os.WriteFile(path, sdTestImage(16), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, writable := range []bool{false, true} {
		img, err := OpenSDImage(path, writable)
		if err != nil {
			t.Fatal(err)
		}
		blk := bytes.Repeat([]byte{byte(0x11 + b2i(writable))}, 512)
		if err := img.writeBlock(2, blk); err != nil {
			t.Fatal(err)
		}
		img.Close()
		disk, _ := os.ReadFile(path)
		if got := bytes.Equal(disk[1024:1536], blk); got != writable {
			t.Fatalf("writable %v: block on disk changed %v", writable, got)
		}
	}
}
