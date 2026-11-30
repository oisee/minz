package main

// resolveNextTarget applies --target=next (ZX Spectrum Next): the platform is
// the ZX Spectrum and, unless -b was given, the backend is z80n (ADR 0056).
// -b z80n alone keeps the platform chosen by --target.
func resolveNextTarget(backendSet bool) {
	switch target {
	case "next", "zxnext":
		target = "zxspectrum"
		if !backendSet {
			backend = "z80n"
		}
	}
}
