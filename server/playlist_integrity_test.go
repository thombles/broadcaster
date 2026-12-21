package main

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlaylistTemplateRendersMissingFilename(t *testing.T) {
	// A stored filename that no longer exists must render as an explicit
	// "(missing: <name>)" option, not silently fall back to
	// "(no file selected)" (which used to blank the entry on re-save).
	tmpl := template.Must(template.ParseFS(content, "templates/playlist.html"))
	data := EditPlaylistPageData{
		Playlist: Playlist{Id: 1, Name: "Show", Enabled: true, StartTime: "2026-12-21T10:00:00"},
		Entries: []PlaylistEntry{
			{Filename: "gone.wav", DelaySeconds: 5, IsRelative: true},
			{Filename: "exists.wav", DelaySeconds: 0, IsRelative: false},
			{Filename: "", DelaySeconds: 3, IsRelative: true},
		},
		Files: []string{"exists.wav"},
	}
	var buf strings.Builder
	if err := tmpl.Execute(&buf, data); err != nil {
		t.Fatalf("template execute: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, `<option value="gone.wav" selected="selected">(missing: gone.wav)</option>`) {
		t.Error("missing filename not rendered as an explicit selected option")
	}
	if n := strings.Count(out, "(missing:"); n != 1 {
		t.Errorf("expected exactly one (missing:) option, got %d", n)
	}
	if strings.Contains(out, "(missing: exists.wav)") || strings.Contains(out, "(missing: )") {
		t.Error("existing or empty filenames must not render as missing")
	}
}

func TestGetPlaylistsReferencingFile(t *testing.T) {
	setupServerGlobals(t)
	pid := db.CreatePlaylist(Playlist{Enabled: true, Name: "Show", StartTime: "2026-12-21T10:00:00"})
	db.SetEntriesForPlaylist([]PlaylistEntry{
		{Position: 0, Filename: "exists.wav", DelaySeconds: 0, IsRelative: true},
		{Position: 1, Filename: "other.wav", DelaySeconds: 5, IsRelative: true},
	}, pid)
	db.CreatePlaylist(Playlist{Enabled: true, Name: "Unrelated", StartTime: "2026-12-21T11:00:00"})

	refs := db.GetPlaylistsReferencingFile("exists.wav")
	if len(refs) != 1 || refs[0].Name != "Show" {
		t.Errorf("refs = %+v, want only Show", refs)
	}
	if n := len(db.GetPlaylistsReferencingFile("nonexistent.wav")); n != 0 {
		t.Errorf("expected no refs for nonexistent.wav, got %d", n)
	}
}

func TestDeleteFileRefusesReferencedFile(t *testing.T) {
	audioDir := setupServerGlobals(t)
	writeServerFile(t, audioDir, "exists.wav")
	files.Refresh()
	pid := db.CreatePlaylist(Playlist{Enabled: true, Name: "Show", StartTime: "2026-12-21T10:00:00"})
	db.SetEntriesForPlaylist([]PlaylistEntry{{Position: 0, Filename: "exists.wav", DelaySeconds: 0, IsRelative: true}}, pid)

	rec := httptest.NewRecorder()
	deleteFile(rec, postForm("/files/delete", url.Values{"filename": {"exists.wav"}}))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Show") {
		t.Errorf("error should name the referencing playlist, got %q", rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(audioDir, "exists.wav")); err != nil {
		t.Error("referenced file was deleted")
	}
}

func TestDeleteFileDeletesUnreferencedFile(t *testing.T) {
	audioDir := setupServerGlobals(t)
	writeServerFile(t, audioDir, "loose.wav")
	files.Refresh()

	rec := httptest.NewRecorder()
	deleteFile(rec, postForm("/files/delete", url.Values{"filename": {"loose.wav"}}))
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(audioDir, "loose.wav")); !os.IsNotExist(err) {
		t.Error("unreferenced file was not deleted")
	}
}

func submitTestPlaylist(t *testing.T, filename string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{}
	form.Set("playlistId", "0")
	form.Set("playlistStartTime", "2026-12-21T10:00:00")
	form.Set("playlistName", "New")
	form.Add("delaySeconds", "5")
	form.Add("filename", filename)
	form.Add("isRelative", "1")
	rec := httptest.NewRecorder()
	submitPlaylist(rec, postForm("/playlists/submit", form))
	return rec
}

func TestSubmitPlaylistRejectsUnknownFilename(t *testing.T) {
	audioDir := setupServerGlobals(t)
	writeServerFile(t, audioDir, "exists.wav")
	files.Refresh()
	before := len(db.GetPlaylists())

	rec := submitTestPlaylist(t, "ghost.wav")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if n := len(db.GetPlaylists()); n != before {
		t.Errorf("playlist was stored despite the invalid entry (%d -> %d)", before, n)
	}
}

func TestSubmitPlaylistAcceptsExistingFilename(t *testing.T) {
	audioDir := setupServerGlobals(t)
	writeServerFile(t, audioDir, "exists.wav")
	files.Refresh()

	rec := submitTestPlaylist(t, "exists.wav")
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 (body %q)", rec.Code, rec.Body.String())
	}
	playlists := db.GetPlaylists()
	if len(playlists) != 1 {
		t.Fatalf("got %d playlists, want 1", len(playlists))
	}
	entries := db.GetEntriesForPlaylist(playlists[0].Id)
	if len(entries) != 1 || entries[0].Filename != "exists.wav" {
		t.Errorf("entries = %+v, want one entry for exists.wav", entries)
	}
}

func TestSubmitPlaylistAllowsDelayOnlyEntry(t *testing.T) {
	// An entry with no file but a non-zero delay is a legitimate pause and
	// must not be rejected by the filename validation.
	setupServerGlobals(t)

	rec := submitTestPlaylist(t, "")
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 (body %q)", rec.Code, rec.Body.String())
	}
}
