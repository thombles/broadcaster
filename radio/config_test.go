package main

import "testing"

func TestApplyDefaultsNormalisesTrailingSlash(t *testing.T) {
	c := NewRadioConfig()
	c.ServerURL = "http://example.com:55134/"
	c.CachePath = t.TempDir()
	c.ApplyDefaults()
	if c.ServerURL != "http://example.com:55134" {
		t.Errorf("ServerURL = %q, want trailing slash trimmed", c.ServerURL)
	}
}

func TestApplyDefaultsLeavesServerURLWithoutTrailingSlash(t *testing.T) {
	c := NewRadioConfig()
	c.ServerURL = "http://example.com:55134"
	c.CachePath = t.TempDir()
	c.ApplyDefaults()
	if c.ServerURL != "http://example.com:55134" {
		t.Errorf("ServerURL changed unexpectedly: %q", c.ServerURL)
	}
}

func TestApplyDefaultsDoesNotDegenerateSchemeOnlyURL(t *testing.T) {
	c := NewRadioConfig()
	c.ServerURL = "http://"
	c.CachePath = t.TempDir()
	c.ApplyDefaults()
	if c.ServerURL != "http://" {
		t.Errorf("degenerate ServerURL should be left alone, got %q", c.ServerURL)
	}
}

func TestWebsocketURLScheme(t *testing.T) {
	cases := []struct{ serverURL, want string }{
		{"http://example.com:55134", "ws://example.com:55134/radio-ws"},
		{"https://example.com:55134", "wss://example.com:55134/radio-ws"},
		{"https://example.com/base", "wss://example.com/base/radio-ws"},
	}
	for _, tc := range cases {
		c := NewRadioConfig()
		c.ServerURL = tc.serverURL
		if got := c.WebsocketURL(); got != tc.want {
			t.Errorf("WebsocketURL(%q) = %q, want %q", tc.serverURL, got, tc.want)
		}
	}
}

func TestWebsocketURLReplacesSchemePrefixOnly(t *testing.T) {
	// A scheme string appearing later in the address must not be rewritten.
	c := NewRadioConfig()
	c.ServerURL = "http://example.com/http://nested"
	want := "ws://example.com/http://nested/radio-ws"
	if got := c.WebsocketURL(); got != want {
		t.Errorf("WebsocketURL() = %q, want %q (only the scheme prefix may be replaced)", got, want)
	}
}

func TestTrailingSlashConfigProducesSingleSlashPaths(t *testing.T) {
	// A config written with a trailing slash must not produce "//radio-ws":
	// Go's ServeMux answers such paths with a 301 that websocket clients
	// never follow.
	c := NewRadioConfig()
	c.ServerURL = "http://example.com:55134/"
	c.CachePath = t.TempDir()
	c.ApplyDefaults()
	if got := c.WebsocketURL(); got != "ws://example.com:55134/radio-ws" {
		t.Errorf("WebsocketURL() = %q, want single-slash path", got)
	}
}
