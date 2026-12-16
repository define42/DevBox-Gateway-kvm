package cert

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// Both PEMs are durable before the first public link. A matching staging
// inode proves that a single final file belongs to this interrupted install.
// The gateway holds the state lock throughout initialization and recovery.
func ensureIdentityPair(dir, host, certFile, keyFile string) error {
	stagedKey, stagedCert := filepath.Join(dir, ".gateway-init.key"), filepath.Join(dir, ".gateway-init.crt")
	certInfo, certErr := os.Lstat(certFile)
	keyInfo, keyErr := os.Lstat(keyFile)
	if certErr != nil && !errors.Is(certErr, os.ErrNotExist) {
		return certErr
	}
	if keyErr != nil && !errors.Is(keyErr, os.ErrNotExist) {
		return keyErr
	}
	switch {
	case keyInfo != nil && certInfo != nil:
		// Cleanup may itself have been interrupted after both links were synced.
		return finishIdentity(dir, stagedKey, stagedCert, keyInfo, certInfo)
	case keyInfo == nil && certInfo == nil:
		if err := finishIdentity(dir, stagedKey, stagedCert, nil, nil); err != nil {
			return err
		}
		certificate, key, err := newIdentity(host)
		if err != nil {
			return err
		}
		if err = writeNewIdentityFile(stagedKey, key); err != nil {
			return err
		}
		if err = writeNewIdentityFile(stagedCert, certificate); err != nil {
			return err
		}
		if err = syncIdentityDirectory(dir); err != nil {
			return err
		}
	default:
		// Never invent a replacement for an unpaired existing identity.
		if !validStage(stagedKey, keyInfo) || !validStage(stagedCert, certInfo) {
			return fmt.Errorf("incomplete TLS identity; restore gateway.crt and gateway.key or move both aside: %w", ErrInvalid)
		}
		if _, err := loadPair(stagedCert, stagedKey); err != nil {
			return err
		}
	}
	if keyInfo == nil {
		if err := os.Link(stagedKey, keyFile); err != nil {
			return err
		}
	}
	if certInfo == nil {
		if err := os.Link(stagedCert, certFile); err != nil {
			return err
		}
	}
	if err := syncIdentityDirectory(dir); err != nil {
		return err
	}
	if err := unix.Unlink(stagedKey); err != nil {
		return err
	}
	if err := unix.Unlink(stagedCert); err != nil {
		return err
	}

	return syncIdentityDirectory(dir)
}

func validStage(path string, final os.FileInfo) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !privateOwned(info) {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	if final == nil {
		return stat.Nlink == 1
	}

	return stat.Nlink == 2 && os.SameFile(info, final)
}

func finishIdentity(dir, key, cert string, keyInfo, certInfo os.FileInfo) error {
	var pending []string
	for path, final := range map[string]os.FileInfo{key: keyInfo, cert: certInfo} {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !validStage(path, final) {
			return fmt.Errorf("unsafe TLS staging file %q: %w", path, ErrInvalid)
		}
		pending = append(pending, path)
	}
	if len(pending) == 0 {
		return nil
	}
	if err := syncIdentityDirectory(dir); err != nil {
		return err
	}
	for _, path := range pending {
		if err := unix.Unlink(path); err != nil {
			return err
		}
	}

	return syncIdentityDirectory(dir)
}

func syncIdentityDirectory(dir string) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}

	return errors.Join(unix.Fsync(fd), unix.Close(fd))
}
