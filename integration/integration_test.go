package integration

import (
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	_ "modernc.org/sqlite"
)

var (
	serverBin string
	radioBin  string
)

// TestMain builds the real server and radio binaries once for the whole
// test run. Both are exercised as subprocesses so the tests cover the
// actual production wiring (config files, main() setup, routes).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "broadcaster-integration")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer os.RemoveAll(dir)

	serverBin = filepath.Join(dir, "broadcaster-server")
	radioBin = filepath.Join(dir, "broadcaster-radio")
	for _, pkg := range []struct{ path, out string }{
		{"code.octet-stream.net/broadcaster/server", serverBin},
		{"code.octet-stream.net/broadcaster/radio", radioBin},
	} {
		cmd := exec.Command("go", "build", "-o", pkg.out, pkg.path)
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "building %s failed (the radio needs ALSA dev headers): %v\n%s\n", pkg.path, err, out)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

// syncBuffer collects subprocess output from concurrent copy goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type fixture struct {
	t        *testing.T
	dir      string
	port     int
	baseURL  string
	audioDir string
	cacheDir string
	db       *sql.DB

	radioConfigPath string
	dbPath          string

	serverCmd  *exec.Cmd
	serverLog  *syncBuffer
	radioCmd   *exec.Cmd
	radioLog   *syncBuffer
	radioDone  chan struct{}
	serverDone chan struct{}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatal(err)
	}
}

// newFixture prepares a temporary directory with server and radio config
// files. The server is not started yet: tests must populate the audio
// directory first, because the server snapshots it at startup and only
// refreshes its file list on upload/delete.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		t:          t,
		dir:        t.TempDir(),
		port:       freePort(t),
		serverLog:  &syncBuffer{},
		radioLog:   &syncBuffer{},
		serverDone: make(chan struct{}),
		radioDone:  make(chan struct{}),
	}
	f.baseURL = fmt.Sprintf("http://127.0.0.1:%d", f.port)
	f.audioDir = filepath.Join(f.dir, "audio")
	f.cacheDir = filepath.Join(f.dir, "cache")
	if err := os.MkdirAll(f.audioDir, 0755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(f.dir, "test.db")
	serverConfig := filepath.Join(f.dir, "server.toml")
	writeFile(t, serverConfig, []byte(fmt.Sprintf(
		"SqliteDB = %q\nAudioFilesPath = %q\nBindAddress = \"127.0.0.1\"\nPort = %d\n",
		dbPath, f.audioDir, f.port)))
	radioConfig := filepath.Join(f.dir, "radio.toml")
	// Note the trailing slash on ServerURL: the radio must normalise it
	// rather than building double-slash request paths.
	writeFile(t, radioConfig, []byte(fmt.Sprintf(
		"ServerURL = %q\nToken = \"tok123\"\nCachePath = %q\nTimeZone = \"UTC\"\n",
		f.baseURL+"/", f.cacheDir)))
	f.radioConfigPath = radioConfig
	f.dbPath = dbPath
	return f
}

// startServer starts the real server binary and waits for it to serve
// requests, then opens the database for seeding.
func (f *fixture) startServer() {
	f.t.Helper()
	f.serverCmd = exec.Command(serverBin, "-c", filepath.Join(f.dir, "server.toml"))
	f.serverCmd.Stdout = f.serverLog
	f.serverCmd.Stderr = f.serverLog
	if err := f.serverCmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	go func() { f.serverCmd.Wait(); close(f.serverDone) }()
	f.t.Cleanup(func() { f.serverCmd.Process.Kill() })

	f.waitFor("server to serve requests", 15*time.Second, func() bool {
		resp, err := http.Get(f.baseURL + "/file-downloads/")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	// The server creates the schema before serving, so the database is
	// ready to seed now. WAL mode allows this concurrent writer.
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		f.t.Fatal(err)
	}
	f.db = db
	f.t.Cleanup(func() { db.Close() })
}

// startRadio starts the real radio binary against this fixture's server
// and waits for it to come online. On machines without an ALSA device
// the radio cannot initialize audio and the test is skipped.
func (f *fixture) startRadio() {
	f.t.Helper()
	f.radioCmd = exec.Command(radioBin, "-c", f.radioConfigPath)
	f.radioCmd.Stdout = f.radioLog
	f.radioCmd.Stderr = f.radioLog
	if err := f.radioCmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	go func() { f.radioCmd.Wait(); close(f.radioDone) }()
	f.t.Cleanup(func() { f.radioCmd.Process.Kill() })

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		log := f.radioLog.String()
		if strings.Contains(log, "Audio output configured") {
			return
		}
		if strings.Contains(log, "Unable to initialize audio speaker") {
			f.t.Skip("radio binary cannot initialize an audio device on this machine")
		}
		select {
		case <-f.radioDone:
			f.t.Fatalf("radio exited during startup:\n%s", log)
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.t.Fatalf("radio did not start:\n%s", f.radioLog.String())
}

func (f *fixture) waitFor(what string, timeout time.Duration, cond func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.t.Fatalf("timed out waiting for %s\n--- server log ---\n%s\n--- radio log ---\n%s",
		what, f.serverLog.String(), f.radioLog.String())
}

func (f *fixture) waitForServerLog(substr string) {
	f.t.Helper()
	f.waitFor(fmt.Sprintf("server log to contain %q", substr), 15*time.Second, func() bool {
		return strings.Contains(f.serverLog.String(), substr)
	})
}

func (f *fixture) waitForRadioLog(substr string) {
	f.t.Helper()
	f.waitFor(fmt.Sprintf("radio log to contain %q", substr), 15*time.Second, func() bool {
		return strings.Contains(f.radioLog.String(), substr)
	})
}

// seedRadio inserts a radio with the token used by the radio config and
// returns its database ID.
func (f *fixture) seedRadio() int {
	f.t.Helper()
	if _, err := f.db.Exec("INSERT INTO radios (name, token) VALUES ('TestRadio', 'tok123')"); err != nil {
		f.t.Fatal(err)
	}
	var id int
	if err := f.db.QueryRow("SELECT id FROM radios WHERE token = 'tok123'").Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// seedWebSession inserts an admin user and a valid session token for
// talking to the authenticated web endpoints.
func (f *fixture) seedWebSession() {
	f.t.Helper()
	if _, err := f.db.Exec("INSERT INTO users (username, password_hash, is_admin) VALUES ('admin', 'x', 1)"); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO sessions (token, username, created, expiry) VALUES ('sess123', 'admin', CURRENT_TIMESTAMP, datetime('now', '+1 hour'))"); err != nil {
		f.t.Fatal(err)
	}
}

// fetchStatusPage connects to the server's web websocket as the seeded
// user and returns the rendered status HTML.
func (f *fixture) fetchStatusPage() string {
	f.t.Helper()
	ws, err := websocket.Dial(fmt.Sprintf("ws://127.0.0.1:%d/web-ws", f.port), "", f.baseURL)
	if err != nil {
		f.t.Fatal(err)
	}
	defer ws.Close()
	ws.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := ws.Write([]byte("sess123")); err != nil {
		f.t.Fatal(err)
	}
	buf := make([]byte, 256*1024)
	n, err := ws.Read(buf)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(buf[:n])
}

func (f *fixture) assertCacheFile(name string, want []byte) {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.cacheDir, name))
	if err != nil {
		f.t.Errorf("file %q not in radio cache: %v", name, err)
		return
	}
	if string(data) != string(want) {
		f.t.Errorf("cache file %q content = %q, want %q", name, data, want)
	}
}

func TestFileSyncEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in -short mode")
	}
	f := newFixture(t)

	// One filename with a space and one with a literal percent: both must
	// survive the spec push and the download URL escaping end-to-end.
	// Files must exist before the server starts: it snapshots the audio
	// directory at startup.
	contentA := []byte("integration audio A")
	contentB := []byte("integration audio B")
	writeFile(t, filepath.Join(f.audioDir, "test file.wav"), contentA)
	writeFile(t, filepath.Join(f.audioDir, "100%.wav"), contentB)

	f.startServer()
	f.seedRadio()
	f.startRadio()

	// The trailing slash in the radio's config file must be normalised
	// away rather than producing "//radio-ws".
	f.waitForRadioLog("Normalising ServerURL")
	f.waitForRadioLog("Establishing websocket connection to: ws://127.0.0.1:" + fmt.Sprint(f.port) + "/radio-ws")

	// The full sync chain: spec push over websocket, download over HTTP
	// with escaping, hash verification, cache population.
	f.waitForRadioLog("All files are in sync with server")
	f.assertCacheFile("test file.wav", contentA)
	f.assertCacheFile("100%.wav", contentB)

	// The server saw the radio authenticate.
	f.waitForServerLog("Radio authenticated: TestRadio")

	// Close the loop through the status page: the radio's in-sync status
	// must have been received, merged and rendered for web users.
	f.seedWebSession()
	inSync := regexp.MustCompile(`(?s)Files In Sync.{0,120}?Yes`)
	f.waitFor("status page to show the radio in sync", 15*time.Second, func() bool {
		html := f.fetchStatusPage()
		return strings.Contains(html, "TestRadio") && inSync.MatchString(html)
	})
}

func TestPlaylistPushAndStopCommand(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in -short mode")
	}
	f := newFixture(t)
	writeFile(t, filepath.Join(f.audioDir, "song.wav"), []byte("integration audio"))
	f.startServer()

	radioID := f.seedRadio()

	// An enabled playlist starting in one hour, referencing song.wav.
	// The radio must receive and schedule it without playing anything
	// (the start time is in the future, so no audio hardware is used).
	start := time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05")
	res, err := f.db.Exec("INSERT INTO playlists (enabled, name, start_time) VALUES (1, 'Integration Show', ?)", start)
	if err != nil {
		t.Fatal(err)
	}
	playlistID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("INSERT INTO playlist_entries (playlist_id, position, filename, delay_seconds, is_relative) VALUES (?, 0, 'song.wav', 0, 1)", playlistID); err != nil {
		t.Fatal(err)
	}

	f.startRadio()
	f.waitForServerLog("Radio authenticated: TestRadio")

	// The playlist spec was pushed and scheduled by the radio.
	f.waitForRadioLog("Next playlist will be id")

	// The stop command flows from an authenticated web user through the
	// server's command router to the connected radio.
	f.seedWebSession()
	req, err := http.NewRequest("POST", f.baseURL+"/stop", strings.NewReader(fmt.Sprintf("radioId=%d", radioID)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "broadcast_session", Value: "sess123"})
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("POST /stop status = %d, want 302", resp.StatusCode)
	}

	f.waitForRadioLog("Received stop transmission message from server")
}
