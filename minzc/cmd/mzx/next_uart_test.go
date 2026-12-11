package main

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The test binary doubles as the far end: with MZX_UART_ECHO=1 it copies
// stdin to stdout (an echo over the serial line).
func TestMain(m *testing.M) {
	if os.Getenv("MZX_UART_ECHO") == "1" {
		io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestSplitCommand(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"pisim --root /x", []string{"pisim", "--root", "/x"}},
		{"  a\tb  ", []string{"a", "b"}},
		{`prog 'two words' "x \"y\" \\z" a\ b`, []string{"prog", "two words", `x "y" \z`, "a b"}},
		{`p ''`, []string{"p", ""}},
		{`p a'b'c`, []string{"p", "abc"}},
	} {
		got, err := splitCommand(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"", "   ", "p 'x", `p "x`, `p x\`} {
		if _, err := splitCommand(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseNextType(t *testing.T) {
	evs, err := parseNextType([]string{`10:.Ab1 \n`}, 4, 6)
	if err != nil {
		t.Fatal(err)
	}
	want := [][][2]int{
		{nextMatrixKeys["SS"], nextMatrixKeys["M"]},
		{nextMatrixKeys["CS"], nextMatrixKeys["A"]},
		{nextMatrixKeys["B"]},
		{nextMatrixKeys["1"]},
		{nextMatrixKeys["SPACE"]},
		{nextMatrixKeys["ENTER"]},
	}
	if len(evs) != len(want) {
		t.Fatalf("%d events", len(evs))
	}
	for i, e := range evs {
		if e.from != 10+10*i || e.to != 14+10*i || !reflect.DeepEqual(e.matrix, want[i]) {
			t.Errorf("event %d: %+v", i, e)
		}
	}
	for _, bad := range []string{"x:a", "-1:a", "5:€", "5"} {
		if _, err := parseNextType([]string{bad}, 4, 6); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, _, err := parseTypeRate("0/3"); err == nil {
		t.Error("hold 0 accepted")
	}
	if h, g, err := parseTypeRate("3/5"); err != nil || h != 3 || g != 5 {
		t.Errorf("3/5: %d %d %v", h, g, err)
	}
}

// --uart0-cmd: a program sends "HI" and stores what comes back from an echo
// process; --uart-log records both directions.
func TestUARTCommandEcho(t *testing.T) {
	t.Setenv("MZX_UART_ECHO", "1")
	dir := t.TempDir()
	prog := []byte{
		0xF3,             // DI
		0x01, 0x3B, 0x13, // LD BC,$133B
		0x3E, 'H', 0xED, 0x79, // LD A,'H' : OUT (C),A
		0x3E, 'I', 0xED, 0x79, // LD A,'I' : OUT (C),A
		0x21, 0x00, 0x90, // LD HL,$9000
		0x1E, 0x02, // LD E,2
		0x01, 0x3B, 0x13, // wait: LD BC,$133B
		0xED, 0x78, // IN A,(C)
		0xE6, 0x01, // AND 1
		0x28, 0xF7, // JR Z,wait
		0x06, 0x14, // LD B,$14 (port $143B)
		0xED, 0x78, // IN A,(C)
		0x77, 0x23, // LD (HL),A : INC HL
		0x1D,       // DEC E
		0x20, 0xEE, // JR NZ,wait
		0x76, // HALT
	}
	bin := filepath.Join(dir, "p.bin")
	if err := os.WriteFile(bin, prog, 0o644); err != nil {
		t.Fatal(err)
	}
	logf := filepath.Join(dir, "uart.log")
	c := parseNextArgs([]string{"--model", "next", "--run", bin + "@8000",
		"--uart0-cmd", "'" + os.Args[0] + "' -test.run=^$", "--uart-log", logf})
	m, err := newNextMachine(c)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && !m.CPU.Halted; i++ {
		m.RunFrame()
	}
	got := []byte{m.Peek(0x9000), m.Peek(0x9001)}
	halted := m.CPU.Halted
	m.Close()
	if !halted || string(got) != "HI" {
		t.Fatalf("halted %v, echo %q", halted, got)
	}
	b, err := os.ReadFile(logf)
	if err != nil {
		t.Fatal(err)
	}
	log := string(b)
	for _, want := range []string{"uart0 > 48 ", "uart0 < 48 ", "|HI|"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

func TestUARTFlagErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--uart1-cmd", "'unterminated"},
		{"--uart0-baud", "9600"},
		{"--uart-wait", "-1"},
		{"--uart1-cmd", "/nonexistent/program-for-mzx-test"},
	} {
		c := parseNextArgs(append([]string{"--model", "next", "--run", "x@8000"}, args...))
		dir := t.TempDir()
		x := filepath.Join(dir, "x")
		os.WriteFile(x, []byte{0x76}, 0o644)
		c.runF = x + "@8000"
		if m, err := newNextMachine(c); err == nil {
			m.Close()
			t.Errorf("%v: accepted", args)
		}
	}
}
