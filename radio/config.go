package main

import (
	"errors"
	"log"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

type RadioConfig struct {
	GpioDevice              string
	PTTPin                  int
	COSPin                  int
	ServerURL               string
	Token                   string
	CachePath               string
	TimeZone                string
	AudioBufferMilliseconds int
}

func NewRadioConfig() RadioConfig {
	return RadioConfig{
		GpioDevice:              "gpiochip0",
		PTTPin:                  -1,
		COSPin:                  -1,
		ServerURL:               "",
		Token:                   "",
		CachePath:               "",
		TimeZone:                "Local",
		AudioBufferMilliseconds: 500,
	}
}

func (c *RadioConfig) LoadFromFile(path string) {
	_, err := toml.DecodeFile(path, &c)
	if err != nil {
		log.Fatal("could not read config file for reading at path:", path, err)
	}
	err = c.Validate()
	if err != nil {
		log.Fatal(err)
	}
	c.ApplyDefaults()
}

func (c *RadioConfig) Validate() error {
	if c.ServerURL == "" {
		return errors.New("ServerURL must be provided in the configuration")
	}
	if c.Token == "" {
		return errors.New("token must be provided in the configuration")
	}
	return nil
}

func (c *RadioConfig) ApplyDefaults() {
	// Normalise ServerURL so a trailing slash doesn't produce double-slash
	// request paths ("//radio-ws", "//file-downloads/...") in WebsocketURL()
	// and DownloadSingle(). Go's ServeMux answers such paths with a 301
	// redirect, which websocket clients never follow, so through a proxy
	// that doesn't collapse slashes the radio cannot connect at all.
	if strings.HasSuffix(c.ServerURL, "/") {
		trimmed := strings.TrimRight(c.ServerURL, "/")
		// Guard against degenerating "http://" into "http:"
		if trimmed != "" && !strings.HasSuffix(trimmed, ":") {
			log.Println("Normalising ServerURL", c.ServerURL, "->", trimmed)
			c.ServerURL = trimmed
		}
	}
	if c.CachePath == "" {
		dir, err := os.MkdirTemp("", "broadcast")
		if err != nil {
			log.Fatal(err)
		}
		c.CachePath = dir
	}
	if c.AudioBufferMilliseconds <= 0 {
		c.AudioBufferMilliseconds = 500
	}
}

func (c *RadioConfig) WebsocketURL() string {
	// Replace the scheme prefix only; strings.Replace with -1 would
	// replace every occurrence of "https://"/"http://" in the address.
	addr := c.ServerURL
	if strings.HasPrefix(addr, "https://") {
		addr = "wss://" + strings.TrimPrefix(addr, "https://")
	} else if strings.HasPrefix(addr, "http://") {
		addr = "ws://" + strings.TrimPrefix(addr, "http://")
	}
	return addr + "/radio-ws"
}
