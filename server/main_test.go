package main

import (
	"bytes"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/websocket"
)

// setupServerGlobals initialises the package globals (database, playlists,
// audio files) against temporary directories and returns the audio dir.
func setupServerGlobals(t *testing.T) string {
	t.Helper()
	config.SqliteDB = filepath.Join(t.TempDir(), "test.db")
	InitDatabase()
	t.Cleanup(db.CloseDatabase)
	InitPlaylists()
	audioDir := t.TempDir()
	InitAudioFiles(audioDir)
	return audioDir
}

func writeServerFile(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("audio data"), 0644); err != nil {
		t.Fatal(err)
	}
}

func postForm(target string, form url.Values) *http.Request {
	req := httptest.NewRequest("POST", target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

// dialWebSocket returns a client websocket connected to a test server that
// pushes every received message onto the returned channel.
func dialWebSocket(t *testing.T) (*websocket.Conn, chan string) {
	t.Helper()
	received := make(chan string, 10)
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		buf := make([]byte, 256*1024)
		for {
			n, err := ws.Read(buf)
			if err != nil {
				return
			}
			received <- string(buf[:n])
		}
	}))
	t.Cleanup(srv.Close)
	ws, err := websocket.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), "", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	return ws, received
}

func TestCollapseLeadingSlashes(t *testing.T) {
	var seenPath, seenRawPath string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenRawPath = r.URL.RawPath
		w.WriteHeader(http.StatusOK)
	})
	h := collapseLeadingSlashes(inner)

	cases := []struct{ in, want string }{
		{"//radio-ws", "/radio-ws"},
		{"///radio-ws", "/radio-ws"},
		{"//file-downloads/song.mp3", "/file-downloads/song.mp3"},
		{"/radio-ws", "/radio-ws"},
		{"/file-downloads/", "/file-downloads/"},
		{"/", "/"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.URL.Path = tc.in
		req.URL.RawPath = tc.in // must be cleared when the path is rewritten
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if seenPath != tc.want {
			t.Errorf("input %q: inner handler saw path %q, want %q", tc.in, seenPath, tc.want)
		}
		if rec.Code != http.StatusOK {
			t.Errorf("input %q: got status %d, want 200 (a rewrite, not a redirect)", tc.in, rec.Code)
		}
		if tc.in != tc.want && seenRawPath != "" {
			t.Errorf("input %q: RawPath not cleared: %q", tc.in, seenRawPath)
		}
	}
}

func TestDispositionMiddlewareLogging(t *testing.T) {
	var buf bytes.Buffer
	oldOutput := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(oldOutput)
	oldDebug := debugLogging
	defer func() { debugLogging = oldDebug }()

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := applyDisposition(inner)

	req := httptest.NewRequest("GET", "/file-downloads/my%20file.wav", nil)

	// Debug disabled: nothing is logged (previously every request logged at
	// info level, flooding the journal during download retry storms).
	debugLogging = false
	buf.Reset()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if buf.Len() != 0 {
		t.Errorf("expected no log output with debug disabled, got %q", buf.String())
	}
	if rec.Header().Get("Content-Disposition") != "attachment" {
		t.Error("Content-Disposition header missing for file request")
	}

	// Debug enabled: the method and the ESCAPED path are logged (r.URL.Path
	// is decoded, which made a still-encoded %20 easy to misread).
	debugLogging = true
	buf.Reset()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(buf.String(), "GET") || !strings.Contains(buf.String(), "/file-downloads/my%20file.wav") {
		t.Errorf("expected method and escaped path in log, got %q", buf.String())
	}

	// The directory listing itself gets no Content-Disposition.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/file-downloads/", nil))
	if rec.Header().Get("Content-Disposition") != "" {
		t.Error("unexpected Content-Disposition for the listing path")
	}
}

func TestUploadFileExtensionRestriction(t *testing.T) {
	audioDir := setupServerGlobals(t)

	cases := []struct {
		filename   string
		wantStatus int
	}{
		{"song.wav", http.StatusOK},
		{"song.mp3", http.StatusOK},
		{"SONG.WAV", http.StatusOK}, // the extension check is case-insensitive
		{"song.ogg", http.StatusBadRequest},
		{"song.txt", http.StatusBadRequest},
		{"noextension", http.StatusBadRequest},
	}
	for _, tc := range cases {
		body := &bytes.Buffer{}
		mw := multipart.NewWriter(body)
		part, err := mw.CreateFormFile("file", tc.filename)
		if err != nil {
			t.Fatal(err)
		}
		part.Write([]byte("audio data"))
		mw.Close()
		req := httptest.NewRequest("POST", "/files/upload", body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		uploadFile(rec, req)
		if rec.Code != tc.wantStatus {
			t.Errorf("upload %q: status = %d, want %d", tc.filename, rec.Code, tc.wantStatus)
		}
	}

	for _, name := range []string{"song.ogg", "song.txt", "noextension"} {
		if _, err := os.Stat(filepath.Join(audioDir, name)); !os.IsNotExist(err) {
			t.Errorf("rejected file %q was saved", name)
		}
	}
	for _, name := range []string{"song.wav", "song.mp3", "SONG.WAV"} {
		if _, err := os.Stat(filepath.Join(audioDir, name)); err != nil {
			t.Errorf("accepted file %q not saved: %v", name, err)
		}
	}
}
