package gateway

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The state lock permits exactly one initializer. A fixed staging name lets
// the next attempt discard an interrupted setup without scanning for files.
const stagedAccountsFilename = ".accounts-init.db"

func accountSidecars(path string) []string {
	return []string{path + "-journal", path + "-wal", path + "-shm"}
}

// InitAccounts publishes a complete database with its first administrator.
// The caller must hold the state directory lock through enrollment code output.
func InitAccounts(ctx context.Context, dataDir, username string) (code string, initErr error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !ValidDesktopUsername(username) {
		return "", ErrInvalid
	}
	if err := checkPrivateDirectory(dataDir); err != nil {
		return "", err
	}
	final := filepath.Join(dataDir, accountsFilename)
	if _, err := os.Lstat(final); err == nil {
		return "", fmt.Errorf("initialize %s: %w", accountsFilename, os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	staged := filepath.Join(dataDir, stagedAccountsFilename)
	if err := discardStagedAccounts(staged); err != nil {
		return "", err
	}
	defer func() {
		if initErr != nil {
			initErr = errors.Join(initErr, discardStagedAccounts(staged))
		}
	}()
	accounts, err := openAccountsFile(ctx, dataDir, stagedAccountsFilename, true)
	if err != nil {
		return "", err
	}
	code, err = accounts.Bootstrap(ctx, username)
	if err := errors.Join(err, accounts.Close()); err != nil {
		return "", err
	}
	if err := publishAccounts(ctx, dataDir); err != nil {
		return "", err
	}

	return code, nil
}

// Only remove the private files reserved for initialization. Never follow
// symlinks, recurse into directories or remove a link to another database.
func discardStagedAccounts(staged string) error {
	for _, path := range append(accountSidecars(staged), staged) {
		var stat unix.Stat_t
		err := unix.Lstat(path, &stat)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return err
		}
		if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o077 != 0 ||
			stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
			return fmt.Errorf("unsafe account initialization file %q: %w", path, ErrInvalid)
		}
		if err := unix.Unlink(path); err != nil {
			return fmt.Errorf("remove interrupted account initialization file: %w", err)
		}
	}

	return nil
}

func publishAccounts(ctx context.Context, dataDir string) error {
	staged := filepath.Join(dataDir, stagedAccountsFilename)
	final := filepath.Join(dataDir, accountsFilename)
	// SQLite is closed. The database must stand alone, and no journal from a
	// different database may be attached when it is opened under its final name.
	for _, path := range append(accountSidecars(staged), accountSidecars(final)...) {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("unexpected SQLite file %q: %w", path, ErrConflict)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	file, err := openPrivateFile(staged, os.O_RDONLY)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("sync initial account database: %w", err)
	}
	dir, err := unix.Open(dataDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.Renameat2(dir, stagedAccountsFilename, dir, accountsFilename, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("publish account database: %w", err)
	}
	// Never roll back a visible database. Offline recovery can issue a new
	// enrollment code if the sync or subsequent console output fails.
	if err := unix.Fsync(dir); err != nil {
		return fmt.Errorf("account database published but state directory sync failed: %w", err)
	}

	return nil
}
