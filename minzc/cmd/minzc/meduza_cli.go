package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/meduzasys"
	"github.com/minz/minzc/pkg/pipeline"
)

// --meduza: build a program with a system block (ADR 0060) into one image
// per CPU and a manifest, in the directory given by -o.
var meduzaBuild bool

func init() {
	rootCmd.Flags().BoolVar(&meduzaBuild, "meduza", false, "build a Nanz program with a system block into Name.cpuN.bin/.a80/.sym and Name.meduza.json in the -o directory (ADR 0060)")
}

// meduzaModule handles a parsed Nanz module: a system block needs --meduza,
// --meduza needs a system block. done reports that the build happened.
func meduzaModule(m *hir.Module, sourceFile string, opts pipeline.Options) (done bool, err error) {
	if !meduzaBuild {
		if m.System != nil {
			return false, fmt.Errorf("%s has a system block (line %d): build it with --meduza -o DIR", sourceFile, m.System.Line)
		}
		return false, nil
	}
	dir := outputFile
	if dir == "" {
		dir = strings.TrimSuffix(sourceFile, filepath.Ext(sourceFile)) + ".meduza"
	}
	prog, err := meduzasys.Build(m, meduzasys.Options{Pipeline: opts})
	if err != nil {
		return true, err
	}
	mf, err := prog.WriteDir(dir)
	if err != nil {
		return true, err
	}
	for _, img := range prog.Images {
		stage := img.Stage
		if stage == "" {
			stage = "(no stage)"
		}
		fmt.Printf("cpu%d %-16s %5d bytes, %d functions, %d clones\n", img.CPU, stage, len(img.Bin), img.Funcs, img.Clones)
	}
	fmt.Printf("wrote %s\n", mf)
	return true, nil
}
