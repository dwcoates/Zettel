package kernelevent

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"
)

// inotifyBytes is one record as the kernel writes it, its name padded to
// NAMELEN bytes.
func inotifyBytes(wd int32, mask uint32, nameLen int) []byte {
	buf := make([]byte, inotifyHeader+nameLen)
	binary.NativeEndian.PutUint32(buf[0:4], uint32(wd))
	binary.NativeEndian.PutUint32(buf[4:8], mask)
	binary.NativeEndian.PutUint32(buf[12:16], uint32(nameLen))
	return buf
}

func TestParseInotify(t *testing.T) {
	cases := []struct {
		name    string
		buf     []byte
		want    []inotifyRecord
		wantErr string
	}{
		{name: "nothing read is no record"},
		{name: "records with and without a name follow each other",
			buf:  slices.Concat(inotifyBytes(1, 0x100, 16), inotifyBytes(2, 0x2, 0), inotifyBytes(-1, 0x4000, 0)),
			want: []inotifyRecord{{wd: 1, mask: 0x100}, {wd: 2, mask: 0x2}, {wd: -1, mask: 0x4000}}},
		{name: "a record cut in its header is refused", buf: inotifyBytes(1, 2, 0)[:7], wantErr: "cut short at 7 bytes"},
		{name: "a record cut in its name is refused", buf: inotifyBytes(1, 2, 16)[:20], wantErr: "of 32 bytes is cut short at 20"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := parseInotify(tc.buf)

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parseInotify = %v, want an error naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("parseInotify = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}
