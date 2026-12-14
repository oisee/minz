package version

import (
	"runtime/debug"
	"strings"
	"testing"
)

func saveVars(t *testing.T) {
	t.Helper()
	v, c, m, d, tag, n := Version, GitCommit, GitModified, CommitDate, GitTag, BuildNumber
	t.Cleanup(func() {
		Version, GitCommit, GitModified, CommitDate, GitTag, BuildNumber = v, c, m, d, tag, n
	})
}

func TestFillFromBuildInfo(t *testing.T) {
	saveVars(t)
	Version, GitCommit, GitModified, CommitDate, GitTag, BuildNumber = "dev", "unknown", "", "unknown", "", "0"
	fillFromBuildInfo([]debug.BuildSetting{
		{Key: "vcs", Value: "git"},
		{Key: "vcs.revision", Value: "0123456789abcdef0123456789abcdef01234567"},
		{Key: "vcs.time", Value: "2026-12-14T10:00:00Z"},
		{Key: "vcs.modified", Value: "true"},
	})
	if got, want := GetVersion(), "dev-012345678-modified"; got != want {
		t.Fatalf("GetVersion() = %q, want %q", got, want)
	}
	full := GetFullVersion()
	for _, want := range []string{
		"Commit:    0123456789abcdef0123456789abcdef01234567 (built with uncommitted changes)",
		"Committed: 2026-12-14T10:00:00Z",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("GetFullVersion() lacks %q:\n%s", want, full)
		}
	}
}

func TestLdflagsWinOverBuildInfo(t *testing.T) {
	saveVars(t)
	Version, GitCommit, GitModified, CommitDate, GitTag, BuildNumber = "dev", "aaaaaaaaaaaa", "false", "2026-01-01T00:00:00Z", "", "0"
	fillFromBuildInfo([]debug.BuildSetting{
		{Key: "vcs.revision", Value: "bbbbbbbbbbbb"},
		{Key: "vcs.modified", Value: "true"},
		{Key: "vcs.time", Value: "2026-12-14T10:00:00Z"},
	})
	if got, want := GetVersion(), "dev-aaaaaaaaa"; got != want {
		t.Fatalf("GetVersion() = %q, want %q", got, want)
	}
	if CommitDate != "2026-01-01T00:00:00Z" {
		t.Fatalf("CommitDate overwritten: %q", CommitDate)
	}
}

func TestUnknownStaysDev(t *testing.T) {
	saveVars(t)
	Version, GitCommit, GitModified, CommitDate, GitTag, BuildNumber = "dev", "unknown", "", "unknown", "", "0"
	fillFromBuildInfo(nil)
	if got := GetVersion(); got != "dev" {
		t.Fatalf("GetVersion() = %q, want dev", got)
	}
	if got := GetBuildInfo(); !strings.Contains(got, "(unknown,") {
		t.Fatalf("GetBuildInfo() = %q", got)
	}
	// GetVersion must not rewrite Version (it used to cache into it).
	if Version != "dev" {
		t.Fatalf("Version mutated to %q", Version)
	}
}
