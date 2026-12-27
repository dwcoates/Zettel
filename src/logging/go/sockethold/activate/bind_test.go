package activate

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
)

func TestParseBind(t *testing.T) {
	cases := []struct {
		name, in string
		want     Bind
		refused  bool
	}{
		{name: "a name and an IPv4 host", in: "daemon=127.0.0.1", want: Bind{Name: "daemon", Host: "127.0.0.1"}},
		{name: "no host", in: "daemon", refused: true},
		{name: "no name", in: "=127.0.0.1", refused: true},
		{name: "a host name", in: "daemon=localhost", refused: true},
		{name: "an IPv6 host", in: "daemon=::1", refused: true},
		{name: "a name systemd cannot carry", in: "a:b=127.0.0.1", refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := ParseBind(tc.in)

			// Assert
			if (err != nil) != tc.refused || got != tc.want {
				t.Fatalf("ParseBind(%q) = %+v, %v; want %+v, refused %v", tc.in, got, err, tc.want, tc.refused)
			}
		})
	}
}

func TestBindMissing(t *testing.T) {
	daemon := Bind{Name: "daemon", Host: "127.0.0.1"}
	control := Socket{Name: "control"}
	refusal := errors.New("not kept")
	cases := []struct {
		name      string
		passed    []Socket
		binds     []Bind
		keepErr   error
		wantBound []string
		wantErr   string
	}{
		{name: "a socket systemd does not keep yet is bound and kept", passed: []Socket{control}, binds: []Bind{daemon}, wantBound: []string{"daemon"}},
		{name: "a socket systemd kept is taken as it is", passed: []Socket{control, {Name: "daemon"}}, binds: []Bind{daemon}},
		{name: "nothing to bind", passed: []Socket{control}},
		{name: "a socket systemd would not keep is never answered", passed: []Socket{control}, binds: []Bind{daemon}, keepErr: refusal, wantErr: "not kept"},
		{name: "an address that cannot be bound", passed: []Socket{control}, binds: []Bind{{Name: "daemon", Host: "192.0.2.1"}}, wantErr: `binding the socket "daemon"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			kept := map[string]*os.File{}
			keep := func(name string, f *os.File) error { kept[name] = f; return tc.keepErr }

			// Act
			got, err := bindMissing(tc.passed, tc.binds, keep)

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != nil {
					t.Fatalf("bindMissing = %v, %v; want none and an error naming %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.passed)+len(tc.wantBound) || len(kept) != len(tc.wantBound) {
				t.Fatalf("sockets = %+v, kept %v; want %v bound and kept", got, kept, tc.wantBound)
			}
			for i, name := range tc.wantBound {
				s := got[len(tc.passed)+i]
				if s.Name != name || !s.Bound || kept[name] != s.File {
					t.Fatalf("socket = %+v, want %q bound and the one kept", s, name)
				}
				requireListening(t, s.File)
				s.File.Close()
			}
		})
	}
}

// requireListening fails unless F is a listener a client reaches on loopback.
func requireListening(t *testing.T, f *os.File) {
	t.Helper()
	ln, err := net.FileListener(f)
	if err != nil {
		t.Fatalf("the socket is no listener: %v", err)
	}
	defer ln.Close()
	if port := ln.Addr().(*net.TCPAddr).Port; port == 0 {
		t.Fatal("the listener has no port")
	}
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("no client reaches the listener: %v", err)
	}
	conn.Close()
}

// serviceManager is a notification socket that reads what keepInSystemd sends.
func serviceManager(t *testing.T) (path string, conn *net.UnixConn) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ntf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path = filepath.Join(dir, "n.sock")
	conn, err = net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return path, conn
}

// message reads one notification and the one descriptor it carries.
func message(conn *net.UnixConn) (state string, fd int, err error) {
	buf, oob := make([]byte, 256), make([]byte, 64)
	n, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
	if err != nil {
		return "", -1, err
	}
	controls, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return "", -1, err
	}
	if len(controls) != 1 {
		return "", -1, errors.New("the message carries no descriptor")
	}
	fds, err := syscall.ParseUnixRights(&controls[0])
	if err != nil {
		return "", -1, err
	}
	return string(buf[:n]), fds[0], nil
}

func TestKeepInSystemdWaitsForTheServiceManagerToHaveTheSocket(t *testing.T) {
	// Arrange
	path, conn := serviceManager(t)
	f, err := os.CreateTemp(t.TempDir(), "socket")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type sent struct {
		states []string
		err    error
	}
	got := make(chan sent, 1)
	go func() {
		var s sent
		for range 2 {
			state, fd, err := message(conn)
			if err != nil {
				s.err = err
				break
			}
			s.states = append(s.states, state)
			syscall.Close(fd)
		}
		got <- s
	}()

	// Act
	keepErr := keepInSystemd(clocktest.NewFake(t, time.Unix(0, 0)), path, "daemon", f)

	// Assert
	s := <-got
	if keepErr != nil || s.err != nil {
		t.Fatalf("keepInSystemd = %v, the service manager read %v; want both clean", keepErr, s.err)
	}
	if want := "FDSTORE=1\nFDNAME=daemon|BARRIER=1"; strings.Join(s.states, "|") != want {
		t.Fatalf("sent %q, want %q", s.states, want)
	}
}

func TestKeepInSystemdFailures(t *testing.T) {
	cases := []struct {
		name string
		path func(t *testing.T) string
		// waits is whether the exchange waits for its bound.
		waits bool
		want  string
	}{
		{name: "no notification socket named", path: func(*testing.T) string { return "" }, want: "NOTIFY_SOCKET is not set"},
		{name: "nothing listens at the notification socket", path: func(t *testing.T) string { return filepath.Join(t.TempDir(), "n") }, want: "giving systemd the socket"},
		{name: "a service manager that never confirms", path: func(t *testing.T) string { path, _ := serviceManager(t); return path }, waits: true, want: "did not confirm within 1s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f, err := os.CreateTemp(t.TempDir(), "socket")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()

			clk := clocktest.NewFake(t, time.Unix(0, 0))
			path := tc.path(t)
			kept := make(chan error, 1)

			// Act
			go func() { kept <- keepInSystemd(clk, path, "daemon", f) }()
			if tc.waits {
				clk.AwaitArmed(keptBound)
				clk.Advance(keptBound)
			}
			select {
			case err = <-kept:
			case <-time.After(2 * time.Second):
				t.Fatal("keepInSystemd still waits after its bound")
			}

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("keepInSystemd = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}
