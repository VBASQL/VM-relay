package storage

import (
	"io"
	"log/slog"
	"testing"
)

func newTestStore(t *testing.T) *DiskStore {
	t.Helper()
	s, err := NewDiskStore(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewDiskStore: %v", err)
	}
	return s
}

func TestSaveLoadDeleteRoundTrip(t *testing.T) {
	s := newTestStore(t)
	// IDs contain colons, which are invalid in Windows filenames; the store must
	// still store and recover them.
	id := "avaya:hf-main:202:1234:5"
	want := []byte("RIFF....WAVE")

	if err := s.Save(id, want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if ok, _ := s.Exists(id); !ok {
		t.Fatal("Exists = false after Save")
	}
	got, err := s.Load(id)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("Load = %q, want %q", got, want)
	}

	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != id {
		t.Errorf("List did not recover the id: %+v", list)
	}

	if err := s.Delete(id); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if ok, _ := s.Exists(id); ok {
		t.Error("Exists = true after Delete")
	}
	// Deleting again is not an error.
	if err := s.Delete(id); err != nil {
		t.Errorf("second Delete: %v", err)
	}
}

func TestFolderBytes(t *testing.T) {
	s := newTestStore(t)
	_ = s.Save("a:1", make([]byte, 100))
	_ = s.Save("b:2", make([]byte, 50))
	total, err := s.FolderBytes()
	if err != nil {
		t.Fatalf("FolderBytes: %v", err)
	}
	if total != 150 {
		t.Errorf("FolderBytes = %d, want 150", total)
	}
}

func TestDiskFreeBytes(t *testing.T) {
	// Smoke test: the current directory has some free space.
	free, err := NewDisk().FreeBytes(t.TempDir())
	if err != nil {
		t.Fatalf("FreeBytes: %v", err)
	}
	if free <= 0 {
		t.Errorf("free bytes = %d, want > 0", free)
	}
}
