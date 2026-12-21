package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDeleteRemovesFile(t *testing.T) {
	audioDir := setupServerGlobals(t)
	writeServerFile(t, audioDir, "song.wav")
	files.Refresh()

	files.Delete("song.wav")
	if _, err := os.Stat(filepath.Join(audioDir, "song.wav")); !os.IsNotExist(err) {
		t.Error("file was not deleted")
	}
}

func TestDeleteStripsPathTraversal(t *testing.T) {
	audioDir := setupServerGlobals(t)
	// A file outside the audio directory must never be deletable through
	// the filename parameter, even with ../ segments.
	outsideDir := filepath.Dir(audioDir)
	outside := filepath.Join(outsideDir, "secret.wav")
	if err := os.WriteFile(outside, []byte("secret"), 0644); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"../secret.wav", "../../secret.wav", "/etc/passwd", "..\\secret.wav"} {
		files.Delete(name)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("file outside the audio directory was deleted via traversal")
	}
}

func TestDeleteDoesNotRemoveAudioDir(t *testing.T) {
	audioDir := setupServerGlobals(t)
	writeServerFile(t, audioDir, "song.wav")

	// These must not remove the audio directory itself.
	for _, name := range []string{".", "", "./"} {
		files.Delete(name)
	}
	if _, err := os.Stat(audioDir); err != nil {
		t.Error("audio directory was removed")
	}
	if _, err := os.Stat(filepath.Join(audioDir, "song.wav")); err != nil {
		t.Error("audio directory contents were removed")
	}
}

func TestWatchForChangesNotifiesOnRefresh(t *testing.T) {
	audioDir := setupServerGlobals(t)
	_, ch := files.WatchForChanges()

	writeServerFile(t, audioDir, "new.wav")
	files.Refresh()

	select {
	case <-ch:
		// notified
	case <-time.After(2 * time.Second):
		t.Error("no change notification after Refresh")
	}

	list, _ := files.WatchForChanges()
	found := false
	for _, f := range list {
		if f.Name == "new.wav" {
			found = true
		}
	}
	if !found {
		t.Error("refreshed file list does not contain new.wav")
	}
}
