//go:build mzx_headless

package main

import "errors"

// nextWindowBuild: the headless build has no window for --model next.
const nextWindowBuild = false

func runNextWindow(*nextConfig) error {
	return errors.New("--window: not available in the headless build")
}
