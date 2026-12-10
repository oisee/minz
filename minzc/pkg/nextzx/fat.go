package nextzx

// A minimal read-only FAT16/FAT32 reader for SD card images: just enough to
// find the ROM and configuration files the Next's firmware would load before
// it hands over to the machine (boot.go). The emulated system itself reads
// the card through the SPI model (sdcard.go), never through this reader.
//
// Layout: an MBR whose first FAT partition (types $01, $04, $06, $0B, $0C,
// $0E) is used, or a volume boot sector at sector 0 (a "superfloppy").
// Names match case-insensitively against the long name or the 8.3 name.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
)

type fatVol struct {
	r          io.ReaderAt
	base       int64 // byte offset of the volume
	bps        int64 // bytes per sector
	spc        int64 // sectors per cluster
	fatStart   int64 // byte offset of the first FAT
	rootStart  int64 // FAT16: byte offset of the root directory
	rootSize   int64 // FAT16: its size in bytes
	dataStart  int64 // byte offset of cluster 2
	rootClus   uint32
	fat32      bool
	clusters   uint32
	clusterLen int64
	end        int64 // byte offset of the volume's end
	imgSize    int64 // size of the image when known, else 0
}

var errFATNotFound = errors.New("not found on the card")

type fatEntry struct {
	name  string // long name, or the 8.3 name as NAME.EXT
	short string
	dir   bool
	clus  uint32
	size  uint32
}

func openFAT(r io.ReaderAt) (*fatVol, error) {
	var s [512]byte
	if _, err := r.ReadAt(s[:], 0); err != nil {
		return nil, fmt.Errorf("card image: %v", err)
	}
	base := int64(0)
	if !isFATBoot(s[:]) {
		if s[510] != 0x55 || s[511] != 0xAA {
			return nil, errors.New("card image: no MBR and no FAT boot sector")
		}
		found := false
		for i := 0; i < 4; i++ {
			e := s[446+16*i:]
			switch e[4] {
			case 0x01, 0x04, 0x06, 0x0B, 0x0C, 0x0E:
				base = int64(binary.LittleEndian.Uint32(e[8:])) * 512
				found = true
			}
			if found {
				break
			}
		}
		if !found {
			return nil, errors.New("card image: no FAT partition in the MBR")
		}
		if _, err := r.ReadAt(s[:], base); err != nil {
			return nil, fmt.Errorf("card image: %v", err)
		}
		if !isFATBoot(s[:]) {
			return nil, errors.New("card image: the partition has no FAT boot sector")
		}
	}
	v := &fatVol{r: r, base: base}
	v.bps = int64(binary.LittleEndian.Uint16(s[11:]))
	v.spc = int64(s[13])
	reserved := int64(binary.LittleEndian.Uint16(s[14:]))
	nfats := int64(s[16])
	rootEnts := int64(binary.LittleEndian.Uint16(s[17:]))
	total := int64(binary.LittleEndian.Uint16(s[19:]))
	if total == 0 {
		total = int64(binary.LittleEndian.Uint32(s[32:]))
	}
	fatSz := int64(binary.LittleEndian.Uint16(s[22:]))
	if fatSz == 0 {
		fatSz = int64(binary.LittleEndian.Uint32(s[36:]))
		v.rootClus = binary.LittleEndian.Uint32(s[44:])
	}
	if v.bps < 512 || v.spc == 0 || nfats == 0 {
		return nil, errors.New("card image: bad FAT boot sector")
	}
	rootSecs := (rootEnts*32 + v.bps - 1) / v.bps
	v.fatStart = base + reserved*v.bps
	v.rootStart = v.fatStart + nfats*fatSz*v.bps
	v.rootSize = rootSecs * v.bps
	v.dataStart = v.rootStart + v.rootSize
	v.clusterLen = v.bps * v.spc
	v.clusters = uint32((total - reserved - nfats*fatSz - rootSecs) / v.spc)
	v.fat32 = v.clusters >= 65525
	if v.clusters < 4085 {
		return nil, errors.New("card image: FAT12 volumes are not supported")
	}
	v.end = base + total*v.bps
	if sz, ok := r.(interface{ Size() int64 }); ok {
		v.imgSize = sz.Size()
	}
	return v, nil
}

func isFATBoot(s []byte) bool {
	if s[510] != 0x55 || s[511] != 0xAA || (s[0] != 0xEB && s[0] != 0xE9) {
		return false
	}
	bps := binary.LittleEndian.Uint16(s[11:])
	return bps == 512 || bps == 1024 || bps == 2048 || bps == 4096
}

func (v *fatVol) next(c uint32) (uint32, error) {
	var b [4]byte
	if v.fat32 {
		if _, err := v.r.ReadAt(b[:4], v.fatStart+int64(c)*4); err != nil {
			return 0, err
		}
		return binary.LittleEndian.Uint32(b[:]) & 0x0FFFFFFF, nil
	}
	if _, err := v.r.ReadAt(b[:2], v.fatStart+int64(c)*2); err != nil {
		return 0, err
	}
	n := uint32(binary.LittleEndian.Uint16(b[:]))
	if n >= 0xFFF8 {
		n = 0x0FFFFFFF
	}
	return n, nil
}

func (v *fatVol) eoc(c uint32) bool { return c < 2 || c >= 0x0FFFFFF8 || c-2 >= v.clusters }

// readChain reads up to max bytes of the cluster chain starting at c.
func (v *fatVol) readChain(c uint32, max int64) ([]byte, error) {
	var out []byte
	for n := 0; !v.eoc(c) && int64(len(out)) < max; n++ {
		if n > int(v.clusters) {
			return nil, errors.New("card image: FAT chain loops")
		}
		k := v.clusterLen
		if rem := max - int64(len(out)); rem < k {
			k = rem
		}
		buf := make([]byte, k)
		off := v.dataStart + int64(c-2)*v.clusterLen
		if v.imgSize > 0 && off+k > v.imgSize {
			return nil, fmt.Errorf("card image: data at byte %d is past the image end (%d bytes) although the FAT volume extends to byte %d: the image is truncated", off, v.imgSize, v.end)
		}
		if _, err := v.r.ReadAt(buf, off); err != nil {
			return nil, err
		}
		out = append(out, buf...)
		var err error
		if c, err = v.next(c); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// list returns the entries of the directory at cluster c (0: the root).
func (v *fatVol) list(c uint32) ([]fatEntry, error) {
	var raw []byte
	var err error
	if c == 0 && !v.fat32 {
		raw = make([]byte, v.rootSize)
		_, err = v.r.ReadAt(raw, v.rootStart)
	} else {
		if c == 0 {
			c = v.rootClus
		}
		raw, err = v.readChain(c, 1<<22)
	}
	if err != nil {
		return nil, err
	}
	var out []fatEntry
	var lfn []uint16
	for i := 0; i+32 <= len(raw); i += 32 {
		e := raw[i : i+32]
		if e[0] == 0 {
			break
		}
		if e[0] == 0xE5 {
			lfn = nil
			continue
		}
		if e[11] == 0x0F { // long name part: prepend
			var part []uint16
			for _, o := range []int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30} {
				ch := binary.LittleEndian.Uint16(e[o:])
				if ch == 0 || ch == 0xFFFF {
					break
				}
				part = append(part, ch)
			}
			if e[0]&0x40 != 0 {
				lfn = nil
			}
			lfn = append(part, lfn...)
			continue
		}
		if e[11]&0x08 != 0 { // volume label
			lfn = nil
			continue
		}
		short := strings.TrimRight(string(e[0:8]), " ")
		if ext := strings.TrimRight(string(e[8:11]), " "); ext != "" {
			short += "." + ext
		}
		fe := fatEntry{name: short, short: short, dir: e[11]&0x10 != 0,
			clus: uint32(binary.LittleEndian.Uint16(e[26:])) | uint32(binary.LittleEndian.Uint16(e[20:]))<<16,
			size: binary.LittleEndian.Uint32(e[28:])}
		if lfn != nil {
			fe.name = string(utf16.Decode(lfn))
		}
		lfn = nil
		out = append(out, fe)
	}
	return out, nil
}

// find resolves a '/'-separated path from the root.
func (v *fatVol) find(path string) (fatEntry, error) {
	cur := fatEntry{dir: true}
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		if part == "" {
			continue
		}
		if !cur.dir {
			return fatEntry{}, fmt.Errorf("%s: not a directory", path)
		}
		ents, err := v.list(cur.clus)
		if err != nil {
			return fatEntry{}, err
		}
		ok := false
		for _, e := range ents {
			if strings.EqualFold(e.name, part) || strings.EqualFold(e.short, part) {
				cur, ok = e, true
				break
			}
		}
		if !ok {
			return fatEntry{}, fmt.Errorf("%s: %w", path, errFATNotFound)
		}
	}
	return cur, nil
}

// readFile returns the whole file at path.
func (v *fatVol) readFile(path string) ([]byte, error) {
	e, err := v.find(path)
	if err != nil {
		return nil, err
	}
	if e.dir {
		return nil, fmt.Errorf("%s: is a directory", path)
	}
	if e.size == 0 {
		return []byte{}, nil
	}
	b, err := v.readChain(e.clus, int64(e.size))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) < int64(e.size) {
		return nil, fmt.Errorf("%s: cluster chain shorter than the file", path)
	}
	return b, nil
}
