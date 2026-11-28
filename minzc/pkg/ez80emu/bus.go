package ez80emu

// FlatBus is a 16 MB flat memory with optional per-region wait states and
// pluggable port handlers. It implements Bus and WaitStater.
type FlatBus struct {
	Mem [1 << 24]byte

	// Regions lists wait states by address range; the first match wins.
	// Accesses outside every region cost no wait states.
	Regions []WaitRegion
	// IOWait is added to every port access.
	IOWait int

	// In / Out handle port accesses; nil means reads return 0xFF and writes
	// are dropped.
	In  func(port uint16) byte
	Out func(port uint16, v byte)
}

// WaitRegion assigns wait states to the addresses [Start, End].
type WaitRegion struct {
	Start, End uint32
	Read       int // per data read and per instruction fetch
	Write      int
}

func (b *FlatBus) ReadMem(a uint32) byte     { return b.Mem[a&0xFFFFFF] }
func (b *FlatBus) WriteMem(a uint32, v byte) { b.Mem[a&0xFFFFFF] = v }

func (b *FlatBus) ReadPort(p uint16) byte {
	if b.In != nil {
		return b.In(p)
	}
	return 0xFF
}

func (b *FlatBus) WritePort(p uint16, v byte) {
	if b.Out != nil {
		b.Out(p, v)
	}
}

func (b *FlatBus) MemWait(a uint32, write, _ bool) int {
	for _, r := range b.Regions {
		if a >= r.Start && a <= r.End {
			if write {
				return r.Write
			}
			return r.Read
		}
	}
	return 0
}

func (b *FlatBus) PortWait(uint16, bool) int { return b.IOWait }

// Load copies data into memory at addr (wrapping at 16 MB).
func (b *FlatBus) Load(addr uint32, data []byte) {
	for i, v := range data {
		b.Mem[(addr+uint32(i))&0xFFFFFF] = v
	}
}
