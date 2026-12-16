package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDiskBudgetAcrossOwnersAndRestart(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	m.config.DiskBudgetBytes = 2 * 4096
	a := createManagerVM(t, m, "alice", "one")
	b := createManagerVM(t, m, "bob", "two")
	if a.CloneSizeBytes != m.images[DefaultImageID].SizeBytes || a.CloneSizeBytes <= 0 {
		t.Fatalf("unexpected template length %d", a.CloneSizeBytes)
	}
	ctx := t.Context()
	if err := m.Start(ctx, a.Owner, a.ID); err != nil {
		t.Fatalf("starting at exact budget: %v", err)
	}
	if _, err := m.Create(ctx, "carol", "three", managerTestPasswordHash()); !errors.Is(err, ErrDiskBudget) {
		t.Fatalf("running and stopped disks should fill the budget: %v", err)
	}
	if err := m.Stop(ctx, a.Owner, a.ID); err != nil {
		t.Fatal(err)
	}
	m.config.DiskBudgetBytes = a.DiskSizeBytes
	reloaded := reopenDeletionTestManager(t, m)
	got, err := reloaded.GetAny(ctx, a.ID)
	if err != nil || got.CloneSizeBytes != a.CloneSizeBytes {
		t.Fatalf("reload lost the baseline: %+v, %v", got, err)
	}
	if err := reloaded.Start(ctx, a.Owner, a.ID); !errors.Is(err, ErrDiskBudget) {
		t.Fatalf("start over reduced budget: %v", err)
	}
	if err := reloaded.Delete(ctx, b.Owner, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.Delete(ctx, a.Owner, a.ID); err != nil {
		t.Fatal(err)
	}
	createManagerVM(t, reloaded, "carol", "three")
}

func TestDiskBudgetConcurrentAdmission(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	m.config.DiskBudgetBytes = 3*4096 - 1
	const attempts = 12
	results := make(chan error, attempts)
	start := make(chan struct{})
	for i := range attempts {
		go func() {
			<-start
			_, err := m.Create(t.Context(), fmt.Sprintf("owner%d", i), "desktop", managerTestPasswordHash())
			results <- err
		}()
	}
	close(start)
	succeeded := 0
	for range attempts {
		if err := <-results; err == nil {
			succeeded++
		} else if !errors.Is(err, ErrDiskBudget) {
			t.Fatal(err)
		}
	}
	files, err := os.ReadDir(filepath.Join(m.config.DataDir, "vms"))
	if err != nil || succeeded != 2 || len(files) != 2 {
		t.Fatalf("admitted %d requests, found %d directories: %v", succeeded, len(files), err)
	}
}

func TestStorageQueuedCreation(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	m.creations = make(chan struct{}, 1)
	m.config.DiskBudgetBytes = 2 * 4096
	var free atomic.Int64
	free.Store(1 << 30)
	m.storage.probe = func(string) (storageSpace, error) {
		return storageSpace{total: 1 << 30, available: free.Load()}, nil
	}
	paused := pauseManagerCreation(t, m, "alice", DefaultImageID)
	done := make(chan managerCreationResult, 1)
	go func() {
		vm, err := m.Create(t.Context(), "bob", "waiting", managerTestPasswordHash())
		done <- managerCreationResult{vm: vm, err: err}
	}()
	waitManagerCreationVisible(t, m, "bob")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := m.Create(ctx, "carol", "third", managerTestPasswordHash()); !errors.Is(err, ErrDiskBudget) {
		t.Fatalf("queued disk not counted: %v", err)
	}
	free.Store(0)
	paused.release()
	if result := awaitManagerCreation(t, paused.done); result.err != nil {
		t.Fatal(result.err)
	}
	if result := awaitManagerCreation(t, done); !errors.Is(result.err, ErrStorageCapacity) {
		t.Fatalf("queued disk did not recheck free space: %v", result.err)
	}
	free.Store(1 << 30)
	createManagerVM(t, m, "bob", "waiting")
}

func TestStorageCreationAndStartHeadroom(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	m.config.MinFreeBytes = 1 << 20
	image := m.images[DefaultImageID]
	growth := image.VirtualSizeBytes + diskMetadataBytes + image.VirtualSizeBytes/32
	free := m.config.MinFreeBytes + growth + image.SizeBytes + creationMetadataBytes - 1
	m.storage.probe = func(string) (storageSpace, error) {
		return storageSpace{total: 1 << 30, available: free}, nil
	}
	ctx := t.Context()
	if _, err := m.Create(ctx, "alice", "one", managerTestPasswordHash()); !errors.Is(err, ErrStorageCapacity) {
		t.Fatalf("creation one byte short: %v", err)
	}
	free++
	vm := createManagerVM(t, m, "alice", "one")
	if _, err := m.Create(ctx, "bob", "two", managerTestPasswordHash()); !errors.Is(err, ErrStorageCapacity) {
		t.Fatalf("ignored existing disk growth: %v", err)
	}
	free = m.config.MinFreeBytes + growth - 1
	if err := m.Start(ctx, vm.Owner, vm.ID); !errors.Is(err, ErrStorageCapacity) {
		t.Fatalf("start one byte short: %v", err)
	}
	free++
	if err := m.Start(ctx, vm.Owner, vm.ID); err != nil {
		t.Fatalf("start at exact floor: %v", err)
	}
	free = 0
	if err := m.Stop(ctx, vm.Owner, vm.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(ctx, vm.Owner, vm.ID); err != nil {
		t.Fatal(err)
	}
}

func TestStorageAllocationCredit(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	vm := createManagerVM(t, m, "alice", "one")
	vm.DiskSizeBytes = 32 << 20
	path := filepath.Join(m.directory(vm.ID), "disk.img")
	if err := os.Truncate(path, vm.CloneSizeBytes+vm.DiskSizeBytes); err != nil {
		t.Fatal(err)
	}
	if got := m.remainingGrowth(vm); got != vm.DiskSizeBytes {
		t.Fatalf("credited template or sparse holes: %d", got)
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteAt(make([]byte, 2<<20), vm.CloneSizeBytes)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		t.Fatal(err)
	}
	if got := m.remainingGrowth(vm); got >= vm.DiskSizeBytes || got < vm.DiskSizeBytes-(2<<20) {
		t.Fatalf("unexpected remaining growth after 2 MiB allocated: %d", got)
	}
	vm.CloneSizeBytes = 0
	if got := m.remainingGrowth(vm); got != vm.DiskSizeBytes {
		t.Fatalf("legacy disk credited without baseline: %d", got)
	}
}

func TestStorageFilesystemSpace(t *testing.T) {
	t.Parallel()
	stat := unix.Statfs_t{Bsize: 4096, Frsize: 1024, Blocks: 100, Bfree: 90, Bavail: 20}
	space, err := filesystemSpace(stat)
	if err != nil || space.usable(0) != 15*1024 || space.usable(21*1024) != 0 {
		t.Fatalf("available storage with automatic floor: %+v, %v", space, err)
	}
	stat.Frsize, stat.Files = 0, 1
	space, err = filesystemSpace(stat)
	if err != nil || space.total != 100*4096 || space.usable(0) != 0 {
		t.Fatalf("storage without inodes: %+v, %v", space, err)
	}
	large := storageSpace{total: 1 << 40, available: 20 << 30}
	if got := large.usable(0); got != 10<<30 {
		t.Fatalf("automatic floor on large volumes: %d", got)
	}
	for _, invalid := range []unix.Statfs_t{
		{}, {Bsize: 4096, Blocks: math.MaxUint64}, {Bsize: 1, Blocks: 1, Bavail: 2},
	} {
		if _, err := filesystemSpace(invalid); !errors.Is(err, errStorageCheck) {
			t.Fatalf("invalid statfs %+v: %v", invalid, err)
		}
	}
}

func TestStorageAdmissionFailsClosed(t *testing.T) {
	t.Parallel()
	for _, config := range []ManagerConfig{{MinFreeBytes: -1}, {DiskBudgetBytes: -1}} {
		if err := normalizeManagerStorageLimits(&config); !errors.Is(err, ErrInvalid) {
			t.Fatalf("negative storage limit: %v", err)
		}
	}
	m := newTestManager(t, "graceful")
	m.storage.probe = func(path string) (storageSpace, error) {
		return readStorageSpace(filepath.Join(path, "missing"))
	}
	if _, err := m.Create(t.Context(), "alice", "one", managerTestPasswordHash()); !errors.Is(err, errStorageCheck) {
		t.Fatalf("failed filesystem check: %v", err)
	}
	for _, vm := range []VM{
		{DiskSizeBytes: math.MaxInt64},
		{State: "creating", DiskSizeBytes: 4096, CloneSizeBytes: math.MaxInt64},
	} {
		if _, err := m.diskCommitments(t.Context(), &vm, true); !errors.Is(err, ErrStorageCapacity) {
			t.Fatalf("overflowed disk reservation: %v", err)
		}
	}
}
