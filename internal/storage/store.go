package storage

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/vbasql/vm-relay/internal/app"
)

// DiskStore stores WAV copies as files under Dir. It implements app.AudioStore.
type DiskStore struct {
	dir string
	log *slog.Logger
}

// NewDiskStore creates the audio directory if needed and returns the store.
func NewDiskStore(dir string, log *slog.Logger) (*DiskStore, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("storage: create audio dir %s: %w", dir, err)
	}
	return &DiskStore{dir: dir, log: log}, nil
}

const audioExt = ".wav"

// filename encodes an external_id to a filesystem-safe, reversible name.
func (s *DiskStore) filename(id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(id)) + audioExt
}

func (s *DiskStore) path(id string) string { return filepath.Join(s.dir, s.filename(id)) }

// decodeID recovers the external_id from a filename, or false if it is not ours.
func decodeID(name string) (string, bool) {
	base, ok := trimExt(name)
	if !ok {
		return "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(base)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func trimExt(name string) (string, bool) {
	if len(name) <= len(audioExt) || filepath.Ext(name) != audioExt {
		return "", false
	}
	return name[:len(name)-len(audioExt)], true
}

// Save writes the WAV atomically (temp file then rename) so a crash never leaves
// a half-written copy that would fail to play or send.
func (s *DiskStore) Save(id string, wav []byte) error {
	final := s.path(id)
	tmp, err := os.CreateTemp(s.dir, "tmp-*"+audioExt)
	if err != nil {
		return fmt.Errorf("storage.Save: temp file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(wav); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("storage.Save: write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("storage.Save: close: %w", err)
	}
	if err := os.Rename(tmpName, final); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("storage.Save: rename: %w", err)
	}
	return nil
}

// Load returns the stored WAV bytes.
func (s *DiskStore) Load(id string) ([]byte, error) {
	b, err := os.ReadFile(s.path(id))
	if err != nil {
		return nil, fmt.Errorf("storage.Load %s: %w", id, err)
	}
	return b, nil
}

// Exists reports whether a copy is present.
func (s *DiskStore) Exists(id string) (bool, error) {
	_, err := os.Stat(s.path(id))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("storage.Exists %s: %w", id, err)
}

// Delete removes a copy. Deleting a missing copy is not an error (idempotent).
func (s *DiskStore) Delete(id string) error {
	if err := os.Remove(s.path(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("storage.Delete %s: %w", id, err)
	}
	return nil
}

// List returns every stored copy with its size and modification time.
func (s *DiskStore) List() ([]app.StoredAudio, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("storage.List: read dir: %w", err)
	}
	var out []app.StoredAudio
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id, ok := decodeID(e.Name())
		if !ok {
			continue // not one of ours (e.g. a stray temp file)
		}
		info, err := e.Info()
		if err != nil {
			// A file vanished between listing and stat; skip it rather than fail
			// the whole cleanup.
			s.log.Warn("stat audio copy failed", "file", e.Name(), "err", err.Error())
			continue
		}
		out = append(out, app.StoredAudio{ID: id, Bytes: info.Size(), ModTime: info.ModTime()})
	}
	return out, nil
}

// FolderBytes totals the size of all copies.
func (s *DiskStore) FolderBytes() (int64, error) {
	list, err := s.List()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, a := range list {
		total += a.Bytes
	}
	return total, nil
}
