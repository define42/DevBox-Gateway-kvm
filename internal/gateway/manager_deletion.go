package gateway

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// vmDirectoryFilesystem permits deterministic durability and partial-removal
// failures in tests without changing the production filesystem operations.
type vmDirectoryFilesystem interface {
	SyncDirectory(string) error
	RemoveAll(string) error
}

type localVMDirectoryFilesystem struct{}

func (localVMDirectoryFilesystem) SyncDirectory(path string) error {
	return syncImageDirectory(path)
}

func (localVMDirectoryFilesystem) RemoveAll(path string) error {
	//nolint:gosec // Validated staging directory below the private VM root.
	return os.RemoveAll(path)
}

func (m *Manager) vmFiles() vmDirectoryFilesystem {
	if m.vmFS != nil {
		return m.vmFS
	}

	return localVMDirectoryFilesystem{}
}

// stageVMDeletion moves a live directory out of the inventory namespace.
// Use the same recovery path for normal deletion and a failed publication.
func stageVMDeletion(dir string) (string, error) {
	staging := filepath.Join(filepath.Dir(dir), ".deleting-"+filepath.Base(dir))
	if err := unix.Renameat2(unix.AT_FDCWD, dir, unix.AT_FDCWD, staging, unix.RENAME_NOREPLACE); err != nil {
		return "", fmt.Errorf("stage desktop deletion: %w", err)
	}

	return staging, nil
}

// Delete removes an owned, stopped desktop from inventory before reclaiming its
// files. Cleanup errors may leave a staging directory for startup to retry.
func (m *Manager) Delete(ctx context.Context, owner, id string) error {
	ctx, finish, err := m.operation(ctx)
	if err != nil {
		return err
	}
	defer finish()

	v, err := m.lookup(owner, id)
	if err != nil {
		return err
	}
	if err := v.lock(ctx); err != nil {
		return err
	}
	defer v.unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if v.run != nil || v.record.State != "stopped" {
		return ErrConflict
	}
	dir := m.directory(id)
	if err := checkPrivateDirectory(dir); err != nil {
		return err
	}
	staging, err := stageVMDeletion(dir)
	if err != nil {
		return err
	}
	// Once renamed, no queued lifecycle operation may use the old path, even
	// if syncing the rename or reclaiming files fails.
	m.mu.Lock()
	delete(m.vms, id)
	m.mu.Unlock()
	v.record.State = "deleted"
	if err := m.cleanupStagedVM(staging, id); err != nil {
		return fmt.Errorf("desktop removed from inventory; file cleanup pending: %w", err)
	}

	return nil
}

func (m *Manager) cleanupStagedVM(dir, id string) error {
	if err := checkPrivateDirectory(dir); err != nil {
		return err
	}
	files := m.vmFiles()
	root := filepath.Dir(dir)
	// Persist deletion intent before removing any contents. This also applies
	// during startup: a process restart does not make an earlier rename durable.
	if err := files.SyncDirectory(root); err != nil {
		return fmt.Errorf("persist desktop deletion: %w", err)
	}
	// A crash before the sync can resurrect the live directory. Only now
	// is it safe to remove its verifier. Keep the marker if SQLite fails.
	if accounts := m.config.Accounts; accounts != nil {
		if _, err := os.Lstat(m.directory(id)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("cannot confirm absence of live VM: %w", ErrConflict)
		}
		if err := accounts.forgetVM(m.ctx, id); err != nil {
			return fmt.Errorf("remove desktop password: %w", err)
		}
	}
	removeErr := files.RemoveAll(dir)

	return errors.Join(removeErr, files.SyncDirectory(root))
}
