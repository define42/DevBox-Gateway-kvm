package gateway

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const recoveryTimeout = 5 * time.Second

// Use a private pathname socket. The short descriptor path also supports long
// state directory names. Both ends pin and check the directory until connected.
func recoveryPath(dir string) (string, func(), error) {
	fd, err := unix.Open(dir, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", nil, err
	}
	closeDir := func() { _ = unix.Close(fd) }
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&0o077 != 0 || st.Uid != uint32(os.Geteuid()) {
		closeDir()

		return "", nil, ErrInvalid
	}

	return fmt.Sprintf("/proc/self/fd/%d/recovery.sock", fd), closeDir, nil
}

func recoveryPeer(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var ok bool
	err = raw.Control(func(fd uintptr) {
		peer, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		ok = e == nil && peer.Uid == uint32(os.Geteuid())
	})

	return err == nil && ok
}

// Only the running owner of a locked gateway state may offer console recovery.
func (s *Server) startRecovery(ctx context.Context) (func(), error) {
	m, ok := s.config.Backend.(*Manager)
	if !ok || m.state.accounts == nil {
		return func() {}, nil
	}
	path, closeDir, err := recoveryPath(m.config.DataDir)
	if err != nil {
		return nil, err
	}
	stop, err := s.listenRecovery(ctx, path)
	if err != nil {
		closeDir()

		return nil, fmt.Errorf("open local recovery socket: %w", err)
	}

	return func() { stop(); closeDir() }, nil
}

func (s *Server) listenRecovery(ctx context.Context, path string) (func(), error) {
	// The private directory is locked. A crash before chmod can leave a
	// socket with the original umask. Never unlink another type or owner.
	var st unix.Stat_t
	err := unix.Lstat(path, &st)
	if err == nil {
		if st.Mode&unix.S_IFMT != unix.S_IFSOCK || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
			return nil, ErrInvalid
		}
		if err = unix.Unlink(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()

		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.AcceptUnix()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					log.Print("local online recovery listener stopped unexpectedly")
				}

				return
			}
			s.serveRecovery(ctx, c)
		}
	}()

	return func() { _ = ln.Close(); <-done }, nil
}

func (s *Server) serveRecovery(ctx context.Context, c *net.UnixConn) {
	defer c.Close()
	if !recoveryPeer(c) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, recoveryTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	var buf [33]byte
	n, err := c.Read(buf[:])
	if err != nil || n > 32 {
		return
	}
	user := string(buf[:n])
	if !ValidDesktopUsername(user) {
		return
	}
	event := auditEvent{Event: "account.recover", Outcome: "failure", Actor: "console"}
	defer func() { s.audit.record(event) }()
	account, err := s.config.Accounts.ByName(ctx, user)
	if err != nil {
		return
	}
	code, err := s.config.Accounts.RecoverLocal(ctx, account.ID)
	if err != nil {
		return
	}
	s.store.revokeAccount(account.ID)
	event.Outcome, event.Target = "success", account.ID
	_, _ = c.Write([]byte(code))
}

// RecoverOnline asks the local, locked gateway to rotate credentials. Never
// retry a request automatically: a lost response may follow a committed change.
func RecoverOnline(ctx context.Context, dir, user string) (string, error) {
	if !ValidDesktopUsername(user) {
		return "", ErrInvalid
	}
	path, closeDir, err := recoveryPath(dir)
	if err != nil {
		return "", err
	}
	defer closeDir()
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSocket == 0 || !privateOwned(info) {
		return "", ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, recoveryTimeout)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "unixpacket", path)
	if err != nil {
		return "", err
	}
	defer c.Close()
	conn, ok := c.(*net.UnixConn)
	if !ok || !recoveryPeer(conn) {
		return "", ErrInvalid
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if _, err := c.Write([]byte(user)); err != nil {
		return "", err
	}
	var buf [33]byte
	n, err := c.Read(buf[:])
	if err != nil || n != 32 {
		return "", ErrAuthentication
	}

	code := string(buf[:n])
	if raw, err := base64.RawURLEncoding.DecodeString(code); err != nil || len(raw) != 24 {
		return "", ErrInvalid
	}

	return code, nil
}
