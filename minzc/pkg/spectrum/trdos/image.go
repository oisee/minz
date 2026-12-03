// Package trdos is a high-level emulation of what programs ask of TR-DOS
// (the Beta Disk interface): the disk image and catalogue, the #3D13
// function table, the BASIC command entry #3D03, the #3D2F trampoline that
// programs use to reach routines inside the DOS ROM, and a WD1793 model at
// register level.
//
// It contains no TR-DOS ROM code and needs no ROM image. Every entry point is
// implemented as a black box from its call contract - what goes in, what comes
// back, how long it takes - and runs as a trap while the host machine's PC is
// "inside" the paged DOS ROM.
//
// Not emulated: the command processor (the DOS prompt), catalogue printing,
// formatting, the disc-error dialogue and drives B-D. The ROM routine
// contracts cover what known loaders use; anything else stops the emulation
// with a message in HLE.Stop instead of guessing.
//
// The package has no dependency on the emulator: it talks to the machine
// through the Host interface.
package trdos

import (
	"bytes"
	"errors"
	"fmt"
	"os"
)

const (
	SectorSize   = 256
	SectorsTrack = 16
	TRDSize      = 160 * SectorsTrack * SectorSize // 80 cylinders, 2 sides
	sysSector    = 8                               // track 0, sector 9 (0-based 8)
)

// Disk is a TR-DOS disk in TRD layout: logical track t = cylinder*2+side,
// sector s = 0..15, byte offset (t*16+s)*256.
type Disk struct {
	Data  []byte
	Dirty bool

	// Commit, when set, is called each time a DOS operation or a controller
	// sector write has changed the image (for write-back to a host file).
	// An error is reported to the program as a disk error.
	Commit func() error
}

func (d *Disk) commit() error {
	if d.Commit == nil {
		return nil
	}
	return d.Commit()
}

// Entry is one catalogue record (16 bytes on disk).
type Entry struct {
	Index   int
	Name    [8]byte
	Type    byte
	Start   uint16 // CODE: load address; BASIC: length of program+variables
	Length  uint16 // CODE: length; BASIC: length of program without variables
	Sectors byte
	Sector  byte // first sector, 0..15
	Track   byte // first logical track
}

func (e Entry) NameString() string { return string(bytes.TrimRight(e.Name[:], " ")) }
func (e Entry) Deleted() bool      { return e.Name[0] == 1 }
func (e Entry) Logical() int       { return int(e.Track)*SectorsTrack + int(e.Sector) }

// PadName converts a string to the 8-byte space padded catalogue form.
func PadName(s string) (n [8]byte) {
	copy(n[:], "        ")
	copy(n[:], s)
	return
}

// NewBlank returns a formatted empty 80-track double-sided disk.
func NewBlank(label string) *Disk {
	d := &Disk{Data: make([]byte, TRDSize)}
	s := d.sys()
	s[0xE1] = 0    // first free sector
	s[0xE2] = 1    // first free track
	s[0xE3] = 0x16 // 80 tracks, double sided
	s[0xE4] = 0    // files
	free := 160*16 - 16
	s[0xE5], s[0xE6] = byte(free), byte(free>>8)
	s[0xE7] = 0x10 // TR-DOS id
	for i := 0xEA; i < 0xF3; i++ {
		s[i] = ' '
	}
	l := PadName(label)
	copy(s[0xF5:0xFD], l[:])
	return d
}

// Load reads a .trd or .scl file (detected by content).
func Load(path string) (*Disk, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return FromBytes(b)
}

// FromBytes builds a Disk from the bytes of a TRD or SCL image.
func FromBytes(b []byte) (*Disk, error) {
	if len(b) >= 9 && string(b[:8]) == "SINCLAIR" {
		return FromSCL(b)
	}
	return FromTRD(b)
}

// FromTRD wraps a raw TRD image (short images are padded to 640K).
func FromTRD(b []byte) (*Disk, error) {
	if len(b) < 9*SectorSize {
		return nil, errors.New("trd: image shorter than the catalogue")
	}
	if len(b) > TRDSize {
		return nil, fmt.Errorf("trd: image of %d bytes is larger than 640K", len(b))
	}
	d := &Disk{Data: make([]byte, TRDSize)}
	copy(d.Data, b)
	return d, nil
}

// FromSCL unpacks an SCL container onto a blank disk, files in container
// order starting at track 1 sector 0 (what TR-DOS itself would produce).
func FromSCL(b []byte) (*Disk, error) {
	if len(b) < 9 || string(b[:8]) != "SINCLAIR" {
		return nil, errors.New("scl: no SINCLAIR signature")
	}
	n := int(b[8])
	off := 9 + 14*n
	if len(b) < off {
		return nil, errors.New("scl: truncated header")
	}
	d := NewBlank("")
	for i := 0; i < n; i++ {
		h := b[9+14*i : 23+14*i]
		secs := int(h[13])
		end := off + secs*SectorSize
		if end > len(b) {
			return nil, fmt.Errorf("scl: file %d runs past the end of the container", i)
		}
		var name [8]byte
		copy(name[:], h[:8])
		e := Entry{Name: name, Type: h[8], Start: uint16(h[9]) | uint16(h[10])<<8,
			Length: uint16(h[11]) | uint16(h[12])<<8, Sectors: byte(secs)}
		if _, err := d.addRaw(e, b[off:end]); err != nil {
			return nil, err
		}
		off = end
	}
	d.Dirty = false
	return d, nil
}

// SCL packs the live (non-deleted) files into an SCL container.
func (d *Disk) SCL() []byte {
	var hdr, body []byte
	n := 0
	for _, e := range d.Catalogue() {
		if e.Deleted() {
			continue
		}
		hdr = append(hdr, e.Name[:]...)
		hdr = append(hdr, e.Type, byte(e.Start), byte(e.Start>>8), byte(e.Length), byte(e.Length>>8), e.Sectors)
		body = append(body, d.Sectors(e.Logical(), int(e.Sectors))...)
		n++
	}
	out := append([]byte("SINCLAIR"), byte(n))
	out = append(out, hdr...)
	out = append(out, body...)
	var sum uint32
	for _, v := range out {
		sum += uint32(v)
	}
	return append(out, byte(sum), byte(sum>>8), byte(sum>>16), byte(sum>>24))
}

func (d *Disk) sys() []byte { return d.Data[sysSector*SectorSize : (sysSector+1)*SectorSize] }

// FirstFree returns the logical sector where the next file would start.
func (d *Disk) FirstFree() int { s := d.sys(); return int(s[0xE2])*SectorsTrack + int(s[0xE1]) }

// FreeSectors returns the free sector count from the system sector.
func (d *Disk) FreeSectors() int { s := d.sys(); return int(s[0xE5]) | int(s[0xE6])<<8 }

// FileCount returns the number of catalogue entries in use (deleted included).
func (d *Disk) FileCount() int { return int(d.sys()[0xE4]) }

// Sector returns the 256 bytes of a logical sector (aliasing the image),
// or nil when it is outside the disk.
func (d *Disk) Sector(logical int) []byte {
	if logical < 0 || (logical+1)*SectorSize > len(d.Data) {
		return nil
	}
	return d.Data[logical*SectorSize : (logical+1)*SectorSize]
}

// Sectors returns a copy of count sectors from logical; sectors outside the
// disk read as zeros.
func (d *Disk) Sectors(logical, count int) []byte {
	out := make([]byte, count*SectorSize)
	for i := 0; i < count; i++ {
		if s := d.Sector(logical + i); s != nil {
			copy(out[i*SectorSize:], s)
		}
	}
	return out
}

// WriteSectors stores data (rounded up to whole sectors) from logical on.
func (d *Disk) WriteSectors(logical int, data []byte) error {
	for i := 0; i*SectorSize < len(data); i++ {
		s := d.Sector(logical + i)
		if s == nil {
			return fmt.Errorf("write outside the disk (logical sector %d)", logical+i)
		}
		end := (i + 1) * SectorSize
		if end > len(data) {
			for j := range s {
				s[j] = 0
			}
			end = len(data)
		}
		copy(s, data[i*SectorSize:end])
	}
	d.Dirty = true
	return nil
}

// EntryAt decodes catalogue slot i (0..127).
func (d *Disk) EntryAt(i int) Entry {
	h := d.Data[i*16 : i*16+16]
	e := Entry{Index: i, Type: h[8], Start: uint16(h[9]) | uint16(h[10])<<8,
		Length: uint16(h[11]) | uint16(h[12])<<8, Sectors: h[13], Sector: h[14], Track: h[15]}
	copy(e.Name[:], h[:8])
	return e
}

// PutEntry stores e in catalogue slot i.
func (d *Disk) PutEntry(i int, e Entry) {
	h := d.Data[i*16 : i*16+16]
	copy(h[:8], e.Name[:])
	h[8] = e.Type
	h[9], h[10] = byte(e.Start), byte(e.Start>>8)
	h[11], h[12] = byte(e.Length), byte(e.Length>>8)
	h[13], h[14], h[15] = e.Sectors, e.Sector, e.Track
	d.Dirty = true
}

// Catalogue lists entries up to the end marker (first byte 0), deleted
// entries (first byte 1) included.
func (d *Disk) Catalogue() []Entry {
	var out []Entry
	for i := 0; i < 128; i++ {
		e := d.EntryAt(i)
		if e.Name[0] == 0 {
			break
		}
		out = append(out, e)
	}
	return out
}

// Find looks a file up the way TR-DOS does: the first n bytes of the
// 9-byte name+type key are compared (n = 9 normally, 8 = any type).
func (d *Disk) Find(name [8]byte, typ byte, n int) (Entry, bool) {
	if n <= 0 || n > 9 {
		n = 9
	}
	key := append(append([]byte{}, name[:]...), typ)
	for _, e := range d.Catalogue() {
		k := append(append([]byte{}, e.Name[:]...), e.Type)
		if bytes.Equal(k[:n], key[:n]) {
			return e, true
		}
	}
	return Entry{}, false
}

// FindName is Find with a Go string and exact type.
func (d *Disk) FindName(name string, typ byte) (Entry, bool) { return d.Find(PadName(name), typ, 9) }

// FileData returns the whole sectors of a file.
func (d *Disk) FileData(e Entry) []byte { return d.Sectors(e.Logical(), int(e.Sectors)) }

// BasicAutostart returns the autostart line stored after a BASIC file's
// data (#80 #AA lo hi), if present.
func (d *Disk) BasicAutostart(e Entry) (int, bool) {
	raw := d.Sectors(e.Logical(), (int(e.Start)+4+255)/256)
	p := int(e.Start)
	if p+4 <= len(raw) && raw[p] == 0x80 && raw[p+1] == 0xAA {
		return int(raw[p+2]) | int(raw[p+3])<<8, true
	}
	return 0, false
}

func (d *Disk) addRaw(e Entry, sectors []byte) (Entry, error) {
	s := d.sys()
	n := int(s[0xE4])
	if n >= 128 {
		return e, errors.New("catalogue full")
	}
	need := (len(sectors) + 255) / 256
	if need > 255 {
		return e, errors.New("file longer than 255 sectors")
	}
	if need > d.FreeSectors() {
		return e, errors.New("disk full")
	}
	first := d.FirstFree()
	e.Index, e.Sectors = n, byte(need)
	e.Sector, e.Track = byte(first%SectorsTrack), byte(first/SectorsTrack)
	if err := d.WriteSectors(first, sectors); err != nil {
		return e, err
	}
	d.PutEntry(n, e)
	next := first + need
	s[0xE1], s[0xE2] = byte(next%SectorsTrack), byte(next/SectorsTrack)
	s[0xE4] = byte(n + 1)
	free := d.FreeSectors() - need
	s[0xE5], s[0xE6] = byte(free), byte(free>>8)
	d.Dirty = true
	return e, nil
}

// AddFile appends a file. For CODE files start is the address and length
// the byte length; for BASIC, start = program+variables, length = program.
func (d *Disk) AddFile(name string, typ byte, start, length uint16, data []byte) (Entry, error) {
	if _, ok := d.FindName(name, typ); ok {
		return Entry{}, fmt.Errorf("file %q<%c> exists", name, typ)
	}
	return d.addRaw(Entry{Name: PadName(name), Type: typ, Start: start, Length: length}, data)
}

// Delete marks a file deleted. As in TR-DOS, deleting the last file gives
// its space back; otherwise the entry stays with first byte 1.
func (d *Disk) Delete(index int) error {
	s := d.sys()
	n := int(s[0xE4])
	if index < 0 || index >= n {
		return errors.New("no such catalogue entry")
	}
	e := d.EntryAt(index)
	if index == n-1 {
		for i := 0; i < 16; i++ {
			d.Data[index*16+i] = 0
		}
		s[0xE1], s[0xE2] = e.Sector, e.Track
		s[0xE4] = byte(n - 1)
		free := d.FreeSectors() + int(e.Sectors)
		s[0xE5], s[0xE6] = byte(free), byte(free>>8)
	} else {
		d.Data[index*16] = 1
		s[0xF4]++
	}
	d.Dirty = true
	return nil
}
