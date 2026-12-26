package storagesweep

import (
	"bytes"
	"encoding/gob"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// realName is an entry named as the go command names one.
var realName = strings.Repeat("0af1", 16) + "-d"

func TestACacheMemoryIsWhatWasSaved(t *testing.T) {
	// Arrange: a real entry, one with a name of no hash, and one used too
	// lately to be whole.
	path := filepath.Join(t.TempDir(), "sweeps", "memory")
	old := now.Add(-day)
	entries := []cacheEntry{
		{subdir: "0a", Name: packName(realName), Bytes: 7, Used: old.UnixNano()},
		{subdir: "0b", Name: packName("odd-a"), Bytes: 3, Used: now.Add(-cacheSettle).UnixNano()},
		{subdir: "0a", Name: packName("young-d"), Bytes: 9, Used: now.Add(-cacheSettle + time.Second).UnixNano()},
	}

	// Act.
	saveErr := saveCacheMemory(path, "/cache", entries, now)
	memory, err := loadCacheMemory(path, "/cache")

	// Assert.
	if saveErr != nil || err != nil || memory.size() != 2 {
		t.Fatalf("save, load = (%v; %v) with %d entries, want the two settled ones", saveErr, err, memory.size())
	}
	if e := memory.of("0a")[packName(realName)]; e.Bytes != 7 || e.Used != old.UnixNano() || e.subdir != "0a" || unpackName(e.Name) != realName || e.fresh {
		t.Fatalf("remembered %+v, want the saved entry", e)
	}
	if e := memory.of("0b")["odd-a"]; e.Bytes != 3 {
		t.Fatalf("remembered %+v, want the saved entry", e)
	}
}

func TestNoCacheMemoryIsNothingKnown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory")
	if err := saveCacheMemory(path, "/cache", []cacheEntry{{subdir: "0a", Name: packName(realName), Used: now.Add(-day).UnixNano()}}, now); err != nil {
		t.Fatal(err)
	}
	otherLayout := filepath.Join(t.TempDir(), "memory")
	var body bytes.Buffer
	if err := gob.NewEncoder(&body).Encode(savedHeader{Version: cacheMemoryVersion + 1, Dir: "/cache", Subdirs: 1}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherLayout, body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, path, dir string }{
		{"none kept", path + "-absent", "/cache"},
		{"another cache's", path, "/other"},
		{"another layout's", otherLayout, "/cache"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			memory, err := loadCacheMemory(tt.path, tt.dir)

			// Assert.
			if err != nil || memory.size() != 0 {
				t.Fatalf("loadCacheMemory = (%v, %v), want nothing known", memory, err)
			}
		})
	}
}

func TestACacheMemoryThatIsNotWholeIsRefused(t *testing.T) {
	whole := filepath.Join(t.TempDir(), "memory")
	if err := saveCacheMemory(whole, "/cache", []cacheEntry{{subdir: "0a", Name: packName(realName), Used: now.Add(-day).UnixNano()}}, now); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(whole)
	if err != nil {
		t.Fatal(err)
	}
	misnamed := filepath.Join(t.TempDir(), "memory")
	if err := saveCacheMemory(misnamed, "/cache", []cacheEntry{{subdir: "0a", Name: packedHash + "short", Used: now.Add(-day).UnixNano()}}, now); err != nil {
		t.Fatal(err)
	}
	badName, err := os.ReadFile(misnamed)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		body []byte
		want string
	}{
		{"no header", []byte("junk"), "has no header"},
		{"cut off", body[:len(body)-3], "ends early"},
		{"a name that does not unpack", badName, "holds a packed name of 6 bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			path := filepath.Join(t.TempDir(), "memory")
			if err := os.WriteFile(path, tt.body, 0o600); err != nil {
				t.Fatal(err)
			}

			// Act.
			memory, err := loadCacheMemory(path, "/cache")

			// Assert.
			if memory != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("loadCacheMemory = (%v, %v), want a refusal saying it %s", memory, err, tt.want)
			}
		})
	}
}

func TestAPackedNameUnpacksToItself(t *testing.T) {
	for _, tt := range []struct {
		name, entry string
		length      int
	}{
		{"a real entry's is halved", realName, packedLength},
		{"any other is kept", "h1-a", 4},
		{"one in capitals is kept", strings.ToUpper(realName[:64]) + "-d", 66},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			packed := packName(tt.entry)

			// Assert.
			if len(packed) != tt.length || unpackName(packed) != tt.entry {
				t.Fatalf("packed to %d bytes and back to %q, want %d and %q", len(packed), unpackName(packed), tt.length, tt.entry)
			}
		})
	}
}

func TestTheCacheMemoryNeverPutsAVanishedStateRootBack(t *testing.T) {
	// Arrange: a state root that is gone.
	root := filepath.Join(t.TempDir(), "root")

	// Act.
	err := saveCacheMemory(filepath.Join(root, "sweeps", "memory"), "/cache", nil, time.Unix(0, 0))

	// Assert.
	if _, statErr := os.Stat(root); !errors.Is(err, fs.ErrNotExist) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("err = %v and the root %v, want a not-exist error and no root", err, statErr)
	}
}
