package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"

	"code.octet-stream.net/broadcaster/internal/protocol"
)

// filesInSync mirrors the FilesInSync status for goroutines (such as
// playPlaylist) that need to read it without consuming the status channel.
var filesInSync atomic.Bool

type FilesMachine struct {
	specs     []protocol.FileSpec
	cachePath string
	missing   []string
	// mu serialises cache refreshes against in-progress downloads: both
	// touch the cache directory, and a refresh must not delete a file
	// that is currently being downloaded. m.missing is only ever
	// accessed from the filesWorker goroutine and needs no locking.
	mu sync.Mutex
}

func NewFilesMachine(cachePath string) FilesMachine {
	if err := os.MkdirAll(cachePath, 0750); err != nil {
		log.Fatal(err)
	}
	return FilesMachine{
		cachePath: cachePath,
	}
}

func (m *FilesMachine) UpdateSpecs(specs []protocol.FileSpec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.specs = specs
	m.refreshMissing()
}

func (m *FilesMachine) RefreshMissing() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshMissing()
}

// refreshMissing recomputes the missing-file list and prunes the cache.
// Callers must hold m.mu.
func (m *FilesMachine) refreshMissing() {
	// Delete any files in the cache dir who are not in the spec
	entries, err := os.ReadDir(m.cachePath)
	if err != nil {
		log.Fatal(err)
	}
	okay := make([]string, 0)
	for _, file := range entries {
		hash := ""
		for _, spec := range m.specs {
			if file.Name() == spec.Name {
				hash = spec.Hash
				break
			}
		}
		// if we have an extraneous file, delete it
		if hash == "" {
			log.Println("Deleting extraneous cached audio file:", file.Name())
			os.Remove(filepath.Join(m.cachePath, file.Name()))
			continue
		}
		// if the hash isn't right, delete it
		f, err := os.Open(filepath.Join(m.cachePath, file.Name()))
		if err != nil {
			log.Fatal(err)
		}
		hasher := sha256.New()
		io.Copy(hasher, f)
		if hex.EncodeToString(hasher.Sum(nil)) != hash {
			log.Println("Deleting cached audio file with incorrect hash:", file.Name())
			os.Remove(filepath.Join(m.cachePath, file.Name()))
		} else {
			okay = append(okay, file.Name())
		}
	}
	m.missing = nil
	for _, spec := range m.specs {
		missing := true
		for _, file := range okay {
			if spec.Name == file {
				missing = false
			}
		}
		if missing {
			m.missing = append(m.missing, spec.Name)
		}
	}
	if len(m.missing) > 1 {
		log.Println(len(m.missing), "missing files")
	} else if len(m.missing) == 1 {
		log.Println("1 missing file")
	} else {
		log.Println("All files are in sync with server")
	}
	inSync := len(m.missing) == 0
	filesInSync.Store(inSync)
	statusCollector.FilesInSync <- inSync
}

func (m *FilesMachine) IsCacheComplete() bool {
	return len(m.missing) == 0
}

func (m *FilesMachine) NextFile() string {
	next, remainder := m.missing[0], m.missing[1:]
	m.missing = remainder
	return next
}

// expectedHash returns the SHA-256 hash the server expects for filename,
// or "" if filename is not in the current spec. Callers must hold m.mu.
func (m *FilesMachine) expectedHash(filename string) string {
	for _, spec := range m.specs {
		if spec.Name == filename {
			return spec.Hash
		}
	}
	return ""
}

// DownloadSingle downloads filename into the cache. The result is sent on
// downloadResult once the download has finished; the mutex is not held
// while sending so the filesWorker goroutine can never deadlock against
// a refresh it is itself waiting on.
func (m *FilesMachine) DownloadSingle(filename string, downloadResult chan<- error) {
	downloadResult <- m.downloadSingle(filename)
}

func (m *FilesMachine) downloadSingle(filename string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	log.Println("Downloading", filename)
	// Download to a temporary file in the cache directory and rename it
	// into place only on success, so a failed download never leaves a
	// partial or zero-byte file behind. Stale temp files from a crash are
	// pruned by refreshMissing as extraneous files.
	tmp, err := os.CreateTemp(m.cachePath, ".download-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// No-op once the file has been renamed away on success.
	defer os.Remove(tmpName)

	// Build the URL properly so filenames containing spaces, '%', '?',
	// '#' or non-ASCII bytes are percent-encoded rather than misparsed
	// (previously they only survived because the HTTP client happened
	// to re-encode the path when writing the request).
	u, err := url.Parse(config.ServerURL)
	if err != nil {
		tmp.Close()
		return fmt.Errorf("invalid ServerURL %q: %w", config.ServerURL, err)
	}
	u.Path = path.Join(u.Path, "file-downloads", filename)
	u.RawPath = ""
	resp, err := http.Get(u.String())
	if err != nil {
		tmp.Close()
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		tmp.Close()
		return fmt.Errorf("download of %s failed: server returned %s", filename, resp.Status)
	}

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, hasher), resp.Body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	// Verify the content against the spec before accepting it, so a
	// corrupt or wrong response puts the radio on the slow error retry
	// path instead of a tight download-fail-retry loop.
	if expected := m.expectedHash(filename); expected != "" && hex.EncodeToString(hasher.Sum(nil)) != expected {
		return fmt.Errorf("download of %s failed: hash mismatch", filename)
	}

	if err := os.Rename(tmpName, filepath.Join(m.cachePath, filename)); err != nil {
		return err
	}
	log.Println("Downloaded", filename)
	return nil
}
