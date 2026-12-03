package formats

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/minz/minzc/pkg/spectrum"
	"github.com/minz/minzc/pkg/spectrum/trdos"
)

func trdosPattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7) ^ seed ^ byte(i>>8)
	}
	return b
}

// trdosTestImage builds a disk with one 40-sector CODE file from logical
// sector 16 on, as a TRD and as an SCL container.
func trdosTestImage(t *testing.T) (trd, scl, data []byte) {
	t.Helper()
	d := trdos.NewBlank("TEST")
	data = trdosPattern(40*256, 0x3C)
	if _, err := d.AddFile("data", 'C', 0xC000, uint16(len(data)), data); err != nil {
		t.Fatal(err)
	}
	return d.Data, d.SCL(), data
}

// callDOS runs CALL #3D13 on a machine whose program is a HALT at #7000.
func callDOS(m *spectrum.Machine, bc, de, hl uint16, a byte) {
	m.Memory.Write(0x7000, 0x76, false)
	m.Memory.Write(0xBF00, 0x00, false)
	m.Memory.Write(0xBF01, 0x70, false)
	m.CPU.SetPC(0x3D13)
	m.CPU.SetSP(0xBF00)
	m.CPU.SetAF(uint16(a) << 8)
	m.CPU.SetBC(bc)
	m.CPU.SetDE(de)
	m.CPU.SetHL(hl)
	m.CPU.SetIFF1(false)
	m.CPU.SetIFF2(false)
	m.RunFrameFast()
}

func ramBytes(m *spectrum.Machine, addr uint16, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = m.Memory.Read(addr + uint16(i))
	}
	return b
}

// Both containers give the standard TRD layout: logical track t at byte
// offset t*4096, whichever side it is on.
func TestLoadDiskImageStandardLayout(t *testing.T) {
	trd, scl, data := trdosTestImage(t)
	for name, raw := range map[string][]byte{"trd": trd, "scl": scl} {
		img, err := DiskImageFromBytes(raw, "")
		if err != nil {
			t.Fatal(name, err)
		}
		if !bytes.Equal(img.Data[16*256:16*256+len(data)], data) {
			t.Errorf("%s: file data is not at logical sector 16", name)
		}
		dir := img.ListDirectory()
		if len(dir) != 1 || dir[0].Name != "data    " || dir[0].StartTrack != 1 || dir[0].StartSec != 0 || dir[0].Sectors != 40 {
			t.Errorf("%s: catalogue = %+v", name, dir)
		}
	}
	if _, err := DiskImageFromBytes([]byte("SINCLAIR\x01"), ""); err == nil {
		t.Error("truncated SCL accepted")
	}
}

// #3D13 through the machine: real TR-DOS coordinates (D = logical track,
// E = 0-based sector) and the exit state of the real entry point.
func TestTRDOSFunctionOnMachine(t *testing.T) {
	trd, _, data := trdosTestImage(t)
	img, err := DiskImageFromBytes(trd, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := spectrum.NewPentagon128(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Memory.SetPagingForce(0x10)
	dos := InstallTRDOS(m, img, TRDOSOptions{})
	m.Memory.Write(0x5C3D, 0x34, false) // ERR_SP
	m.Memory.Write(0x5C3E, 0x12, false)

	// two sectors from logical track 2, sector 5 = logical sector 37
	callDOS(m, 0x0205, 0x0205, 0x9000, 0)
	if !bytes.Equal(ramBytes(m, 0x9000, 512), data[(37-16)*256:][:512]) {
		t.Fatal("read sectors: wrong data")
	}
	cpu := m.CPU
	if cpu.PC() != 0x7001 && cpu.PC() != 0x7000 || cpu.SP() != 0xBF02 {
		t.Fatalf("did not return to the caller: pc=%04x sp=%04x", cpu.PC(), cpu.SP())
	}
	if cpu.BC() != 0 || cpu.DE() != 0x5CC2 || cpu.HL() != 0x1234 || !cpu.IFF1() || !cpu.IFF2() {
		t.Errorf("exit state: BC=%04x DE=%04x HL=%04x IFF1=%v", cpu.BC(), cpu.DE(), cpu.HL(), cpu.IFF1())
	}
	if m.Memory.Read(0x5CF4) != 7 || m.Memory.Read(0x5CF5) != 2 {
		t.Errorf("#5CF4/#5CF5 = %d/%d, want sector 7 of track 2", m.Memory.Read(0x5CF4), m.Memory.Read(0x5CF5))
	}
	if dos.Paged || dos.SectorsRd != 2 {
		t.Errorf("paged=%v sectors read=%d", dos.Paged, dos.SectorsRd)
	}

	// a function that does not touch the disk leaves interrupts alone
	callDOS(m, 0x0003, 0, 0, 9) // set sector
	if cpu.IFF1() || m.Memory.Read(0x5CFF) != 9 {
		t.Errorf("set-sector: IFF1=%v #5CFF=%d", cpu.IFF1(), m.Memory.Read(0x5CFF))
	}

	// find file: the catalogue number comes back in C
	copy8 := func(name string, typ byte) {
		n := trdos.PadName(name)
		for i, b := range n {
			m.Memory.Write(0x5CDD+uint16(i), b, false)
		}
		m.Memory.Write(0x5CE5, typ, false)
		m.Memory.Write(0x5D06, 9, false)
	}
	copy8("data", 'C')
	callDOS(m, 0x000A, 0, 0, 0)
	if cpu.BC() != 0 {
		t.Errorf("find data<C>: BC=%04x, want 0000", cpu.BC())
	}
	copy8("nothere", 'C')
	callDOS(m, 0x000A, 0, 0, 0)
	if cpu.BC() != 0x00FF {
		t.Errorf("find of a missing file: BC=%04x, want 00FF", cpu.BC())
	}
}

// The interface only pages in while the 48K BASIC ROM is mapped: with the
// 128K ROM selected, #3D13 is ordinary ROM code and the emulation stays out.
func TestTRDOSOnlyUnderBasicROM(t *testing.T) {
	trd, _, _ := trdosTestImage(t)
	img, _ := DiskImageFromBytes(trd, "")
	m, err := spectrum.NewPentagon128(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Memory.SetPagingForce(0x00)
	dos := InstallTRDOS(m, img, TRDOSOptions{})
	m.Memory.Write(0x9000, 0xA5, false)
	callDOS(m, 0x0105, 0x0100, 0x9000, 0)
	if m.Memory.Read(0x9000) != 0xA5 || dos.SectorsRd != 0 || m.CPU.SP() != 0xBF00 {
		t.Error("DOS call served although the BASIC ROM was not mapped")
	}
	// a 48K machine has nothing but the BASIC ROM
	m48, err := spectrum.New48K(nil)
	if err != nil {
		t.Fatal(err)
	}
	dos = InstallTRDOS(m48, img, TRDOSOptions{})
	callDOS(m48, 0x0105, 0x0100, 0x9000, 0)
	if dos.SectorsRd != 1 || m48.CPU.SP() != 0xBF02 {
		t.Error("DOS call not served on a 48K machine")
	}
}

// Write-back through the new path: a sector write reaches the host file, a
// read-only attachment leaves it alone, and a failed publish restores the
// image and reports a disk error in C (B stays 0).
func TestTRDOSWriteback(t *testing.T) {
	for _, mode := range []string{"persist", "read-only", "failure"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "disk.trd")
			raw, _, _ := trdosTestImage(t)
			img, err := DiskImageFromBytes(raw, path)
			if err != nil {
				t.Fatal(err)
			}
			if err := img.Flush(); err != nil {
				t.Fatal(err)
			}
			before := img.Data
			img.Writeback = mode != "read-only"
			m, err := spectrum.NewPentagon128(nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			m.Memory.SetPagingForce(0x10)
			InstallTRDOS(m, img, TRDOSOptions{})
			if mode == "failure" {
				img.Path = filepath.Join(path, "not-a-directory")
			}
			payload := trdosPattern(256, 0x99)
			for i, b := range payload {
				m.Memory.Write(0x8000+uint16(i), b, false)
			}
			callDOS(m, 0x0106, 0x5003, 0x8000, 0) // logical track #50, sector 3
			if m.CPU.SP() != 0xBF02 {
				t.Fatal("no return from the write call")
			}
			reopened, err := LoadTRD(path)
			if err != nil {
				t.Fatal(err)
			}
			at := (0x50*16 + 3) * 256
			switch mode {
			case "persist":
				if img.LastWriteError != nil || m.CPU.BC() != 0 ||
					!bytes.Equal(reopened.Data[at:at+256], payload) || reopened.Data != img.Data {
					t.Fatalf("write not persisted: BC=%04x err=%v", m.CPU.BC(), img.LastWriteError)
				}
			case "read-only":
				if reopened.Data != before || !bytes.Equal(img.Data[at:at+256], payload) {
					t.Fatal("read-only attachment changed the host file or lost the write in memory")
				}
			case "failure":
				if img.LastWriteError == nil || img.Data != before || reopened.Data != before {
					t.Fatal("failed write-back not rolled back")
				}
				if bc := m.CPU.BC(); bc>>8 != 0 || bc&0xFF == 0 {
					t.Fatalf("failed write-back: BC=%04x, want an error code in C", bc)
				}
			}
		})
	}
}
