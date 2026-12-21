package protocol

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParseMessageRoundTrip(t *testing.T) {
	messages := []interface{}{
		AuthenticateMessage{T: AuthenticateType, Token: "tok123"},
		FilesMessage{T: FilesType, Files: []FileSpec{
			{Name: "intro.wav", Hash: "abc123"},
			{Name: "test file.wav", Hash: "def456"},
		}},
		PlaylistsMessage{T: PlaylistsType, Playlists: []PlaylistSpec{
			{
				Id:        7,
				Name:      "Sunday Broadcast",
				StartTime: "2026-12-21T10:00:00",
				Entries: []EntrySpec{
					{Filename: "intro.wav", DelaySeconds: 0, IsRelative: true},
					{Filename: "outro.mp3", DelaySeconds: 30, IsRelative: false},
				},
			},
		}},
		StatusMessage{
			T:                        StatusType,
			Status:                   StatusError,
			Filename:                 "intro.wav",
			Playlist:                 "Sunday Broadcast",
			DelaySecondsRemaining:    0,
			PlaybackSecondsElapsed:   42,
			WaitingForChannelSeconds: 3,
			PTT:                      true,
			COS:                      false,
			FilesInSync:              false,
			Error:                    "could not open file: no such file",
			LocalTime:                "Mon 21 Dec 2026 10:00:00",
			TimeZone:                 "UTC",
		},
		StopMessage{T: StopType},
	}

	for _, want := range messages {
		data, err := json.Marshal(want)
		if err != nil {
			t.Fatalf("marshal %T: %v", want, err)
		}
		typeName, got, err := ParseMessage(data)
		if err != nil {
			t.Fatalf("ParseMessage(%T): %v", want, err)
		}
		if typeName == "" {
			t.Errorf("ParseMessage(%T): empty type name", want)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("round trip %T:\n got %+v\nwant %+v", want, got, want)
		}
		if reflect.TypeOf(got) != reflect.TypeOf(want) {
			t.Errorf("round trip %T: got type %T", want, got)
		}
	}
}

func TestParseMessageTypeNames(t *testing.T) {
	cases := []struct {
		msg      interface{}
		wantType string
	}{
		{AuthenticateMessage{T: AuthenticateType, Token: "x"}, AuthenticateType},
		{FilesMessage{T: FilesType}, FilesType},
		{PlaylistsMessage{T: PlaylistsType}, PlaylistsType},
		{StatusMessage{T: StatusType}, StatusType},
		{StopMessage{T: StopType}, StopType},
	}
	for _, tc := range cases {
		data, err := json.Marshal(tc.msg)
		if err != nil {
			t.Fatal(err)
		}
		gotType, _, err := ParseMessage(data)
		if err != nil {
			t.Fatalf("ParseMessage(%s): %v", tc.wantType, err)
		}
		if gotType != tc.wantType {
			t.Errorf("ParseMessage type = %q, want %q", gotType, tc.wantType)
		}
	}
}

func TestParseMessageUnknownType(t *testing.T) {
	if _, _, err := ParseMessage([]byte(`{"T":"bogus"}`)); err == nil {
		t.Error("expected an error for an unknown message type")
	}
}

func TestParseMessageMissingType(t *testing.T) {
	if _, _, err := ParseMessage([]byte(`{}`)); err == nil {
		t.Error("expected an error for a message with no type")
	}
}

func TestParseMessageMalformedJSON(t *testing.T) {
	if _, _, err := ParseMessage([]byte(`{"T":`)); err == nil {
		t.Error("expected an error for malformed JSON")
	}
}
