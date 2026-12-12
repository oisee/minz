//go:build noabap

package main

import (
	"errors"

	"github.com/minz/minzc/pkg/hir"
)

// compileABAP in a build without the ABAP frontend (-tags noabap): a
// smaller compiler for hosts where the binary size matters.
func compileABAP(src, name string, target uint8, agonZ80Runtime bool) (*hir.Module, error) {
	return nil, errors.New("this compiler was built without the ABAP frontend (-tags noabap)")
}
