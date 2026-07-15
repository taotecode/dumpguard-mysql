package version

import "testing"

func TestInfo(t *testing.T) {
	got := Info("v0.1.0", "abc123", "2026-07-15T00:00:00Z")

	if got.Version != "v0.1.0" {
		t.Fatalf("Version = %q, want %q", got.Version, "v0.1.0")
	}
	if got.Commit != "abc123" {
		t.Fatalf("Commit = %q, want %q", got.Commit, "abc123")
	}
	if got.BuildDate != "2026-07-15T00:00:00Z" {
		t.Fatalf("BuildDate = %q, want %q", got.BuildDate, "2026-07-15T00:00:00Z")
	}
}
