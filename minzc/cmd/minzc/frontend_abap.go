//go:build !noabap

package main

import (
	"github.com/minz/minzc/pkg/abap"
	"github.com/minz/minzc/pkg/hir"
)

// compileABAP runs the ABAP frontend. It is about half of the compiler's
// code size; building with -tags noabap leaves it out (frontend_noabap.go).
func compileABAP(src, name string, target uint8, agonZ80Runtime bool) (*hir.Module, error) {
	m, err := abap.Compile(src, name, target)
	if err == nil && agonZ80Runtime {
		err = abap.BindAgonZ80Runtime(m)
	}
	return m, err
}
