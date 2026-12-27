package harness

import (
	"os"

	"golang.org/x/sys/unix"
)

// statFile answers which file PATH names and its size.
func statFile(path string) (fileID, int64, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return fileID{}, 0, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	id, size := fileOf(st)
	return id, size, nil
}

// statOpenFile answers which file F is and its size.
func statOpenFile(f *os.File) (fileID, int64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fileID{}, 0, &os.PathError{Op: "stat", Path: f.Name(), Err: err}
	}
	id, size := fileOf(st)
	return id, size, nil
}

func fileOf(st unix.Stat_t) (fileID, int64) {
	return fileID{dev: uint64(st.Dev), ino: st.Ino, made: st.Btim.Nano()}, st.Size
}
