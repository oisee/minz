package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/minz/minzc/pkg/z80asm"
	"github.com/spf13/cobra"
)

var (
	outputFile    string
	listingFile   string
	symbolFile    string
	targetFlag    string
	formatFlag    string
	allowUndoc    bool
	strict        bool
	caseSensitive bool
	verbose       bool
	optSize       bool
	optSpeed      bool
	emitCosts     string
	costListing   string
	checkSPData   string
	spDataStrict  bool
)

var rootCmd = &cobra.Command{
	Use:   "mza [input.a80]",
	Short: "MinZ Z80 Assembler v1.1 with Macro Support",
	Long: `mza - MinZ Z80 Assembler v1.1 with Macro Support
━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
Modern Z80 assembler with macros, character literals and enhanced syntax

FEATURES:
  • MACRO SUPPORT:      Define and use powerful macros
  • Character literals:  LD A, 'H'  or  LD A, "H"
  • Escape sequences:    LD A, '\n' (newline), '\t' (tab)
  • String data:         DB "Hello, World!", 13, 10
  • Mixed operands:      DB "Text", 0, 'X', $FF
  • Hex formats:         $FF, 0xFF, #FF, FFh
  • Binary format:       %10101010
  • Undocumented ops:    SLL, IXH, IXL, IYH, IYL

MACRO FEATURES:
  MACRO name param1, param2     Define macro
    ; macro body               
  ENDM                          End macro definition
  
  name arg1, arg2               Invoke macro
  
  Built-in macros:
    PUSH_ALL                    Save all registers
    POP_ALL                     Restore all registers
    MEMCPY dst, src, size       Copy memory block
    MEMSET dst, value, size     Fill memory block
    CALL_HL                     Call address in HL
    DELAY count                 Simple delay loop

DIRECTIVES:
  ORG $8000           Set origin address
  DB/DEFB             Define bytes
  DW/DEFW             Define words (16-bit)
  DS/DEFS             Define space
  EQU                 Define constant
  MACRO/ENDM          Define macro
  END                 End of source

TARGETS (-t):
  generic      Raw binary output (.bin)
  zxspectrum   ZX Spectrum 48K snapshot (.sna)
  zxtap        ZX Spectrum tape file (.tap)
  cpm          CP/M 2.2 command file (.com), ORG $0100
  msx          MSX cartridge ROM (.rom)
  agon         Agon Light 2 / eZ80 executable (.bin)

OUTPUT FORMATS (-f):
  auto         Use target default (default)
  bin / raw    Raw binary, no header — overrides target format
  sna          ZX Spectrum .SNA snapshot (49179 bytes)
  tap          ZX Spectrum .TAP tape image
  com          CP/M .COM executable

EXAMPLES:
  mza program.a80                     # Assemble to .bin (generic)
  mza -t zxspectrum program.a80       # ZX Spectrum .sna snapshot
  mza -t zxtap program.a80            # ZX Spectrum .tap tape
  mza -t cpm program.a80              # CP/M .com executable
  mza -t zxspectrum -f bin prog.a80   # Raw binary (no SNA wrapper)
  mza -o game.sna program.a80         # Auto-detect target from extension
  mza -l program.lst program.a80      # Generate listing
  mza -s symbols.sym program.a80      # Generate symbol table
  mza -v program.a80                  # Verbose output
  mza program.asm                     # .asm extension also accepted
  mza prog.a80 -o prog.bin --emit-costs prog.costs.json
                                      # T-state bounds per function
                                      # (mark entries with "; @func")
  mza prog.a80 -o prog.bin --check-sp-data prog.sp.json
                                      # SP used as a data pointer while
                                      # interrupts may be accepted`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		inputFile := args[0]

		// Accept .a80, .asm, .z80 extensions (no warning for common assembly extensions)
		ext := strings.ToLower(filepath.Ext(inputFile))
		if ext != ".a80" && ext != ".asm" && ext != ".z80" && ext != ".s" {
			fmt.Fprintf(os.Stderr, "Warning: Input file has unusual extension %q (expected .a80, .asm, .z80)\n", ext)
		}

		// Infer target from output file extension if target is generic and output is specified
		effectiveTarget := targetFlag
		if effectiveTarget == "generic" && outputFile != "" {
			ext := strings.ToLower(filepath.Ext(outputFile))
			switch ext {
			case ".sna":
				effectiveTarget = "zxspectrum"
				if verbose {
					fmt.Printf("Inferred target 'zxspectrum' from .sna output extension\n")
				}
			case ".tap":
				effectiveTarget = "zxtap"
				if verbose {
					fmt.Printf("Inferred target 'zxtap' from .tap output extension\n")
				}
			case ".com":
				effectiveTarget = "cpm"
				if verbose {
					fmt.Printf("Inferred target 'cpm' from .com output extension\n")
				}
			}
		}

		// Parse target
		target, err := z80asm.ParseTarget(effectiveTarget)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			fmt.Fprintf(os.Stderr, "Available targets: %s\n", strings.Join(z80asm.ListTargets(), ", "))
			os.Exit(1)
		}

		targetConfig := z80asm.GetTargetConfig(target)

		// Determine output file name and format
		if outputFile == "" {
			ext := filepath.Ext(inputFile)
			base := strings.TrimSuffix(inputFile, ext)

			// Use target-specific extension if no format specified
			if formatFlag == "auto" {
				outputFile = base + targetConfig.OutputFormat.Extension
			} else {
				outputFile = base + "." + formatFlag
			}
		}

		if verbose {
			fmt.Printf("MinZ Z80 Assembler v1.1\n")
			fmt.Printf("Target: %s (%s)\n", targetConfig.Name, targetConfig.Description)
			fmt.Printf("Input:  %s\n", inputFile)
			fmt.Printf("Output: %s (%s)\n", outputFile, targetConfig.OutputFormat.Description)
			if listingFile != "" {
				fmt.Printf("Listing: %s\n", listingFile)
			}
			if symbolFile != "" {
				fmt.Printf("Symbols: %s\n", symbolFile)
			}
			fmt.Println()
		}

		// Create assembler with configuration
		assembler := z80asm.NewAssembler()
		assembler.AllowUndocumented = allowUndoc
		assembler.Strict = strict
		assembler.WarnJRPromotion = true
		assembler.CaseSensitive = caseSensitive
		switch {
		case optSize:
			assembler.OptMode = z80asm.OptSize
		case optSpeed:
			assembler.OptMode = z80asm.OptSpeed
		}

		// Set target platform
		if err := assembler.SetTarget(target); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to set target: %v\n", err)
			os.Exit(1)
		}

		// Assemble the file
		result, err := assembler.AssembleFile(inputFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Assembly failed: %v\n", err)
			os.Exit(1)
		}

		// DISPLAY directives (sjasmplus prints them the same way)
		for _, text := range result.Display {
			fmt.Printf("> %s\n", text)
		}

		// Check for assembly errors
		if len(result.Errors) > 0 {
			fmt.Fprintf(os.Stderr, "Assembly errors:\n")
			for _, err := range result.Errors {
				fmt.Fprintf(os.Stderr, "  %v\n", err)
			}
			os.Exit(1)
		}

		// Generate output — raw binary if format is "bin" or "raw", else target-specific
		var outputData []byte
		if formatFlag == "bin" || formatFlag == "raw" {
			outputData = result.Binary
		} else if targetConfig.OutputFormat.Generator != nil {
			outputData, err = targetConfig.OutputFormat.Generator(result)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Failed to generate %s output: %v\n", targetConfig.Name, err)
				os.Exit(1)
			}
		} else {
			outputData = result.Binary
		}

		// Write output file
		if err := os.WriteFile(outputFile, outputData, 0644); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to write output file %s: %v\n", outputFile, err)
			os.Exit(1)
		}

		// Generate listing file if requested
		if listingFile != "" {
			if err := generateListingFile(listingFile, result); err != nil {
				fmt.Fprintf(os.Stderr, "Failed to write listing file %s: %v\n", listingFile, err)
				os.Exit(1)
			}
		}

		if emitCosts != "" {
			if err := writeCosts(result, target, emitCosts, costListing); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
		} else if costListing != "" {
			fmt.Fprintf(os.Stderr, "Error: --cost-listing needs --emit-costs\n")
			os.Exit(1)
		}

		spFailed := false
		if checkSPData != "" {
			failed, err := writeSPData(result, target, inputFile, checkSPData, spDataStrict, os.Stderr)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			spFailed = failed
		} else if spDataStrict {
			fmt.Fprintf(os.Stderr, "Error: --check-sp-data-strict needs --check-sp-data\n")
			os.Exit(1)
		}

		// Generate symbol file if requested
		if symbolFile != "" {
			if err := generateSymbolFile(symbolFile, result); err != nil {
				fmt.Fprintf(os.Stderr, "Failed to write symbol file %s: %v\n", symbolFile, err)
				os.Exit(1)
			}
		}

		// Print summary
		if verbose || len(result.Warnings) > 0 {
			fmt.Printf("Assembly completed successfully:\n")
			fmt.Printf("  Origin: $%04X\n", result.Origin)
			fmt.Printf("  Size: %d bytes ($%04X)\n", result.Size, result.Size)
			fmt.Printf("  Symbols: %d\n", len(result.Symbols))

			if len(result.Warnings) > 0 {
				fmt.Printf("  Warnings:\n")
				for _, warning := range result.Warnings {
					fmt.Printf("    %s\n", warning)
				}
			}
		}
		if spFailed {
			os.Exit(2)
		}
	},
}

func init() {
	// Output options
	rootCmd.Flags().StringVarP(&outputFile, "output", "o", "", "output file (default: input.ext based on target)")
	rootCmd.Flags().StringVarP(&listingFile, "listing", "l", "", "generate listing file")
	rootCmd.Flags().StringVarP(&symbolFile, "symbols", "s", "", "generate symbol file")

	// Target options
	rootCmd.Flags().StringVarP(&targetFlag, "target", "t", "generic", "target platform (generic, zxspectrum, zxtap, cpm, msx, gameboy, agon, next = ZX Spectrum Next with Z80N instructions)")
	rootCmd.Flags().StringVarP(&formatFlag, "format", "f", "auto", "output format (auto, bin, sna, tap, com, rom)")

	// Assembly options
	rootCmd.Flags().BoolVarP(&allowUndoc, "undocumented", "u", true, "allow undocumented Z80 instructions")
	rootCmd.Flags().BoolVar(&strict, "strict", false, "strict assembly mode")
	rootCmd.Flags().BoolVarP(&caseSensitive, "case-sensitive", "c", true, "case-sensitive labels")

	// Optimization options (affect JRS pseudo-instruction)
	rootCmd.Flags().BoolVar(&optSize, "Osize", false, "optimize for code size: JRS→JR where in range (2B), JP when not (3B)")
	rootCmd.Flags().BoolVar(&optSpeed, "Ospeed", false, "optimize for speed: JRS→JP always (3B, 10T, no range limit)")

	// Cost report
	rootCmd.Flags().StringVar(&emitCosts, "emit-costs", "", "write per-function T-state bounds as JSON (docs/Cost_Report.md); entries: '; @func' labels, CALL targets, program entry")
	rootCmd.Flags().StringVar(&costListing, "cost-listing", "", "with --emit-costs: write a listing with a '; cost' line before each function")

	// SP-as-data check
	rootCmd.Flags().StringVar(&checkSPData, "check-sp-data", "", "check for SP used as a data pointer while interrupts may be accepted; write JSON (docs/SP_Data_Check.md); exit 2 on an untolerated error")
	rootCmd.Flags().BoolVar(&spDataStrict, "check-sp-data-strict", false, "with --check-sp-data: also exit 2 on an untolerated warning")

	// General options
	rootCmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "verbose output")
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

// generateListingFile creates a listing file with addresses and machine code
func generateListingFile(filename string, result *z80asm.Result) error {
	var lines []string

	lines = append(lines, "MinZ Z80 Assembler Listing")
	lines = append(lines, "==========================")
	lines = append(lines, "")

	for _, line := range result.Listing {
		if len(line.Bytes) > 0 {
			// Format: "8000  21 34 12    LD HL,$1234"
			codeHex := ""
			for i, b := range line.Bytes {
				if i > 0 {
					codeHex += " "
				}
				codeHex += fmt.Sprintf("%02X", b)
			}
			addrFmt := "%04X  %-12s %s"
			if result.EZ80 {
				addrFmt = "%06X  %-12s %s" // 24-bit eZ80 addresses
			}
			lines = append(lines, fmt.Sprintf(addrFmt,
				line.Address, codeHex, line.SourceLine))
		} else {
			// Format: "             ; comment or directive"
			lines = append(lines, fmt.Sprintf("              %s", line.SourceLine))
		}
	}

	content := strings.Join(lines, "\n")
	return os.WriteFile(filename, []byte(content), 0644)
}

// generateSymbolFile creates a symbol file with label definitions
func generateSymbolFile(filename string, result *z80asm.Result) error {
	var lines []string

	lines = append(lines, "MinZ Z80 Assembler Symbol Table")
	lines = append(lines, "==============================")
	lines = append(lines, "")

	for name, addr := range result.Symbols {
		symFmt := "%-20s = $%04X (%d)"
		if result.EZ80 {
			symFmt = "%-20s = $%06X (%d)" // 24-bit eZ80 addresses
		}
		lines = append(lines, fmt.Sprintf(symFmt, name, addr, addr))
	}

	content := strings.Join(lines, "\n")
	return os.WriteFile(filename, []byte(content), 0644)
}
