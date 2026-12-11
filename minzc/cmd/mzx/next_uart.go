package main

// --uart0-cmd / --uart1-cmd: a host process as the far end of a UART of
// --model next, and --uart-log, a log of the bytes on the lines.
//
// The process is started directly (no shell): the command string is split
// into words with simple quoting and the first word is the program. The
// emulated program's bytes go to the process's stdin and the process's
// stdout comes back as received bytes, raw, at the UART's baud rate in
// emulated time; its stderr goes to mzx's stderr. This gives whatever
// runs in the emulator a channel to that process and nothing else.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/minz/minzc/pkg/nextzx"
)

// splitCommand splits s into words: blanks separate words, '...' quotes
// literally, "..." quotes with \" and \\ as escapes, and a backslash outside
// quotes takes the next character literally.
func splitCommand(s string) ([]string, error) {
	var words []string
	var w strings.Builder
	in := false // inside a word
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\n':
			if in {
				words = append(words, w.String())
				w.Reset()
				in = false
			}
		case ch == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, fmt.Errorf("%q: unterminated '", s)
			}
			w.WriteString(s[i+1 : i+1+j])
			i += j + 1
			in = true
		case ch == '"':
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
					i++
				}
				w.WriteByte(s[i])
			}
			if i >= len(s) {
				return nil, fmt.Errorf("%q: unterminated \"", s)
			}
			in = true
		case ch == '\\':
			if i+1 >= len(s) {
				return nil, fmt.Errorf("%q: trailing backslash", s)
			}
			i++
			w.WriteByte(s[i])
			in = true
		default:
			w.WriteByte(ch)
			in = true
		}
	}
	if in {
		words = append(words, w.String())
	}
	if len(words) == 0 {
		return nil, errors.New("empty command")
	}
	return words, nil
}

// procDevice is a host process on a UART line.
type procDevice struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	wait   time.Duration // how long WaitReply waits for output
	baud   int
	mu     sync.Mutex
	out    []byte // received from the process, not yet sent to the Next
	in     []byte // from the Next, not yet written to the process
	eof    bool   // the process closed its stdout
	closed bool
	outCh  chan struct{} // signalled when out grows or eof
	inCh   chan struct{} // signalled when in grows or closed
	done   chan struct{} // the writer has finished
}

// startProcDevice starts argv with its stdin and stdout on the line.
func startProcDevice(argv []string, wait time.Duration, baud int) (*procDevice, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	d := &procDevice{cmd: cmd, stdin: stdin, wait: wait, baud: baud,
		outCh: make(chan struct{}, 1), inCh: make(chan struct{}, 1), done: make(chan struct{})}
	go d.reader(stdout)
	go d.writer()
	return d, nil
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (d *procDevice) reader(r io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		d.mu.Lock()
		d.out = append(d.out, buf[:n]...)
		if err != nil {
			d.eof = true
		}
		d.mu.Unlock()
		signal(d.outCh)
		if err != nil {
			return
		}
	}
}

func (d *procDevice) writer() {
	defer close(d.done)
	var chunk []byte
	for {
		d.mu.Lock()
		chunk, d.in = append(chunk[:0], d.in...), d.in[:0]
		closed := d.closed
		d.mu.Unlock()
		if len(chunk) > 0 {
			if _, err := d.stdin.Write(chunk); err != nil {
				return
			}
			continue
		}
		if closed {
			return
		}
		<-d.inCh
	}
}

// FromNext queues a byte for the process's stdin.
func (d *procDevice) FromNext(b byte, _ time.Duration) {
	d.mu.Lock()
	d.in = append(d.in, b)
	d.mu.Unlock()
	signal(d.inCh)
}

// ToNext returns the next byte of the process's stdout, if one has arrived.
func (d *procDevice) ToNext(_ time.Duration) (byte, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.out) == 0 {
		return 0, false
	}
	b := d.out[0]
	d.out = d.out[1:]
	return b, true
}

// WaitReply waits up to d.wait of wall-clock time for output.
func (d *procDevice) WaitReply() {
	timer := time.NewTimer(d.wait)
	defer timer.Stop()
	for {
		d.mu.Lock()
		ready := len(d.out) > 0 || d.eof
		d.mu.Unlock()
		if ready {
			return
		}
		select {
		case <-d.outCh:
		case <-timer.C:
			return
		}
	}
}

func (d *procDevice) BaudRate() int { return d.baud }

// Close ends the process: stdin is closed, then it gets a second to exit.
func (d *procDevice) Close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	signal(d.inCh)
	select {
	case <-d.done:
	case <-time.After(time.Second):
	}
	d.stdin.Close()
	exited := make(chan error, 1)
	go func() { exited <- d.cmd.Wait() }()
	select {
	case err := <-exited:
		return err
	case <-time.After(time.Second):
		d.cmd.Process.Kill()
		return <-exited
	}
}

// uartLog writes the bytes on the lines, one line per run of bytes in one
// direction within one frame (at most 16 bytes): frame, emulated time,
// UART, direction (> from the Next, < to the Next), hex and ASCII.
type uartLog struct {
	mu     sync.Mutex
	w      *bufio.Writer
	f      *os.File
	frames func() uint64
	cur    struct {
		n     int
		dir   byte
		frame uint64
		at    time.Duration
		b     []byte
	}
}

func (l *uartLog) add(n int, dir byte, b byte, at time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.frames()
	c := &l.cur
	if len(c.b) > 0 && (c.n != n || c.dir != dir || c.frame != f || len(c.b) == 16) {
		l.flushLine()
	}
	if len(c.b) == 0 {
		c.n, c.dir, c.frame, c.at = n, dir, f, at
	}
	c.b = append(c.b, b)
}

func (l *uartLog) flushLine() {
	c := &l.cur
	if len(c.b) == 0 {
		return
	}
	fmt.Fprintf(l.w, "%7d %12.6f uart%d %c ", c.frame, c.at.Seconds(), c.n, c.dir)
	for i := 0; i < 16; i++ {
		if i < len(c.b) {
			fmt.Fprintf(l.w, "%02X ", c.b[i])
		} else {
			l.w.WriteString("   ")
		}
	}
	l.w.WriteByte('|')
	for _, b := range c.b {
		if b < 0x20 || b > 0x7E {
			b = '.'
		}
		l.w.WriteByte(b)
	}
	l.w.WriteString("|\n")
	c.b = c.b[:0]
}

func (l *uartLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flushLine()
	err := l.w.Flush()
	if cerr := l.f.Close(); err == nil {
		err = cerr
	}
	return err
}

// loggedDevice logs the bytes of one UART and passes them on (dev may be
// nil: an idle line whose transmitted bytes are still logged).
type loggedDevice struct {
	n   int
	dev nextzx.SerialDevice
	log *uartLog
}

func (d *loggedDevice) FromNext(b byte, at time.Duration) {
	d.log.add(d.n, '>', b, at)
	if d.dev != nil {
		d.dev.FromNext(b, at)
	}
}

func (d *loggedDevice) ToNext(at time.Duration) (byte, bool) {
	if d.dev == nil {
		return 0, false
	}
	b, ok := d.dev.ToNext(at)
	if ok {
		d.log.add(d.n, '<', b, at)
	}
	return b, ok
}

func (d *loggedDevice) WaitReply() {
	if w, ok := d.dev.(nextzx.SerialWaiter); ok {
		w.WaitReply()
	}
}

func (d *loggedDevice) BaudRate() int {
	if b, ok := d.dev.(nextzx.SerialBaud); ok {
		return b.BaudRate()
	}
	return 0
}

// Close closes the device; the second UART's Close also closes the log.
func (d *loggedDevice) Close() error {
	var err error
	if c, ok := d.dev.(io.Closer); ok {
		err = c.Close()
	}
	if d.n == 1 {
		if lerr := d.log.Close(); err == nil {
			err = lerr
		}
	}
	return err
}

// attachUARTs applies --uart0-cmd, --uart1-cmd, their baud rates,
// --uart-wait and --uart-log to m.
func attachUARTs(c *nextConfig, m *nextzx.Machine) error {
	if c.uartWait < 0 {
		return fmt.Errorf("--uart-wait %d: want 0 or more milliseconds", c.uartWait)
	}
	cmds := [2]string{c.uart0Cmd, c.uart1Cmd}
	bauds := [2]int{c.uart0Baud, c.uart1Baud}
	var devs [2]nextzx.SerialDevice
	for n, s := range cmds {
		if bauds[n] < 0 {
			return fmt.Errorf("--uart%d-baud %d: want 0 (any) or a rate", n, bauds[n])
		}
		if s == "" {
			if bauds[n] != 0 {
				return fmt.Errorf("--uart%d-baud needs --uart%d-cmd", n, n)
			}
			continue
		}
		argv, err := splitCommand(s)
		if err != nil {
			return fmt.Errorf("--uart%d-cmd: %v", n, err)
		}
		d, err := startProcDevice(argv, time.Duration(c.uartWait)*time.Millisecond, bauds[n])
		if err != nil {
			if n == 1 && devs[0] != nil {
				devs[0].(io.Closer).Close()
			}
			return fmt.Errorf("--uart%d-cmd: %v", n, err)
		}
		devs[n] = d
	}
	if c.uartLog != "" {
		f, err := os.Create(c.uartLog)
		if err != nil {
			for _, d := range devs {
				if d != nil {
					d.(io.Closer).Close()
				}
			}
			return err
		}
		l := &uartLog{w: bufio.NewWriter(f), f: f, frames: m.Frames}
		fmt.Fprintf(l.w, "# frame, emulated seconds, uart, > from the Next / < to the Next, bytes\n")
		for n := range devs {
			devs[n] = &loggedDevice{n: n, dev: devs[n], log: l}
		}
	}
	for n, d := range devs {
		if d != nil {
			m.AttachUART(n, d)
		}
	}
	return nil
}
