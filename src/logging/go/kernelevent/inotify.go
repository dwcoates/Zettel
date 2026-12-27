package kernelevent

import (
	"encoding/binary"
	"fmt"
)

// inotifyRecord is one struct inotify_event of <sys/inotify.h>: which watch
// reported (-1 for the queue's own overflow) and what.
type inotifyRecord struct {
	wd   int32
	mask uint32
}

// inotifyHeader is struct inotify_event before its name: wd, mask, cookie and
// the name's length, four bytes each.
const inotifyHeader = 16

// parseInotify decodes one read of an inotify descriptor, which answers whole
// records only.
func parseInotify(buf []byte) ([]inotifyRecord, error) {
	var out []inotifyRecord
	for len(buf) > 0 {
		if len(buf) < inotifyHeader {
			return nil, fmt.Errorf("kernelevent: an inotify record is cut short at %d bytes", len(buf))
		}
		size := inotifyHeader + int(binary.NativeEndian.Uint32(buf[12:16]))
		if len(buf) < size {
			return nil, fmt.Errorf("kernelevent: an inotify record of %d bytes is cut short at %d", size, len(buf))
		}
		out = append(out, inotifyRecord{wd: int32(binary.NativeEndian.Uint32(buf[0:4])), mask: binary.NativeEndian.Uint32(buf[4:8])})
		buf = buf[size:]
	}
	return out, nil
}
