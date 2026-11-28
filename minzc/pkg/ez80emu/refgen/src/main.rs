//! ez80-ref: run single-step test cases through the tomm/ez80 crate and print the final state.
//!
//! Input (file or stdin): one case per line, space-separated `key=value` tokens, hex values:
//!   id=<text> adl=0|1 madl=0|1 mb=XX pc=XXXXXX a=XX f=XX bc=XXXXXX de=.. hl=.. ix=.. iy=..
//!   sps=XXXX spl=XXXXXX i=XX r=XX iff1=0|1 iff2=0|1 a2=XX f2=XX bc2=.. de2=.. hl2=..
//!   mseed=XXXXXXXX pseed=XXXXXXXX steps=N [until=1] mem=AAAAAA:BBBBBB..;AAAAAA:BB..
//! until=1 stops early once PC leaves the start address (repeating block instructions).
//! Memory not given by `mem` reads as fill(addr, mseed); port reads return fill(port, pseed).
//! Output (file given as 2nd argument): one JSON object per case with the final registers,
//! the final value of every written address, port writes in order, port reads, and the
//! number of cycles (PlainMachine model: 1 per memory/port access + use_cycles()).
use ez80::*;
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;
use std::io::{BufRead, Write};

pub fn fill(addr: u32, seed: u32) -> u8 {
    let mut x = (addr & 0xffffff).wrapping_mul(0x9E37_79B1) ^ seed;
    x ^= x >> 15;
    x = x.wrapping_mul(0x85EB_CA77);
    x ^= x >> 13;
    (x >> 8) as u8
}

struct TestMachine {
    mem: RefCell<BTreeMap<u32, u8>>,
    writes: BTreeMap<u32, u8>,
    outs: Vec<(u16, u8)>,
    ins: Vec<u16>,
    mseed: u32,
    pseed: u32,
    cycles: Cell<i64>,
}

impl Machine for TestMachine {
    fn peek(&self, address: u32) -> u8 {
        self.cycles.set(self.cycles.get() + 1);
        let a = address & 0xffffff;
        match self.mem.borrow().get(&a) {
            Some(v) => *v,
            None => fill(a, self.mseed),
        }
    }
    fn poke(&mut self, address: u32, value: u8) {
        self.cycles.set(self.cycles.get() + 1);
        let a = address & 0xffffff;
        self.mem.borrow_mut().insert(a, value);
        self.writes.insert(a, value);
    }
    fn use_cycles(&self, cycles: i32) {
        self.cycles.set(self.cycles.get() + cycles as i64);
    }
    fn port_in(&mut self, address: u16) -> u8 {
        self.cycles.set(self.cycles.get() + 1);
        self.ins.push(address);
        fill(address as u32 ^ 0x5a5a00, self.pseed)
    }
    fn port_out(&mut self, address: u16, value: u8) {
        self.cycles.set(self.cycles.get() + 1);
        self.outs.push((address, value));
    }
}

struct Setup {
    mem: Vec<u8>,
}
impl Machine for Setup {
    fn peek(&self, address: u32) -> u8 { self.mem[(address & 0xff) as usize] }
    fn poke(&mut self, _a: u32, _v: u8) {}
    fn use_cycles(&self, _c: i32) {}
    fn port_in(&mut self, _a: u16) -> u8 { 0 }
    fn port_out(&mut self, _a: u16, _v: u8) {}
}

fn hex(m: &BTreeMap<String, String>, k: &str) -> u32 {
    match m.get(k) {
        Some(v) => u32::from_str_radix(v, 16).unwrap_or_else(|_| panic!("bad hex for {}: {}", k, v)),
        None => 0,
    }
}

fn run_case(line: &str) -> String {
    let mut kv = BTreeMap::new();
    for tok in line.split_whitespace() {
        if let Some((k, v)) = tok.split_once('=') {
            kv.insert(k.to_string(), v.to_string());
        }
    }
    let id = kv.get("id").cloned().unwrap_or_default();
    let mut cpu = Cpu::new_ez80();

    // Alternate registers: load them into the main set and swap with EXX / EX AF,AF'
    // executed in ADL mode from a throw-away machine (EXX swaps 24 bits in this crate).
    {
        let r = cpu.registers();
        r.set8(Reg8::A, hex(&kv, "a2") as u8);
        r.set8(Reg8::F, hex(&kv, "f2") as u8);
        r.set24(Reg16::BC, hex(&kv, "bc2"));
        r.set24(Reg16::DE, hex(&kv, "de2"));
        r.set24(Reg16::HL, hex(&kv, "hl2"));
    }
    cpu.set_adl(true);
    cpu.state.set_pc(0);
    let mut setup = Setup { mem: vec![0xd9, 0x08, 0, 0] };
    cpu.execute_instruction(&mut setup);
    cpu.execute_instruction(&mut setup);

    {
        let r = cpu.registers();
        r.set8(Reg8::A, hex(&kv, "a") as u8);
        r.set8(Reg8::F, hex(&kv, "f") as u8);
        r.set24(Reg16::BC, hex(&kv, "bc"));
        r.set24(Reg16::DE, hex(&kv, "de"));
        r.set24(Reg16::HL, hex(&kv, "hl"));
        r.set24(Reg16::IX, hex(&kv, "ix"));
        r.set24(Reg16::IY, hex(&kv, "iy"));
        r.set16(Reg16::SP, hex(&kv, "sps") as u16);
        r.set24(Reg16::SP, hex(&kv, "spl"));
        r.set8(Reg8::I, hex(&kv, "i") as u8);
        r.set8(Reg8::R, hex(&kv, "r") as u8);
        r.iff1 = hex(&kv, "iff1") != 0;
        r.iff2 = hex(&kv, "iff2") != 0;
        r.mbase = hex(&kv, "mb") as u8;
        r.madl = hex(&kv, "madl") != 0;
        r.adl = hex(&kv, "adl") != 0;
        r.pc = hex(&kv, "pc") & 0xffffff;
    }

    let mut mem = BTreeMap::new();
    if let Some(spec) = kv.get("mem") {
        for chunk in spec.split(';').filter(|s| !s.is_empty()) {
            let (a, bytes) = chunk.split_once(':').expect("mem chunk");
            let base = u32::from_str_radix(a, 16).expect("mem addr");
            let b = bytes.as_bytes();
            for i in 0..b.len() / 2 {
                let v = u8::from_str_radix(std::str::from_utf8(&b[2 * i..2 * i + 2]).unwrap(), 16).unwrap();
                mem.insert((base + i as u32) & 0xffffff, v);
            }
        }
    }
    let mut m = TestMachine {
        mem: RefCell::new(mem),
        writes: BTreeMap::new(),
        outs: vec![],
        ins: vec![],
        mseed: hex(&kv, "mseed"),
        pseed: hex(&kv, "pseed"),
        cycles: Cell::new(0),
    };
    let steps = kv.get("steps").map(|s| s.parse::<u32>().unwrap()).unwrap_or(1);
    let until = kv.get("until").map(|s| s == "1").unwrap_or(false);
    let start_pc = cpu.state.pc(); // effective address ({MBASE,PC} in Z80 mode)
    let mut err = String::new();
    for _ in 0..steps {
        if until && (cpu.state.pc() != start_pc || cpu.state.halted) {
            break;
        }
        let res = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
            cpu.execute_instruction(&mut m);
        }));
        if let Err(e) = res {
            err = if let Some(s) = e.downcast_ref::<String>() {
                s.clone()
            } else if let Some(s) = e.downcast_ref::<&str>() {
                s.to_string()
            } else {
                "panic".to_string()
            };
            break;
        }
    }

    let halted = cpu.state.halted;
    let r = cpu.registers();
    let main = (
        r.get8(Reg8::A), r.get8(Reg8::F), r.get24(Reg16::BC), r.get24(Reg16::DE),
        r.get24(Reg16::HL), r.get24(Reg16::IX), r.get24(Reg16::IY), r.get16(Reg16::SP),
        r.get24(Reg16::SP), r.get8(Reg8::I), r.get8(Reg8::R), r.iff1, r.iff2, r.mbase,
        r.madl, r.adl, r.pc,
    );
    // Read the alternate set back by swapping again (state is discarded afterwards).
    cpu.set_adl(true);
    cpu.state.set_pc(0);
    cpu.state.halted = false;
    let mut setup2 = Setup { mem: vec![0xd9, 0x08, 0, 0] };
    cpu.execute_instruction(&mut setup2);
    cpu.execute_instruction(&mut setup2);
    let r = cpu.registers();
    let alt = (r.get8(Reg8::A), r.get8(Reg8::F), r.get24(Reg16::BC), r.get24(Reg16::DE), r.get24(Reg16::HL));

    let writes: Vec<String> = m.writes.iter().map(|(a, v)| format!("[{},{}]", a, v)).collect();
    let outs: Vec<String> = m.outs.iter().map(|(p, v)| format!("[{},{}]", p, v)).collect();
    let ins: Vec<String> = m.ins.iter().map(|p| format!("{}", p)).collect();
    format!(
        "{{\"id\":\"{}\",\"a\":{},\"f\":{},\"bc\":{},\"de\":{},\"hl\":{},\"ix\":{},\"iy\":{},\"sps\":{},\"spl\":{},\"i\":{},\"r\":{},\"iff1\":{},\"iff2\":{},\"mb\":{},\"madl\":{},\"adl\":{},\"pc\":{},\"a2\":{},\"f2\":{},\"bc2\":{},\"de2\":{},\"hl2\":{},\"halted\":{},\"cycles\":{},\"writes\":[{}],\"outs\":[{}],\"ins\":[{}],\"err\":{:?}}}",
        id, main.0, main.1, main.2, main.3, main.4, main.5, main.6, main.7, main.8, main.9, main.10,
        main.11 as u8, main.12 as u8, main.13, main.14 as u8, main.15 as u8, main.16,
        alt.0, alt.1, alt.2, alt.3, alt.4, halted as u8, m.cycles.get(),
        writes.join(","), outs.join(","), ins.join(","), err
    )
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if args.len() != 3 {
        eprintln!("usage: ez80-ref <cases.txt|-> <out.jsonl>");
        std::process::exit(2);
    }
    // Silence the default panic printer; panics are reported in the "err" field.
    std::panic::set_hook(Box::new(|_| {}));
    let input: Box<dyn BufRead> = if args[1] == "-" {
        Box::new(std::io::BufReader::new(std::io::stdin()))
    } else {
        Box::new(std::io::BufReader::new(std::fs::File::open(&args[1]).expect("open input")))
    };
    let mut out = std::io::BufWriter::new(std::fs::File::create(&args[2]).expect("create output"));
    let mut n = 0u64;
    for line in input.lines() {
        let line = line.expect("read");
        if line.trim().is_empty() || line.starts_with('#') {
            continue;
        }
        writeln!(out, "{}", run_case(&line)).unwrap();
        n += 1;
    }
    eprintln!("ez80-ref: {} cases", n);
}
