package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestManagerCreationCancellationAfterPublish(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var published VM
	m.vmFS = vmFaultFilesystem{
		syncDirectory: func(root string) error {
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 1 {
				t.Fatalf("published VM directory: %v, %v", entries, err)
			}
			data, err := os.ReadFile(filepath.Join(root, entries[0].Name(), "vm.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &published); err != nil {
				t.Fatal(err)
			}
			if published.ID != entries[0].Name() || published.State != "stopped" {
				t.Fatalf("published metadata was not final: %+v", published)
			}
			cancel()

			return syncImageDirectory(root)
		},
	}
	vm, err := m.Create(ctx, "alice", "desktop", managerTestPasswordHash())
	if err != nil || vm != published || ctx.Err() == nil {
		t.Fatalf("cancellation after rename: %+v, %v, published %+v", vm, err, published)
	}
	reopened := reopenDeletionTestManager(t, m)
	if saved, err := reopened.GetAny(t.Context(), vm.ID); err != nil || saved != vm {
		t.Fatalf("published VM after restart: %+v, %v", saved, err)
	}
}

func TestManagerCreationRollbackRecovery(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"rollback sync failure", "partial removal"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(t, "graceful")
			healthy := createManagerVM(t, m, "bob", "healthy")
			var syncs int
			var pending string
			m.vmFS = vmFaultFilesystem{
				syncDirectory: func(root string) error {
					syncs++
					if syncs == 1 {
						pending = filepath.Join(root, ".deleting-"+creatingVMID(t, m))

						return syscall.EIO
					}
					if name == "rollback sync failure" {
						return syscall.EIO
					}

					return syncImageDirectory(root)
				},
				removeAll: func(path string) error {
					if path != pending || syncs != 2 || name != "partial removal" {
						t.Fatalf("unsafe rollback removal: path %q after %d syncs", path, syncs)
					}
					if err := os.Remove(filepath.Join(path, "vm.json")); err != nil {
						t.Fatal(err)
					}

					return syscall.EIO
				},
			}
			if _, err := m.Create(t.Context(), "alice", "desktop", managerTestPasswordHash()); !errors.Is(err, syscall.EIO) {
				t.Fatalf("creation error = %v, want sync failure", err)
			}
			if _, err := os.Stat(filepath.Join(pending, "disk.img")); err != nil {
				t.Fatalf("missing pending deletion: %v", err)
			}
			_, err := os.Stat(filepath.Join(pending, "vm.json"))
			if name == "rollback sync failure" && err != nil || name == "partial removal" && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected metadata after rollback: %v", err)
			}
			if list, err := m.List(t.Context(), "alice"); err != nil || len(list) != 0 {
				t.Fatalf("creation retained reservation: %+v, %v", list, err)
			}

			reopened := reopenDeletionTestManager(t, m)
			if list, err := reopened.ListAll(t.Context()); err != nil || len(list) != 1 || list[0] != healthy {
				t.Fatalf("inventory after rollback: %+v, %v", list, err)
			}
			if _, err := os.Stat(pending); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pending rollback survived restart: %v", err)
			}
		})
	}
}

func TestManagerCreationRollbackRenameFailureKeepsVM(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	m.vmFS = vmFaultFilesystem{
		syncDirectory: func(root string) error {
			// A conflicting staging entry prevents the rollback rename.
			if err := os.Mkdir(filepath.Join(root, ".deleting-"+creatingVMID(t, m)), 0o700); err != nil {
				t.Fatal(err)
			}

			return syscall.ENOSPC
		},
	}
	vm, err := m.Create(t.Context(), "alice", "desktop", managerTestPasswordHash())
	if !errors.Is(err, syscall.ENOSPC) || !errors.Is(err, syscall.EEXIST) {
		t.Fatalf("creation error = %v, want both sync and rename failure", err)
	}
	status, message := backendError(err)
	if status != http.StatusInternalServerError || !strings.Contains(message, "Check the desktop list before retrying") {
		t.Fatalf("published VM error response: %d %q", status, message)
	}
	if saved, err := m.GetAny(t.Context(), vm.ID); err != nil || saved.State != "stopped" || saved.Error == "" {
		t.Fatalf("live VM not visible: %+v, %v", saved, err)
	}
	if _, err := m.Create(t.Context(), "alice", "desktop", managerTestPasswordHash()); !errors.Is(err, ErrConflict) {
		t.Fatalf("live VM name was released: %v", err)
	}
	reopened := reopenDeletionTestManager(t, m)
	if saved, err := reopened.GetAny(t.Context(), vm.ID); err != nil || saved.State != "stopped" {
		t.Fatalf("live VM lost on restart: %+v, %v", saved, err)
	}
}

func creatingVMID(t *testing.T, m *Manager) string {
	t.Helper()
	vms, err := m.List(t.Context(), "alice")
	if err != nil || len(vms) != 1 || vms[0].State != "creating" {
		t.Fatalf("expected a pending creation: %+v, %v", vms, err)
	}

	return vms[0].ID
}

func TestManagerInterruptedCreationCleanupFailure(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	healthy := createManagerVM(t, m, "alice", "healthy")
	staging := filepath.Join(m.config.DataDir, "vms", ".creating-abcdefghijklmnopqrstuvwx23")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	loader := &Manager{
		config: m.config, vms: make(map[string]*managedVM), images: m.images,
		vmFS: vmFaultFilesystem{
			syncDirectory: syncImageDirectory,
			removeAll: func(path string) error {
				if path != staging {
					t.Fatalf("unexpected removal: %s", path)
				}

				return syscall.EIO
			},
		},
	}
	if err := loader.load(); err != nil || len(loader.vms) != 1 || loader.vms[healthy.ID] == nil {
		t.Fatalf("interrupted creation blocked healthy inventory: %+v, %v", loader.vms, err)
	}
	reopenDeletionTestManager(t, m)
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restart did not retry abandoned creation cleanup: %v", err)
	}
}
