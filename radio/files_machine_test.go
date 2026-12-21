package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"code.octet-stream.net/broadcaster/internal/protocol"
)

// newTestFilesMachine returns a FilesMachine with the given specs already
// set, bypassing UpdateSpecs so download tests don't depend on the status
// collector.
func newTestFilesMachine(t *testing.T, specs ...protocol.FileSpec) *FilesMachine {
	t.Helper()
	m := NewFilesMachine(t.TempDir())
	m.specs = specs
	return &m
}

func assertNoTempFiles(t *testing.T, m *FilesMachine) {
	t.Helper()
	entries, err := os.ReadDir(m.cachePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".download-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestDownloadSingleSuccess(t *testing.T) {
	content := []byte("fake audio data")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/file-downloads/good.wav" {
			http.NotFound(w, r)
			return
		}
		w.Write(content)
	}))
	defer srv.Close()
	setServerURL(t, srv.URL)

	m := newTestFilesMachine(t, protocol.FileSpec{Name: "good.wav", Hash: hashOf(content)})
	res := make(chan error)
	go m.DownloadSingle("good.wav", res)
	if err := <-res; err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(m.cachePath, "good.wav"))
	if err != nil {
		t.Fatalf("downloaded file missing: %v", err)
	}
	if string(data) != string(content) {
		t.Errorf("content = %q, want %q", data, content)
	}
	assertNoTempFiles(t, m)
}

func TestDownloadSingleHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	setServerURL(t, srv.URL)

	m := newTestFilesMachine(t, protocol.FileSpec{Name: "missing.wav", Hash: hashOf([]byte("x"))})
	res := make(chan error)
	go m.DownloadSingle("missing.wav", res)
	err := <-res
	if err == nil {
		t.Fatal("expected an error for a 404 response")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error should include the status code, got %q", err.Error())
	}
	if _, statErr := os.Stat(filepath.Join(m.cachePath, "missing.wav")); !os.IsNotExist(statErr) {
		t.Error("a file was left behind after a failed download")
	}
	assertNoTempFiles(t, m)
}

func TestDownloadSingleHashMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("wrong content"))
	}))
	defer srv.Close()
	setServerURL(t, srv.URL)

	m := newTestFilesMachine(t, protocol.FileSpec{Name: "bad.wav", Hash: hashOf([]byte("right content"))})
	res := make(chan error)
	go m.DownloadSingle("bad.wav", res)
	err := <-res
	if err == nil {
		t.Fatal("expected a hash mismatch error")
	}
	if !strings.Contains(err.Error(), "hash mismatch") {
		t.Errorf("error = %q, want hash mismatch", err.Error())
	}
	if _, statErr := os.Stat(filepath.Join(m.cachePath, "bad.wav")); !os.IsNotExist(statErr) {
		t.Error("a file was left behind after a hash mismatch")
	}
	assertNoTempFiles(t, m)
}

func TestDownloadSingleNetworkError(t *testing.T) {
	// Nothing listens on this address.
	setServerURL(t, "http://127.0.0.1:1")

	m := newTestFilesMachine(t, protocol.FileSpec{Name: "x.wav", Hash: hashOf([]byte("x"))})
	res := make(chan error)
	go m.DownloadSingle("x.wav", res)
	if err := <-res; err == nil {
		t.Fatal("expected a network error")
	}
	assertNoTempFiles(t, m)
}

func TestDownloadSingleEscapesFilename(t *testing.T) {
	content := []byte("x")
	var gotPath, gotRawURI string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotRawURI = r.RequestURI
		w.Write(content)
	}))
	defer srv.Close()
	// A trailing slash on ServerURL must not produce a double-slash path.
	setServerURL(t, srv.URL+"/")

	for _, name := range []string{"my file.wav", "100%.wav", "a?b#c.wav", "üñïcode.wav", "normal.mp3"} {
		m := newTestFilesMachine(t, protocol.FileSpec{Name: name, Hash: hashOf(content)})
		res := make(chan error)
		go m.DownloadSingle(name, res)
		if err := <-res; err != nil {
			t.Fatalf("%s: unexpected error: %v", name, err)
		}
		if gotPath != "/file-downloads/"+name {
			t.Errorf("%s: server saw decoded path %q", name, gotPath)
		}
		if _, err := os.Stat(filepath.Join(m.cachePath, name)); err != nil {
			t.Errorf("%s: not in cache: %v", name, err)
		}
		assertNoTempFiles(t, m)
	}
	// Spot-check the raw (escaped) request URIs for the tricky names.
	escaped := map[string]string{
		"my file.wav": "/file-downloads/my%20file.wav",
		"100%.wav":    "/file-downloads/100%25.wav",
		"a?b#c.wav":   "/file-downloads/a%3Fb%23c.wav",
	}
	for name, wantURI := range escaped {
		m := newTestFilesMachine(t, protocol.FileSpec{Name: name, Hash: hashOf(content)})
		res := make(chan error)
		go m.DownloadSingle(name, res)
		if err := <-res; err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if gotRawURI != wantURI {
			t.Errorf("%s: raw request URI = %q, want %q", name, gotRawURI, wantURI)
		}
	}
}

func TestRefreshMissingPrunesAndComputesMissing(t *testing.T) {
	dir := t.TempDir()
	good := []byte("good audio")
	writeFile(t, dir, "good.wav", good)
	writeFile(t, dir, "wrong.wav", []byte("wrong audio"))
	writeFile(t, dir, "extraneous.wav", []byte("extra"))

	m := NewFilesMachine(dir)
	m.UpdateSpecs([]protocol.FileSpec{
		{Name: "good.wav", Hash: hashOf(good)},
		{Name: "wrong.wav", Hash: hashOf(good)}, // content does not match
		{Name: "missing.wav", Hash: hashOf(good)},
	})

	if _, err := os.Stat(filepath.Join(dir, "extraneous.wav")); !os.IsNotExist(err) {
		t.Error("extraneous file not pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "wrong.wav")); !os.IsNotExist(err) {
		t.Error("wrong-hash file not pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "good.wav")); err != nil {
		t.Error("good file was pruned")
	}
	// The pruned wrong-hash file is missing too: it must be re-downloaded.
	if len(m.missing) != 2 || m.missing[0] != "wrong.wav" || m.missing[1] != "missing.wav" {
		t.Errorf("missing = %v, want [wrong.wav missing.wav]", m.missing)
	}
	if filesInSync.Load() {
		t.Error("filesInSync should be false with missing files")
	}
	if m.IsCacheComplete() {
		t.Error("IsCacheComplete should be false")
	}
	if next := m.NextFile(); next != "wrong.wav" {
		t.Errorf("NextFile = %q, want wrong.wav", next)
	}
	if next := m.NextFile(); next != "missing.wav" {
		t.Errorf("NextFile = %q, want missing.wav", next)
	}
	if !m.IsCacheComplete() {
		t.Error("IsCacheComplete should be true after popping all missing files")
	}

	m.UpdateSpecs([]protocol.FileSpec{{Name: "good.wav", Hash: hashOf(good)}})
	if !filesInSync.Load() {
		t.Error("filesInSync should be true when the cache matches the spec")
	}
	if len(m.missing) != 0 {
		t.Errorf("missing = %v, want empty", m.missing)
	}
}

func TestRefreshMissingWaitsForInProgressDownload(t *testing.T) {
	// RefreshMissing runs on the filesWorker goroutine while DownloadSingle
	// runs on its own; a refresh must not delete a file mid-download.
	content := []byte("slow content")
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		w.Write(content)
	}))
	defer srv.Close()
	setServerURL(t, srv.URL)

	m := newTestFilesMachine(t, protocol.FileSpec{Name: "slow.wav", Hash: hashOf(content)})
	res := make(chan error)
	go m.DownloadSingle("slow.wav", res)
	<-started

	refreshed := make(chan struct{})
	go func() {
		m.RefreshMissing()
		close(refreshed)
	}()
	select {
	case <-refreshed:
		t.Fatal("RefreshMissing completed while a download was in progress")
	case <-time.After(300 * time.Millisecond):
		// expected: the refresh waits for the download
	}

	close(release)
	if err := <-res; err != nil {
		t.Fatalf("download: %v", err)
	}
	select {
	case <-refreshed:
	case <-time.After(3 * time.Second):
		t.Fatal("RefreshMissing did not complete after the download finished")
	}
	if _, err := os.Stat(filepath.Join(m.cachePath, "slow.wav")); err != nil {
		t.Error("downloaded file missing after refresh")
	}
}
