package harness

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// statFile answers which file PATH names and its size.
func statFile(path string) (fileID, int64, error) {
	return statxFile(unix.AT_FDCWD, path, 0, path)
}

// statOpenFile answers which file F is and its size.
func statOpenFile(f *os.File) (fileID, int64, error) {
	return statxFile(int(f.Fd()), "", unix.AT_EMPTY_PATH, f.Name())
}

func statxFile(dirfd int, path string, flags int, name string) (fileID, int64, error) {
	const want = unix.STATX_INO | unix.STATX_SIZE | unix.STATX_BTIME
	var st unix.Statx_t
	err := unix.Statx(dirfd, path, flags, want, &st)
	if err == nil && st.Mask&want != want {
		err = errors.New("the filesystem does not say when the file was made")
	}
	if err != nil {
		return fileID{}, 0, &os.PathError{Op: "statx", Path: name, Err: err}
	}
	return fileID{dev: unix.Mkdev(st.Dev_major, st.Dev_minor), ino: st.Ino, made: st.Btime.Sec*1e9 + int64(st.Btime.Nsec)}, int64(st.Size), nil
}
