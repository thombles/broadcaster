// Package integration contains end-to-end tests that run the real
// broadcaster-server and broadcaster-radio binaries together as
// subprocesses, exercising the full chain: config file loading,
// websocket authentication, file spec push, HTTP download with URL
// escaping, hash verification, status reporting and the web status
// page.
//
// Running these tests requires the Go toolchain (the binaries are
// built at test time) and, for the radio binary, the ALSA development
// headers - the same requirements as building the radio itself. The
// radio skips playback in these tests (playlists are scheduled in the
// future), but it still initializes its audio device at startup; on
// machines without any ALSA device the tests skip. Tests are also
// skipped in -short mode.
package integration
