package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"code.octet-stream.net/broadcaster/internal/protocol"
	"golang.org/x/net/websocket"
)

// statusRecorder collects the StatusMessages the global status collector
// sends over a websocket attached to it.
type statusRecorder struct {
	mu       sync.Mutex
	messages []protocol.StatusMessage
}

func recordStatuses(t *testing.T) *statusRecorder {
	t.Helper()
	rec := &statusRecorder{}
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		buf := make([]byte, 64*1024)
		for {
			n, err := ws.Read(buf)
			if err != nil {
				return
			}
			var msg protocol.StatusMessage
			if err := json.Unmarshal(buf[:n], &msg); err == nil {
				rec.mu.Lock()
				rec.messages = append(rec.messages, msg)
				rec.mu.Unlock()
			}
		}
	}))
	t.Cleanup(srv.Close)
	ws, err := websocket.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), "", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	statusCollector.Websocket <- ws
	return rec
}

func (r *statusRecorder) all() []protocol.StatusMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]protocol.StatusMessage(nil), r.messages...)
}

func (r *statusRecorder) waitFor(t *testing.T, what string, pred func(protocol.StatusMessage) bool) protocol.StatusMessage {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, m := range r.all() {
			if pred(m) {
				return m
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; got messages: %+v", what, r.all())
	return protocol.StatusMessage{}
}

func TestErrorStatusRoundTrip(t *testing.T) {
	rec := recordStatuses(t)
	statusCollector.PlaylistEntryError <- PlaylistEntryErrorStatus{
		Playlist: "Sunday Broadcast",
		Filename: "intro.wav",
		Error:    "could not open file: no such file",
	}
	msg := rec.waitFor(t, "error status", func(m protocol.StatusMessage) bool {
		return m.Status == protocol.StatusError
	})
	if msg.Error != "could not open file: no such file" {
		t.Errorf("Error = %q", msg.Error)
	}
	if msg.Filename != "intro.wav" || msg.Playlist != "Sunday Broadcast" {
		t.Errorf("Filename/Playlist = %q/%q", msg.Filename, msg.Playlist)
	}

	// A subsequent status must clear the error description.
	statusCollector.PlaylistBeginPlayback <- BeginPlaybackStatus{Playlist: "p", Filename: "g.wav"}
	msg = rec.waitFor(t, "playing status", func(m protocol.StatusMessage) bool {
		return m.Status == protocol.StatusPlaying && m.Filename == "g.wav"
	})
	if msg.Error != "" {
		t.Errorf("Error not cleared on playing status: %q", msg.Error)
	}
}

// runPlaylist runs playPlaylist synchronously with a single-entry playlist
// and waits for it to finish.
func runPlaylist(t *testing.T, entries ...protocol.EntrySpec) {
	t.Helper()
	finished := make(chan error, 1)
	playPlaylist(protocol.PlaylistSpec{Id: 1, Name: "Test Playlist", Entries: entries}, finished, make(chan bool))
	if err := <-finished; err != nil {
		t.Fatalf("playPlaylist: %v", err)
	}
}

func TestPlayPlaylistMissingFileReportsErrorNotPlaying(t *testing.T) {
	setCachePath(t, t.TempDir()) // empty cache: the entry file does not exist
	rec := recordStatuses(t)

	runPlaylist(t, protocol.EntrySpec{Filename: "missing.wav", DelaySeconds: 0, IsRelative: true})

	msg := rec.waitFor(t, "error status for missing.wav", func(m protocol.StatusMessage) bool {
		return m.Status == protocol.StatusError && m.Filename == "missing.wav"
	})
	if msg.Error == "" {
		t.Error("error status has no description")
	}
	for _, m := range rec.all() {
		if m.Status == protocol.StatusPlaying && m.Filename == "missing.wav" {
			t.Error("playing status was announced for a file that never opened")
		}
	}
}

func TestPlayPlaylistUnrecognisedExtensionDoesNotPanic(t *testing.T) {
	// Before the fix this panicked: the branch logged "moving on" but fell
	// through with a nil streamer into defer streamer.Close().
	dir := t.TempDir()
	writeFile(t, dir, "bad.ogg", []byte("not real audio"))
	setCachePath(t, dir)
	rec := recordStatuses(t)

	runPlaylist(t, protocol.EntrySpec{Filename: "bad.ogg", DelaySeconds: 0, IsRelative: true})

	msg := rec.waitFor(t, "error status for bad.ogg", func(m protocol.StatusMessage) bool {
		return m.Status == protocol.StatusError && m.Filename == "bad.ogg"
	})
	if !strings.Contains(msg.Error, "unrecognised") {
		t.Errorf("Error = %q, want unrecognised extension", msg.Error)
	}
}

func TestPlayPlaylistDecodeErrorDoesNotLeakFDs(t *testing.T) {
	dir := t.TempDir()
	entries := make([]protocol.EntrySpec, 0)
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("bad%d.wav", i)
		writeFile(t, dir, name, []byte("this is not a wav file"))
		entries = append(entries, protocol.EntrySpec{Filename: name, DelaySeconds: 0, IsRelative: true})
	}
	setCachePath(t, dir)
	rec := recordStatuses(t)

	before := countOpenFDs(t)
	runPlaylist(t, entries...)
	after := countOpenFDs(t)
	if after > before {
		t.Errorf("open fds grew from %d to %d; decode failures leak descriptors", before, after)
	}

	rec.waitFor(t, "error status for bad4.wav", func(m protocol.StatusMessage) bool {
		return m.Status == protocol.StatusError && m.Filename == "bad4.wav"
	})
	errCount := 0
	for _, m := range rec.all() {
		if m.Status == protocol.StatusError {
			errCount++
		}
		if m.Status == protocol.StatusPlaying {
			t.Errorf("playing status announced for undecodable file %q", m.Filename)
		}
	}
	if errCount < len(entries) {
		t.Errorf("got %d error statuses, want at least %d", errCount, len(entries))
	}
}

func TestPlayPlaylistWarnsWhenFilesOutOfSync(t *testing.T) {
	setCachePath(t, t.TempDir())

	var buf bytes.Buffer
	oldOutput := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(oldOutput)

	filesInSync.Store(false)
	runPlaylist(t, protocol.EntrySpec{Filename: "missing.wav", DelaySeconds: 0, IsRelative: true})
	if !strings.Contains(buf.String(), "WARNING: starting playlist") {
		t.Error("no out-of-sync warning logged when starting a playlist with files out of sync")
	}

	buf.Reset()
	filesInSync.Store(true)
	runPlaylist(t, protocol.EntrySpec{Filename: "missing.wav", DelaySeconds: 0, IsRelative: true})
	if strings.Contains(buf.String(), "WARNING: starting playlist") {
		t.Error("out-of-sync warning logged even though files are in sync")
	}
}
