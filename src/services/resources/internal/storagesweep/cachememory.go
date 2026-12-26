package storagesweep

import (
	"bytes"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zettel/daemon/internal/atomicfile"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/stateroot"
)

// cacheMemoryVersion is the layout of the file below. One of another layout is
// no memory.
const cacheMemoryVersion = 1

// cacheSettle is how long after an entry's last use a trim still reads it
// again: the go command creates an entry and then writes it, so one read as it
// was being written is smaller than it ends up. An entry nothing touched for
// this long before the trim began is whole.
const cacheSettle = 5 * time.Minute

// cacheEntry is one entry of the build cache, small because a trim holds every
// one: 234,000 on 2026-12-24. The exported fields are what is saved.
type cacheEntry struct {
	// Name is its file name, packed (packName).
	Name  string
	Bytes int64
	// Used is its last use as it was last read, in nanoseconds since the epoch.
	Used int64
	// subdir is the subdirectory it lies in.
	subdir string
	// fresh reports that this trim read Bytes and Used from the filesystem;
	// one that is not fresh is remembered from an earlier trim.
	fresh bool
}

// cacheMemory is what the last trim knew of the build cache's entries, by
// subdirectory and name.
//
// WHY A TRIM REMEMBERS. Reading the size and time of every entry is the whole
// cost of a trim: of 176,000 entries on 2026-12-24 it read 230 to 470 MB from
// disk and used 4 to 6 seconds of processor time, and it ran every hour, while
// listing their names read 12 MB and used 0.2 seconds.
//
// WHY IT MAY. An entry's time only moves forward, so a remembered time is never
// later than the true one: an entry a rule keeps by its remembered time is kept
// rightly, and one a rule would delete is read again first (cacheTrim.reread).
// So nothing is ever deleted on what was remembered.
//
// An entry is named by a hash of its content or is a record of one fixed
// length, so once whole (cacheSettle) its size does not change. The exception is
// one a go command left cut short, killed or out of disk, which a later build
// writes whole under the same name: it counts for too little until a rule
// reaches it and reads it again, so the bound deletes too little, never too
// much.
//
// The names always come from a listing of the cache, so an entry that is gone
// is forgotten and one that is new is read.
//
// It is made into a table one subdirectory at a time (of), so a trim never
// holds a table of the whole cache.
type cacheMemory map[string][]cacheEntry

// of is what is remembered of one subdirectory, by packed name.
func (m cacheMemory) of(subdir string) map[string]cacheEntry {
	entries := make(map[string]cacheEntry, len(m[subdir]))
	for _, e := range m[subdir] {
		e.subdir = subdir
		entries[e.Name] = e
	}
	return entries
}

// size is how many entries are remembered.
func (m cacheMemory) size() int {
	n := 0
	for _, entries := range m {
		n += len(entries)
	}
	return n
}

// The file's shape: a header, then one savedSubdir per subdirectory.
type savedHeader struct {
	Version int
	// Dir is the cache the memory is of.
	Dir     string
	Subdirs int
}

type savedSubdir struct {
	Subdir  string
	Entries []cacheEntry
}

// packedHash marks a packed name; no file name starts with the byte.
const packedHash = "\x00"

// packedLength is a packed name's: the mark, the hash's 32 bytes and the kind
// ("-a" or "-d").
const packedLength = 1 + 32 + 2

// packName halves the name of a real entry, 64 hex digits and its kind, by
// keeping the hash's bytes. Any other name is kept as it is.
func packName(name string) string {
	if len(name) == 66 {
		if hash, err := hex.DecodeString(name[:64]); err == nil && hex.EncodeToString(hash) == name[:64] {
			return packedHash + string(hash) + name[64:]
		}
	}
	return name
}

// unpackName is packName undone.
func unpackName(packed string) string {
	hash, isPacked := strings.CutPrefix(packed, packedHash)
	if !isPacked {
		return packed
	}
	return hex.EncodeToString([]byte(hash[:32])) + hash[32:]
}

// loadCacheMemory reads what the last trim of the cache at dir knew. None kept,
// or one of another cache or layout, is nothing known, and every entry is read.
func loadCacheMemory(path, dir string) (cacheMemory, error) {
	body, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the build cache's memory %s: %w", path, err)
	}
	dec := gob.NewDecoder(bytes.NewReader(body))
	var header savedHeader
	if err := dec.Decode(&header); err != nil {
		return nil, fmt.Errorf("the build cache's memory %s has no header: %w", path, err)
	}
	if header.Version != cacheMemoryVersion || header.Dir != dir {
		return nil, nil
	}
	memory := cacheMemory{}
	for range header.Subdirs {
		var saved savedSubdir
		if err := dec.Decode(&saved); err != nil {
			return nil, fmt.Errorf("the build cache's memory %s ends early: %w", path, err)
		}
		for _, e := range saved.Entries {
			if strings.HasPrefix(e.Name, packedHash) && len(e.Name) != packedLength {
				return nil, fmt.Errorf("the build cache's memory %s holds a packed name of %d bytes", path, len(e.Name))
			}
		}
		memory[saved.Subdir] = saved.Entries
	}
	return memory, nil
}

// saveCacheMemory keeps entries, the cache at dir as a trim that BEGAN at began
// left it, for the next trim. An entry used too lately to have been whole when
// it was read is left out, so the next trim reads it again: a trim may run for
// longer than cacheSettle, so its end says nothing of that.
func saveCacheMemory(path, dir string, entries []cacheEntry, began time.Time) error {
	settled := began.Add(-cacheSettle).UnixNano()
	var subdirs []savedSubdir
	at := map[string]int{}
	for _, e := range entries {
		if e.Used > settled {
			continue
		}
		i, found := at[e.subdir]
		if !found {
			i = len(subdirs)
			at[e.subdir] = i
			subdirs = append(subdirs, savedSubdir{Subdir: e.subdir})
		}
		subdirs[i].Entries = append(subdirs[i].Entries, e)
	}
	var body bytes.Buffer
	enc := gob.NewEncoder(&body)
	err := enc.Encode(savedHeader{Version: cacheMemoryVersion, Dir: dir, Subdirs: len(subdirs)})
	for _, s := range subdirs {
		err = errors.Join(err, enc.Encode(s))
	}
	if err != nil {
		// Strings and integers into a buffer: one that does not encode is a bug.
		panic(fmt.Sprintf("storagesweep: the build cache's memory did not encode: %v", err))
	}
	if err := stateroot.MkdirBelow(filepath.Dir(filepath.Dir(path)), filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("make the directory of the build cache's memory: %w", err)
	}
	if err := atomicfile.Replace(path, body.Bytes(), atomicfile.Options{Sync: true}); err != nil {
		return fmt.Errorf("keep the build cache's memory %s: %w", path, err)
	}
	return nil
}

// rememberedCache is loadCacheMemory for a trim: a memory that cannot be read is
// an ERROR and answers false, and the trim reads every entry and replaces it.
func (s *Sweeper) rememberedCache() (cacheMemory, bool) {
	memory, err := loadCacheMemory(s.deps.BuildCacheMemory, s.deps.BuildCacheDir)
	if err != nil {
		s.deps.Log.Error(opBuildCache, "what the last trim knew of the Go build cache could not be read; every entry is read again", dlog.Context{
			"path": s.deps.BuildCacheMemory, "cause": err.Error(),
		})
	}
	return memory, err == nil
}

// rememberCache keeps what the trim that began at began knows for the next one.
// One that cannot be kept is an ERROR: the next trim costs more and does the
// same.
func (s *Sweeper) rememberCache(entries []cacheEntry, began time.Time) {
	if err := saveCacheMemory(s.deps.BuildCacheMemory, s.deps.BuildCacheDir, entries, began); err != nil {
		s.deps.Log.Error(opBuildCache, "what this trim knows of the Go build cache could not be kept; the next reads more of it", dlog.Context{
			"path": s.deps.BuildCacheMemory, "cause": err.Error(),
		})
	}
}
