package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// TestMain feeds the global status collector its one-time config so that
// tests exercising FilesMachine refreshes and playPlaylist statuses do not
// block on the unbuffered status channels. runStatusCollector receives a
// config exactly once at startup, so this must happen a single time for the
// whole test binary.
func TestMain(m *testing.M) {
	statusCollector.Config <- config
	os.Exit(m.Run())
}

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeFile(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), content, 0644); err != nil {
		t.Fatal(err)
	}
}

func setServerURL(t *testing.T, url string) {
	t.Helper()
	old := config.ServerURL
	config.ServerURL = url
	t.Cleanup(func() { config.ServerURL = old })
}

func setCachePath(t *testing.T, path string) {
	t.Helper()
	old := config.CachePath
	config.CachePath = path
	t.Cleanup(func() { config.CachePath = old })
}

// countOpenFDs returns the number of open file descriptors of the test
// process. It skips the calling test on platforms without /proc.
func countOpenFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("requires /proc/self/fd")
	}
	return len(entries)
}
