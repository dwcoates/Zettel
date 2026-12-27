package filestamp

import "syscall"

// changeTime is the instant of the file's last change of any kind.
func changeTime(st *syscall.Stat_t) int64 { return st.Ctimespec.Nano() }
