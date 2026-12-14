package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

// Version information. The Makefile may set these through -ldflags -X;
// otherwise they are filled from the version-control stamp that `go build`
// embeds when it builds inside a git checkout (see fillFromBuildInfo).
var (
	// Version from git tag (e.g., "v0.10.0")
	Version = "dev"

	// GitCommit is the full git commit hash, or "unknown".
	GitCommit = "unknown"

	// GitModified is "true" when the binary was built from a working tree
	// with uncommitted changes, "false" when it was clean, "" when unknown.
	GitModified = ""

	// CommitDate is the commit time of GitCommit, or "unknown".
	CommitDate = "unknown"

	// GitTag is the git tag if on a tag
	GitTag = ""

	// BuildDate is when the binary was built, if the build recorded it.
	BuildDate = "unknown"

	// BuildNumber is auto-incremented build number
	BuildNumber = "0"

	// GoVersion is the Go version used to build
	GoVersion = runtime.Version()

	// Platform is the target platform
	Platform = fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH)
)

func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		fillFromBuildInfo(info.Settings)
	}
}

// fillFromBuildInfo copies the vcs.* build settings into the variables that
// -ldflags left unset. `go build` records them only in the main checkout of
// a repository; builds from a git worktree or a source archive carry none,
// which is why the Makefile also passes the commit explicitly.
func fillFromBuildInfo(settings []debug.BuildSetting) {
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			if GitCommit == "unknown" && s.Value != "" {
				GitCommit = s.Value
			}
		case "vcs.time":
			if CommitDate == "unknown" && s.Value != "" {
				CommitDate = s.Value
			}
		case "vcs.modified":
			if GitModified == "" {
				GitModified = s.Value
			}
		}
	}
}

func shortCommit() string {
	if len(GitCommit) >= 9 {
		return GitCommit[:9]
	}
	return GitCommit
}

// GetVersion returns the full version string
func GetVersion() string {
	v := Version
	if v == "dev" {
		// Development version - use git info
		if GitTag != "" {
			v = GitTag
		} else if GitCommit != "unknown" && len(GitCommit) >= 7 {
			v = "dev-" + shortCommit()
			if GitModified == "true" {
				v += "-modified"
			}
		}
	}

	// Add build number if not zero
	if BuildNumber != "0" {
		return fmt.Sprintf("%s+%s", v, BuildNumber)
	}

	return v
}

// GetFullVersion returns detailed version information
func GetFullVersion() string {
	commit := GitCommit
	switch GitModified {
	case "true":
		commit += " (built with uncommitted changes)"
	case "":
		if GitCommit != "unknown" {
			commit += " (uncommitted changes: unknown)"
		}
	}
	return fmt.Sprintf(`MinZ Compiler %s
Build:     #%s
Commit:    %s
Committed: %s
Built:     %s
Go:        %s
Platform:  %s`,
		GetVersion(),
		BuildNumber,
		commit,
		CommitDate,
		BuildDate,
		GoVersion,
		Platform)
}

// GetBuildInfo returns a single-line build info string
func GetBuildInfo() string {
	return fmt.Sprintf("MinZ %s (%s, built %s)", GetVersion(), shortCommit(), BuildDate)
}
