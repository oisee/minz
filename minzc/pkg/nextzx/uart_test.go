package nextzx

import (
	"testing"
	"time"
)

// uartAt sets the machine's clock to absolute UART tick t (speed 0: 8 ticks
// per T-state), ending frames on the way as the frame loop would.
func uartAt(m *Machine, t int64) {
	for t-m.uart.base >= int64(m.frameT/m.frameSpd)*8 {
		m.uartFrameEnd()
	}
	m.CPU.Tstates = int((t - m.uart.base + 7) / 8)
}

// recorder is a device that records what it receives and sends a script.
type recorder struct {
	got   []byte
	at    []time.Duration
	send  []byte
	asked []time.Duration
	baud  int
}

func (r *recorder) FromNext(b byte, at time.Duration) {
	r.got = append(r.got, b)
	r.at = append(r.at, at)
}

func (r *recorder) ToNext(at time.Duration) (byte, bool) {
	if len(r.send) == 0 {
		return 0, false
	}
	b := r.send[0]
	r.send = r.send[1:]
	r.asked = append(r.asked, at)
	return b, true
}

func (r *recorder) BaudRate() int { return r.baud }

// loopback sends back each byte it received, once it has received it.
type loopback struct {
	q  []byte
	qt []time.Duration
}

func (l *loopback) FromNext(b byte, at time.Duration) {
	l.q = append(l.q, b)
	l.qt = append(l.qt, at)
}

func (l *loopback) ToNext(at time.Duration) (byte, bool) {
	if len(l.q) == 0 || l.qt[0] > at {
		return 0, false
	}
	b := l.q[0]
	l.q, l.qt = l.q[1:], l.qt[1:]
	return b, true
}

// tickDur is the emulated time of tick t at the default timing (28 MHz).
func tickDur(t int64) time.Duration { return time.Duration(float64(t) * 1e9 / 28e6) }

func TestUARTPowerOnRegisters(t *testing.T) {
	m := New()
	if v := m.in(0x133B); v != 0x10 {
		t.Errorf("status %02X, want 10 (Tx empty)", v)
	}
	if v := m.in(0x163B); v != 0x18 {
		t.Errorf("frame %02X, want 18 (8N1)", v)
	}
	if v := m.in(0x153B); v != 0 {
		t.Errorf("select %02X, want 00", v)
	}
	if v := m.in(0x143B); v != 0 {
		t.Errorf("empty Rx reads %02X, want 00", v)
	}
	if b := m.UARTBaud(0); b < 115000 || b > 115400 {
		t.Errorf("power-on baud %.0f, want 115226 (28 MHz / 243)", b)
	}
	m.out(0x153B, 0x40|0x10|0x05) // select UART 1, prescaler bits 16-14 = 5
	if v := m.in(0x153B); v != 0x45 {
		t.Errorf("select read %02X, want 45", v)
	}
	m.out(0x143B, 0x0E)      // bits 6-0
	m.out(0x143B, 0x80|0x01) // bits 13-7
	if p := m.uart.ch[1].prescaler(); p != 5<<14|1<<7|0x0E {
		t.Errorf("prescaler %d", p)
	}
	if p := m.uart.ch[0].prescaler(); p != 243 {
		t.Errorf("UART 0 prescaler changed: %d", p)
	}
	m.out(0x163B, 0x1D)
	if m.uart.ch[1].frame != 0x1D || m.uart.ch[0].frame != 0x18 {
		t.Errorf("frame registers %02X %02X", m.uart.ch[0].frame, m.uart.ch[1].frame)
	}
	if v := m.uart.ch[1].frameTicks(); v != 12*m.uart.ch[1].prescaler() {
		t.Errorf("8 bits + parity + 2 stop bits: %d ticks", v)
	}
	m.out(0x153B, 0x00)
	if v := m.in(0x153B); v != 0x00 {
		t.Errorf("select back to UART 0: %02X", v)
	}
	m.SetNextReg(0xA0, 0xFF)
	m.sel = 0xA0
	if v := m.in(0x253B); v != 0x39 {
		t.Errorf("$A0 reads %02X, want 39", v)
	}
	for _, a := range []uint16{0x133B, 0x143B, 0x153B, 0x163B} {
		if !isUARTPort(a) {
			t.Errorf("%04X not decoded", a)
		}
	}
	for _, a := range []uint16{0x103B, 0x113B, 0x123B, 0x173B, 0x233B, 0x133A} {
		if isUARTPort(a) {
			t.Errorf("%04X decoded as UART", a)
		}
	}
}

// A byte reaches the device when its stop bit ends: 10 bits of 243 ticks.
func TestUARTTxTiming(t *testing.T) {
	m := New()
	r := &recorder{}
	m.AttachUART(0, r)
	uartAt(m, 8000)
	m.out(0x133B, 'A')
	if v := m.in(0x133B); v&0x10 != 0 {
		t.Fatalf("status %02X while sending: Tx empty set", v)
	}
	uartAt(m, 8000+2430-8)
	m.in(0x133B)
	if len(r.got) != 0 {
		t.Fatalf("delivered %d bytes before the stop bit ended", len(r.got))
	}
	uartAt(m, 8000+2430)
	if v := m.in(0x133B); v&0x10 == 0 || len(r.got) != 1 || r.got[0] != 'A' {
		t.Fatalf("status %02X, got %q", v, r.got)
	}
	if r.at[0] != tickDur(8000+2430) {
		t.Errorf("delivered at %v, want %v", r.at[0], tickDur(8000+2430))
	}

	// 65 bytes: one in the transmitter, 64 in the FIFO; the 66th is lost
	for i := 0; i < 66; i++ {
		m.out(0x133B, byte(i))
	}
	if v := m.in(0x133B); v&0x02 == 0 {
		t.Errorf("status %02X: Tx full not set", v)
	}
	end := m.uartNow() + 65*2430
	uartAt(m, end-8)
	m.in(0x133B)
	if len(r.got) != 65 {
		t.Errorf("before the last stop bit: %d bytes", len(r.got))
	}
	uartAt(m, end)
	m.in(0x133B)
	if len(r.got) != 66 || r.got[65] != 64 {
		t.Fatalf("got %d bytes, last %d", len(r.got), r.got[len(r.got)-1])
	}
	// back to back: one frame apart
	if d := r.at[2] - r.at[1]; d != tickDur(2430) && d != tickDur(2431) && d != tickDur(2430)+1 {
		t.Errorf("bytes %v apart", d)
	}
}

// 115200 baud moves a 16 KB block in about 1.42 s of emulated time.
func TestUARTThroughput(t *testing.T) {
	m := New()
	r := &recorder{}
	m.AttachUART(1, r)
	m.SetNextReg(0xA0, 0x30)
	m.out(0x153B, 0x40)
	start := m.uartNow()
	for i := 0; i < 16384; {
		if m.in(0x133B)&0x02 == 0 {
			m.out(0x133B, byte(i))
			i++
			continue
		}
		uartAt(m, m.uartNow()+243)
	}
	for m.in(0x133B)&0x10 == 0 {
		uartAt(m, m.uartNow()+243)
	}
	if len(r.got) != 16384 {
		t.Fatalf("got %d", len(r.got))
	}
	d := r.at[len(r.at)-1] - tickDur(start)
	want := tickDur(16384 * 2430)
	if d < want || d > want+time.Millisecond {
		t.Errorf("16 KB took %v, want %v", d, want)
	}
}

func TestUARTRx(t *testing.T) {
	m := New()
	msg := []byte("SUP> ")
	r := &recorder{send: append([]byte(nil), msg...)}
	m.AttachUART(0, r)
	uartAt(m, 1000)
	if v := m.in(0x133B); v&1 != 0 {
		t.Fatalf("byte available at once: %02X", v)
	}
	// the first byte arrives a frame later, the rest back to back
	uartAt(m, 1000+5*2430)
	if v := m.in(0x133B); v&1 == 0 {
		t.Fatalf("status %02X: nothing received", v)
	}
	var got []byte
	for m.in(0x133B)&1 != 0 {
		got = append(got, m.in(0x143B))
	}
	if string(got) != string(msg) {
		t.Errorf("received %q", got)
	}
	// the device is asked from the previous look at the line (tick 0)
	if r.asked[0] != 0 || r.asked[4] != tickDur(4*2430) {
		t.Errorf("asked at %v", r.asked)
	}
}

// The FIFO holds 512 bytes, then one waits in the holding register and the
// next is lost with the overflow bit; the byte after carries the error flag.
func TestUARTRxOverflow(t *testing.T) {
	m := New()
	r := &recorder{}
	for i := 0; i < 520; i++ {
		r.send = append(r.send, byte(i))
	}
	m.AttachUART(0, r)
	uartAt(m, 0)
	m.in(0x133B)
	uartAt(m, 384*2430)
	if v := m.in(0x133B); v&0x08 == 0 {
		t.Errorf("status %02X at 384 bytes: near full not set", v)
	}
	uartAt(m, 514*2430)
	v := m.in(0x133B)
	if v&0x04 == 0 || v&0x01 == 0 {
		t.Errorf("status %02X after 514 bytes: want overflow and data", v)
	}
	if v := m.in(0x133B); v&0x04 != 0 {
		t.Errorf("overflow not cleared by the status read: %02X", v)
	}
	if b := m.in(0x143B); b != 0 {
		t.Errorf("first byte %d", b)
	}
	// the held byte 512 moved into the FIFO; 513 was lost
	for i := 1; i < 512; i++ {
		m.in(0x143B)
	}
	if b := m.in(0x143B); b != byte(512&0xFF) {
		t.Errorf("held byte %d, want %d", b, byte(512&0xFF))
	}
	// without a status read in between, the next byte stored carries the error flag
	m2 := New()
	r2 := &recorder{}
	for i := 0; i < 520; i++ {
		r2.send = append(r2.send, byte(i))
	}
	m2.AttachUART(0, r2)
	uartAt(m2, 514*2430)
	m2.in(0x143B) // room: the held byte moves in
	uartAt(m2, 515*2430)
	m2.in(0x143B)
	c := &m2.uart.ch[0]
	if last := c.rx[len(c.rx)-1]; last != 0x100|514&0xFF {
		t.Errorf("byte after the overflow stored as %03X, want %03X (513 lost)", last, 0x100|514&0xFF)
	}
	for len(c.rx) > 1 {
		m2.in(0x143B)
	}
	if v := m2.in(0x133B); v&0x25 != 0x25 {
		t.Errorf("status %02X: want overflow, data and the error flag of the head byte", v)
	}
}

func TestUARTLoopbackAndReset(t *testing.T) {
	m := New()
	lb := &loopback{}
	m.AttachUART(0, lb)
	for _, b := range []byte("HELLO") {
		m.out(0x133B, b)
	}
	uartAt(m, 20*2430)
	var got []byte
	for m.in(0x133B)&1 != 0 {
		got = append(got, m.in(0x143B))
	}
	if string(got) != "HELLO" {
		t.Errorf("loopback %q", got)
	}
	// frame bit 7: FIFOs emptied and held in reset
	m.out(0x133B, 'X')
	m.out(0x133B, 'Y')
	m.out(0x163B, 0x98)
	if v := m.in(0x133B); v&0x10 != 0 {
		t.Errorf("status %02X: Tx empty while in reset", v)
	}
	m.out(0x133B, 'Z') // dropped
	m.out(0x163B, 0x18)
	uartAt(m, m.uartNow()+10*2430)
	if v := m.in(0x133B); v != 0x10 {
		t.Errorf("status after reset %02X, want 10", v)
	}
	if len(lb.q) != 0 {
		t.Errorf("device got %q after the reset", lb.q)
	}
}

// UART 1 reaches its device only with NextReg $A0 bits 5-4 set, and
// neither UART while NextReg $0B redirects it to a joystick port.
func TestUARTRouting(t *testing.T) {
	m := New()
	r := &recorder{}
	m.AttachUART(1, r)
	m.out(0x153B, 0x40)
	m.out(0x133B, 1)
	uartAt(m, 3000)
	m.in(0x133B)
	if len(r.got) != 0 {
		t.Fatalf("delivered with $A0 = 0")
	}
	m.SetNextReg(0xA0, 0x30)
	m.out(0x133B, 2)
	uartAt(m, 6000)
	m.in(0x133B)
	if string(r.got) != "\x02" {
		t.Fatalf("got %q with $A0 = 30", r.got)
	}
	m.SetNextReg(0x0B, 0xA1) // UART 1 on the joystick port
	m.out(0x133B, 3)
	uartAt(m, 9000)
	m.in(0x133B)
	if len(r.got) != 1 {
		t.Fatalf("delivered while redirected to the joystick")
	}
	// UART 0 untouched by the selection: nothing attached, bytes go nowhere
	m.out(0x153B, 0x00)
	m.out(0x133B, 4)
	if len(r.got) != 1 {
		t.Fatal("UART 0 byte reached UART 1's device")
	}
}

// A device at another baud rate sees nothing and sends framing errors.
func TestUARTBaudMismatch(t *testing.T) {
	m := New()
	r := &recorder{baud: 2000000, send: []byte("OK")}
	m.AttachUART(0, r)
	m.out(0x133B, 'A')
	uartAt(m, 3*2430)
	v := m.in(0x133B)
	if len(r.got) != 0 {
		t.Errorf("device at 2 Mbaud received %q at 115200", r.got)
	}
	if v&0x40 == 0 || v&1 == 0 {
		t.Errorf("status %02X: want framing error and garbage", v)
	}
	// 2 Mbaud: prescaler 14
	m.out(0x143B, 14)
	m.out(0x143B, 0x80)
	r.got, r.send = nil, []byte("OK")
	m.in(0x163B) // reads do not change anything
	for m.in(0x133B)&1 != 0 {
		m.in(0x143B)
	}
	m.out(0x133B, 'B')
	uartAt(m, m.uartNow()+10*140*3)
	var got []byte
	for m.in(0x133B)&1 != 0 {
		got = append(got, m.in(0x143B))
	}
	if string(r.got) != "B" || string(got) != "OK" {
		t.Errorf("at 2 Mbaud: device got %q, Next got %q", r.got, got)
	}
}

// Rx and Tx sources: edges set the status, enabled ones request in
// hardware IM2 mode or pulse otherwise.
func TestUARTInterrupts(t *testing.T) {
	m := New()
	r := &recorder{send: []byte{1, 2}}
	m.AttachUART(0, r)
	m.SetNextReg(0xC0, 0x01) // hw IM2 mode
	m.CPU.IM = 2
	m.SetNextReg(0xC6, 0x05) // UART 0 Rx available and Tx empty
	m.in(0x133B)             // the device is asked now
	uartAt(m, 2430)
	m.in(0x133B)
	if m.im2.dev[1] != im2Request {
		t.Fatalf("Rx device state %d, want a request", m.im2.dev[1])
	}
	m.sel = 0xCA
	if v := m.in(0x253B); v&1 == 0 {
		t.Errorf("$CA %02X: UART 0 Rx bit not set", v)
	}
	m.SetNextReg(0xCA, 0x03)
	m.im2.dev[1] = im2Idle
	// a second byte while the first is unread: no new edge
	uartAt(m, 2*2430)
	m.in(0x133B)
	if m.im2.dev[1] != im2Idle {
		t.Errorf("second byte raised another request")
	}
	m.in(0x143B)
	m.in(0x143B)
	// Tx empty: the FIFO empties when the transmitter takes the byte
	m.out(0x133B, 'x')
	if m.im2.dev[12] != im2Request {
		t.Errorf("Tx device state %d, want a request after the FIFO emptied", m.im2.dev[12])
	}

	// pulse mode, Rx enabled for near full only: one byte sets the status only
	m2 := New()
	r2 := &recorder{send: []byte{9}}
	m2.AttachUART(1, r2)
	m2.SetNextReg(0xA0, 0x30)
	m2.SetNextReg(0xC6, 0x30)
	m2.out(0x153B, 0x40)
	m2.in(0x133B)
	uartAt(m2, 2430)
	m2.in(0x133B)
	if m2.intPending {
		t.Errorf("pulse for one byte with near-full-only enable")
	}
	m2.SetNextReg(0xC6, 0x10)
	m2.in(0x143B)
	r2.send = []byte{7}
	m2.in(0x133B)
	uartAt(m2, 3*2430)
	m2.in(0x133B)
	if !m2.intPending {
		t.Errorf("no pulse for a byte with the Rx enable in pulse mode")
	}
	if m2.im2Status()&(1<<2) == 0 {
		t.Errorf("UART 1 Rx status bit not set")
	}
}

// A program polls the status port and reads the echo of the byte it sent;
// the bytes move during RunFrame through the raster event loop.
func TestUARTProgramLoopback(t *testing.T) {
	m := New()
	m.AttachUART(0, &loopback{})
	prog := []byte{
		0x3E, 'Z', // LD A,'Z'
		0x01, 0x3B, 0x13, // LD BC,$133B
		0xED, 0x79, // OUT (C),A
		0xED, 0x78, // loop: IN A,(C)
		0xE6, 0x01, // AND 1
		0x28, 0xFA, // JR Z,loop
		0x01, 0x3B, 0x14, // LD BC,$143B
		0xED, 0x78, // IN A,(C)
		0x32, 0x00, 0x90, // LD ($9000),A
		0x76, // HALT
	}
	m.Load(0x8000, prog)
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFFE)
	m.CPU.IFF1, m.CPU.IFF2 = 0, 0
	m.RunFrame()
	if v := m.Peek(0x9000); v != 'Z' {
		t.Fatalf("echo %02X", v)
	}
	if !m.CPU.Halted {
		t.Fatalf("not halted, PC %04X", m.CPU.PC())
	}
}

// Without a device the line is idle: bytes are sent (and lost), nothing
// arrives.
func TestUARTOpenLine(t *testing.T) {
	m := New()
	m.out(0x133B, 'a')
	uartAt(m, 3000)
	if v := m.in(0x133B); v != 0x10 {
		t.Errorf("status %02X, want 10", v)
	}
}

// A soft reset selects UART 0 and empties the FIFOs; the prescalers stay.
func TestUARTSoftReset(t *testing.T) {
	m := New()
	m.AttachUART(0, &recorder{send: []byte("abc")})
	m.in(0x133B)
	uartAt(m, 10*2430)
	m.out(0x143B, 14)
	m.out(0x153B, 0x40)
	m.uartReset(false)
	if m.uart.sel != 0 || len(m.uart.ch[0].rx) != 0 || m.uart.ch[0].lsb != 142 {
		t.Errorf("after soft reset: sel %d, rx %d, prescaler %d", m.uart.sel, len(m.uart.ch[0].rx), m.uart.ch[0].lsb)
	}
}

// Waiter: WaitReply is called once per burst, when the Next has sent bytes
// and polls with nothing to receive.
type waiter struct {
	recorder // answers only what the test puts in send
	waits    int
}

func (w *waiter) WaitReply() { w.waits++ }

func TestUARTWaitReply(t *testing.T) {
	m := New()
	w := &waiter{}
	m.AttachUART(0, w)
	m.in(0x133B)
	if w.waits != 0 {
		t.Fatalf("waited before anything was sent")
	}
	m.out(0x133B, 'q')
	m.in(0x133B) // still sending
	if w.waits != 0 {
		t.Fatalf("waited while sending")
	}
	uartAt(m, 2430)
	m.in(0x133B) // sent: one read (before sending more) is not a wait
	if w.waits != 0 {
		t.Fatalf("waited on a single status read")
	}
	for i := 0; i < 20; i++ {
		m.in(0x133B) // polling for an answer that has not come
	}
	if w.waits != 1 {
		t.Errorf("waited %d times while polling, want once", w.waits)
	}
	w.send = []byte("r")
	uartAt(m, 4*2430)
	m.in(0x133B)
	m.in(0x143B)
	for i := 0; i < 20; i++ {
		m.in(0x133B)
	}
	if w.waits != 1 {
		t.Errorf("waited %d times for one burst", w.waits)
	}
}
