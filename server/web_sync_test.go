package main

import (
	"strings"
	"testing"
	"time"

	"code.octet-stream.net/broadcaster/internal/protocol"
)

func mergeTestRadioStatus(t *testing.T, msg protocol.StatusMessage) {
	t.Helper()
	setupServerGlobals(t)
	InitServerStatus()
	db.CreateRadio(Radio{Name: "TestRadio", Token: "tok"})
	radios := db.GetRadios()
	if len(radios) != 1 {
		t.Fatalf("got %d radios, want 1", len(radios))
	}
	status.MergeStatus(radios[0].Id, msg)
}

func renderStatusHTML(t *testing.T) string {
	t.Helper()
	ws, received := dialWebSocket(t)
	if err := sendRadioStatusToWeb(ws); err != nil {
		t.Fatal(err)
	}
	select {
	case html := <-received:
		return html
	case <-time.After(3 * time.Second):
		t.Fatal("no status HTML received")
		return ""
	}
}

func TestSendRadioStatusToWebRendersErrorAndSyncWarning(t *testing.T) {
	mergeTestRadioStatus(t, protocol.StatusMessage{
		T:           protocol.StatusType,
		Status:      protocol.StatusError,
		Playlist:    "Sunday Broadcast",
		Filename:    "intro.wav",
		Error:       "could not open file: no such file",
		FilesInSync: false,
		LocalTime:   "Mon 1 Jan 2026 10:00:00",
		TimeZone:    "UTC",
	})

	html := renderStatusHTML(t)
	for _, want := range []string{
		"TestRadio",
		"Error: could not open file: no such file",
		"intro.wav",
		"Sunday Broadcast",
		"(files out of sync)",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("status HTML missing %q", want)
		}
	}
}

func TestSendRadioStatusToWebOmitsSyncWarningWhenInSync(t *testing.T) {
	mergeTestRadioStatus(t, protocol.StatusMessage{
		T:                      protocol.StatusType,
		Status:                 protocol.StatusPlaying,
		Playlist:               "Sunday Broadcast",
		Filename:               "song.wav",
		PlaybackSecondsElapsed: 65,
		FilesInSync:            true,
		LocalTime:              "Mon 1 Jan 2026 10:00:00",
		TimeZone:               "UTC",
	})

	html := renderStatusHTML(t)
	if !strings.Contains(html, "Playing: 1:05") {
		t.Errorf("status HTML missing playing time")
	}
	if strings.Contains(html, "(files out of sync)") {
		t.Error("sync warning shown even though files are in sync")
	}
}
