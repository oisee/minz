"""Extract the 'Attributes' rows (Mnemonic, Operand, ADL Mode, Cycle, Opcode)
from the text of Zilog UM0077 (UM007715-0415) into TSV.

usage: python3 -I um0077_rows.py um0077.txt > rows.tsv 2> unparsed.txt
Columns: line, mnemonic, operand, adl, cycles, opcode (comma separated).
Rows whose layout the text extraction mangled (block-repeat formulas,
multi-line cycle text) are written to stderr for manual transcription.
"""
import re, sys

lines = open(sys.argv[1], encoding='utf-8', errors='replace').read().split('\n')
tok = r'(?:[0-9A-F]{2}|nn|mm|MM|dd|kk|jj)'
row = re.compile(r'^\s+([A-Z][A-Z0-9]*(?:\.[A-Z]+)?)(?: n)?\s+(.+?)\s+(X|x|0|1|0/1|—)\s+(\d+(?:/\d+)?)\s+(' + tok + r'(?:[ ,]+' + tok + r')*),?\s*$')
noop = re.compile(r'^\s+([A-Z][A-Z0-9]*(?:\.[A-Z]+)?)\s+(X|x|0|1|0/1|—)\s+(\d+(?:/\d+)?)\s+(' + tok + r'(?:[ ,]+' + tok + r')*),?\s*$')
inblk = False
blank = 0
for i, l in enumerate(lines):
    if 'Mnemonic' in l and 'Opcode' in l:
        inblk, blank = True, 0
        continue
    if not inblk:
        continue
    if not l.strip():
        blank += 1
        if blank >= 2:
            inblk = False
        continue
    blank = 0
    m = row.match(l)
    if m:
        mn, opnd, adl, cyc, code = m.groups()
    else:
        m = noop.match(l)
        if not m:
            print(f'{i+1}\t{l.strip()}', file=sys.stderr)
            continue
        mn, adl, cyc, code = m.groups()
        opnd = '—'
    opnd = re.sub(r',\s+', ',', opnd.strip())
    adl = {'x': 'X', '—': 'X'}.get(adl, adl)
    code = ','.join(re.findall(tok, code))
    print(f'{i+1}\t{mn}\t{opnd}\t{adl}\t{cyc}\t{code}')
