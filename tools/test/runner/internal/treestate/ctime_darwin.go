package treestate

import "syscall"

// changeTime is when the file ST describes last changed.
func changeTime(st *syscall.Stat_t) syscall.Timespec { return st.Ctimespec }
