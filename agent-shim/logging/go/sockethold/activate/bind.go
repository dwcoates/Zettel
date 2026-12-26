package activate

import (
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"zettel/logging/clock"
)

// Bind is a socket the holder binds itself: a TCP listener on HOST at a port
// the kernel picks. launchd creates such a socket; systemd refuses a
// ListenStream of port 0, so there the holder binds it once and gives it to
// systemd to keep (FDSTORE), which hands it back by name to every later
// holder of the service. The address therefore outlives a holder's crash and
// restart, as every other held socket's does.
type Bind struct {
	// Name is the socket's name, as Socket.Name.
	Name string
	// Host is the IPv4 address it listens on.
	Host string
}

// ParseBind reads a Bind written NAME=HOST.
func ParseBind(v string) (Bind, error) {
	name, host, ok := strings.Cut(v, "=")
	if ip := net.ParseIP(host); !ok || name == "" || strings.Contains(name, ":") || ip == nil || ip.To4() == nil {
		return Bind{}, fmt.Errorf("activate: a bound socket is NAME=IPV4-HOST, not %q", v)
	}
	return Bind{Name: name, Host: host}, nil
}

// keptBound bounds systemd's confirmation that it keeps a socket, a
// kernel-local exchange that took under 10ms (measured 2026-12-23, Ubuntu
// 26.10). It guards a hang of the service manager, whose restart of the
// holder then tries again.
const keptBound = time.Second

// bindMissing answers SOCKETS with every one of BINDS the service manager did
// not hand over, each bound now and given to KEEP before it is answered. A
// socket is never handed out before it is kept: a holder that died in between
// would take an address already in use with it.
func bindMissing(sockets []Socket, binds []Bind, keep func(name string, f *os.File) error) ([]Socket, error) {
	held := map[string]bool{}
	for _, s := range sockets {
		held[s.Name] = true
	}
	for _, b := range binds {
		if held[b.Name] {
			continue
		}
		ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP(b.Host)})
		if err != nil {
			return nil, fmt.Errorf("activate: binding the socket %q: %w", b.Name, err)
		}
		f, err := ln.File()
		closeErr := ln.Close()
		if err != nil {
			return nil, fmt.Errorf("activate: taking the descriptor of the socket %q: %w", b.Name, err)
		}
		if closeErr != nil {
			f.Close()
			return nil, fmt.Errorf("activate: closing the listener of the socket %q: %w", b.Name, closeErr)
		}
		if err := keep(b.Name, f); err != nil {
			f.Close()
			return nil, err
		}
		sockets = append(sockets, Socket{Name: b.Name, File: f, Bound: true})
	}
	return sockets, nil
}

// keepInSystemd gives the socket F to systemd's descriptor store under NAME
// over its notification socket at PATH, and waits until systemd has it:
// systemd closes the barrier's descriptor once it has processed everything
// sent before it (sd_notify_barrier). The wait is bounded by keptBound on CLK.
func keepInSystemd(clk clock.Scheduler, path, name string, f *os.File) error {
	if path == "" {
		return fmt.Errorf("activate: NOTIFY_SOCKET is not set, so systemd cannot be given the socket %q to keep", name)
	}
	// Go's connected unixgram conn refuses to send a control message, so the
	// exchange is made on the descriptor itself.
	sock, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return fmt.Errorf("activate: reaching systemd to keep the socket %q: %w", name, err)
	}
	defer syscall.Close(sock)
	syscall.CloseOnExec(sock)
	send := func(state string, fd *os.File) error {
		return syscall.Sendmsg(sock, []byte(state), syscall.UnixRights(int(fd.Fd())), &syscall.SockaddrUnix{Name: path}, 0)
	}
	if err := send("FDSTORE=1\nFDNAME="+name, f); err != nil {
		return fmt.Errorf("activate: giving systemd the socket %q to keep: %w", name, err)
	}
	done, barrier, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("activate: making the barrier for the socket %q: %w", name, err)
	}
	defer done.Close()
	err = send("BARRIER=1", barrier)
	barrier.Close()
	if err != nil {
		return fmt.Errorf("activate: asking systemd whether it keeps the socket %q: %w", name, err)
	}
	// THE BOUND IS CLK'S: as it passes, the pipe's close ends the read. Only a
	// pipe that takes deadlines has reads a close can end, so one that takes
	// none is refused here, before anything waits on it.
	if err := done.SetReadDeadline(time.Time{}); err != nil {
		return fmt.Errorf("activate: bounding the wait for systemd to keep the socket %q: %w", name, err)
	}
	expiry := clk.AfterFunc(keptBound, func() { done.Close() })
	defer expiry.Stop()
	if _, err := done.Read(make([]byte, 1)); err != io.EOF {
		return fmt.Errorf("activate: systemd did not confirm within %s that it keeps the socket %q: %v", keptBound, name, err)
	}
	return nil
}
