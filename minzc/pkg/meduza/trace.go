package meduza

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
)

// Trace operations.
const (
	OpIn    = 'I' // port read: Port, Val
	OpOut   = 'O' // port write: Port, Val
	OpInt   = 'A' // interrupt accepted: Val = event bits on the INT line
	OpNMI   = 'N' // NMI accepted
	OpDone  = 'H' // the CPU wrote CtlExit and has ended
	OpFault = 'F' // the CPU wrote CtlFail|code and has stopped: Port = SELECT, Val = code
	OpInstr = 'X' // instruction start (Machine.TraceInstr): Val = opcode byte
)

// Event is one trace record. T is the CPU's T-state at the event (for port
// accesses: the end of the I/O cycle), PC the start of the instruction.
type Event struct {
	T    int64
	CPU  uint8
	PC   uint16
	Op   byte
	Port byte
	Val  byte
}

func (e Event) String() string {
	return fmt.Sprintf("%8d cpu%d %04X %c %02X %02X", e.T, e.CPU, e.PC, e.Op, e.Port, e.Val)
}

func (m *Machine) event(t int, c *CPU, pc uint16, op, port, val byte) {
	m.Trace = append(m.Trace, Event{int64(t), uint8(c.ID), pc, op, port, val})
}

// TraceBytes is the trace in a fixed binary layout (14 bytes per event,
// little endian), for byte-exact comparison of runs.
func (m *Machine) TraceBytes() []byte {
	b := make([]byte, 0, 14*len(m.Trace))
	for _, e := range m.Trace {
		b = binary.LittleEndian.AppendUint64(b, uint64(e.T))
		b = append(b, e.CPU)
		b = binary.LittleEndian.AppendUint16(b, e.PC)
		b = append(b, e.Op, e.Port, e.Val)
	}
	return b
}

// TraceHash is the SHA-256 of TraceBytes, in hex.
func (m *Machine) TraceHash() string {
	return fmt.Sprintf("%x", sha256.Sum256(m.TraceBytes()))
}
