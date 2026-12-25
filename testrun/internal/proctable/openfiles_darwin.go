//go:build darwin

package proctable

const (
	flavorListFDs = 1     // PROC_PIDLISTFDS
	sizeofFDInfo  = 8     // struct proc_fdinfo
	mostFDs       = 65536 // the host's whole file table as raised here
)

// OpenFiles answers every process of this user that holds files open, most
// first. It opens no file and no pipe, so it answers while the host's file
// table is full.
//
// The buffer is passed whole: asked only for the size, the kernel answers the
// descriptor table's capacity with headroom, which over a host's processes
// read thirty times what is open (2026-12-23).
func OpenFiles() ([]Holder, error) {
	pids, err := listPids()
	if err != nil {
		return nil, err
	}
	buf := make([]byte, mostFDs*sizeofFDInfo)
	var holders []Holder
	for _, pid := range pids {
		n, err := procInfo(callPidInfo, pid, flavorListFDs, buf)
		if err != nil || n == 0 {
			// Gone, or another user's: it has no count to give.
			continue
		}
		record, err := shortRecord(pid)
		if err != nil {
			continue
		}
		holders = append(holders, Holder{Pid: pid, Comm: record.Comm, Files: n / sizeofFDInfo})
	}
	return mostFirst(holders), nil
}
