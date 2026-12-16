package gateway

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func setImportSpace(m *Manager, usable int64, shared bool) {
	m.config.MinFreeBytes = 1 << 20
	m.storage.probe = func(path string) (storageSpace, error) {
		fs := unix.Fsid{Val: [2]int32{1, 0}}
		if !shared && path == m.imageDirectory("") {
			fs.Val[0] = 2
		}

		return storageSpace{fs: fs, available: usable + m.config.MinFreeBytes, total: 1 << 30}, nil
	}
}

func TestStorageImportStaging(t *testing.T) {
	t.Parallel()
	disk := catalogQCOW2("upload")
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"plain.qcow2", disk},
		{"expanded.qcow2.zst", compressTestImage(t, disk)},
		{"normalized.qcow2", compressedCatalogFixture(t, "zstd", bytes.Repeat([]byte{1}, 64<<10))},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(t, "graceful")
			// Each fixture produces a six-cluster image. Allow one byte less
			// than the combined input and output reservation, then exactly enough.
			required := importMetadataBytes + 2*int64(len(disk))
			setImportSpace(m, required-1, true)
			_, err := m.ImportImage(t.Context(), test.name, bytes.NewReader(test.data))
			if !errors.Is(err, ErrStorageCapacity) {
				t.Fatalf("insufficient staging space returned %v", err)
			}
			entries, err := os.ReadDir(m.imageDirectory(""))
			if err != nil || len(entries) != 0 || m.storage.importBytes != 0 {
				t.Fatalf("staging = %v, reservation = %d, error = %v", entries, m.storage.importBytes, err)
			}
			setImportSpace(m, required, true)
			image, err := m.ImportImage(t.Context(), test.name, bytes.NewReader(test.data))
			if err != nil || image.SizeBytes != int64(len(disk)) || m.storage.importBytes != 0 {
				t.Fatalf("retry = %+v, reservation = %d, error = %v", image, m.storage.importBytes, err)
			}
		})
	}
}

func TestStorageImportProtectsDiskGrowth(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	setImportSpace(m, 32<<20, true)
	disk := catalogQCOW2("template")
	image, err := m.ImportImage(t.Context(), "template.qcow2", bytes.NewReader(disk))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateWithImage(t.Context(), "alice", "desktop", managerTestPasswordHash(), image.ID); err != nil {
		t.Fatal(err)
	}

	// Both staging files and metadata fit, but the stopped VM needs another 2 MiB.
	usable := int64(diskMetadataBytes + importMetadataBytes + 2*len(disk) + 1<<20)
	setImportSpace(m, usable, true)
	if _, err := m.ImportImage(t.Context(), "next.qcow2", bytes.NewReader(disk)); !errors.Is(err, ErrStorageCapacity) {
		t.Fatalf("import on shared volume returned %v", err)
	}
	setImportSpace(m, usable, false)
	if _, err := m.ImportImage(t.Context(), "next.qcow2", bytes.NewReader(disk)); err != nil {
		t.Fatalf("import on separate volume returned %v", err)
	}
}

type importStorageProbe func()

func (probe importStorageProbe) Read([]byte) (int, error) {
	probe()

	return 0, io.EOF
}

func TestStorageImportCreditsAllocatedBlocks(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	createManagerVM(t, m, "alice", "desktop")
	ctx := t.Context()
	growth, err := m.diskCommitments(ctx, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	// The importer reserves all the space left after VM growth and headroom.
	usable := growth + 32<<20
	setImportSpace(m, usable, true)
	var checks int
	check := importStorageProbe(func() {
		paths, err := filepath.Glob(filepath.Join(m.imageDirectory(""), ".importing-*", "upload.qcow2"))
		if err != nil || len(paths) != 1 {
			t.Fatalf("staged upload = %v, %v", paths, err)
		}
		var stat unix.Stat_t
		if err := unix.Stat(paths[0], &stat); err != nil {
			t.Fatal(err)
		}
		allocated := stat.Blocks * 512
		checks++
		setImportSpace(m, usable-allocated, true)
		if err := m.checkReservedStorage(ctx); err != nil {
			t.Errorf("VM admission with %d bytes already staged: %v", allocated, err)
		}
		setImportSpace(m, usable-allocated-1, true)
		if err := m.checkReservedStorage(ctx); !errors.Is(err, ErrStorageCapacity) {
			t.Errorf("VM admission one byte short: %v", err)
		}
	})
	// Check both a partial filesystem block and the complete upload before EOF.
	disk := catalogQCOW2("upload")
	const split = 65537
	input := io.MultiReader(bytes.NewReader(disk[:split]), check, bytes.NewReader(disk[split:]), check)
	if _, err := m.ImportImage(ctx, "upload.qcow2", input); err != nil {
		t.Fatal(err)
	}
	if checks != 2 {
		t.Fatalf("checked admission %d times, want 2", checks)
	}
	if err := m.checkReservedStorage(ctx); err != nil {
		t.Fatalf("VM admission after import: %v", err)
	}
}

func TestStorageImportNormalizationReservation(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	dir := t.TempDir()
	upload := filepath.Join(dir, "upload.qcow2")
	output := filepath.Join(dir, "disk.qcow2")
	const limit = 8 << 20
	setImportSpace(m, 2*limit+importMetadataBytes, true)
	if _, err := m.reserveImport(t.Context(), upload); err != nil {
		t.Fatal(err)
	}
	defer m.releaseImport()
	check := func(want int64) {
		t.Helper()
		if got := m.storage.remainingImport(); got != want {
			t.Fatalf("outstanding import reservation = %d, want %d", got, want)
		}
	}
	check(2*limit + importMetadataBytes)
	if err := os.WriteFile(upload, catalogQCOW2("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The closed input still occupies disk space, but it can no longer grow.
	m.finishImportFile(output)
	check(limit + importMetadataBytes)
	if err := os.WriteFile(output, catalogQCOW2("converted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(output, limit); err != nil {
		t.Fatal(err)
	}
	var stat unix.Stat_t
	if err := unix.Stat(output, &stat); err != nil {
		t.Fatal(err)
	}
	allocated := stat.Blocks * 512
	if allocated <= 0 || allocated >= limit {
		t.Fatalf("expected a partially allocated sparse file, got %d bytes", allocated)
	}
	check(limit + importMetadataBytes - allocated)
	m.finishImportFile("")
	check(importMetadataBytes)
}

func TestStorageImportReservesSpaceAgainstCreate(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		shared bool
		want   error
	}{
		{"shared", true, ErrStorageCapacity},
		{"separate", false, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(t, "graceful")
			setImportSpace(m, 32<<20, test.shared)
			reader, writer := io.Pipe()
			defer writer.Close()
			done := make(chan error, 1)
			go func() {
				defer reader.Close()
				_, err := m.ImportImage(t.Context(), "paused.qcow2", reader)
				done <- err
			}()
			if _, err := writer.Write(catalogQCOW2("paused")); err != nil {
				t.Fatal(err)
			}
			// The importer has reserved its staging space and is waiting for EOF.
			var createErr error
			managerComplete(t, func() error {
				_, createErr = m.Create(t.Context(), "alice", "desktop", managerTestPasswordHash())

				return nil
			})
			if !errors.Is(createErr, test.want) {
				t.Fatalf("create during upload = %v, want %v", createErr, test.want)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			managerComplete(t, func() error { return <-done })
			if test.shared {
				createManagerVM(t, m, "alice", "desktop")
			}
		})
	}
}

func TestStorageBtrfsSubvolumeReservations(t *testing.T) {
	t.Parallel()
	// Different subvolume f_fsid values, one filesystem UUID. Simulate an
	// unavailable ioctl and an independent physical pool as controls.
	for _, tc := range []struct {
		name   string
		pool   byte
		shared bool
	}{
		{"subvolumes", 1, true}, {"unavailable", 0, true}, {"independent", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(t, "graceful")
			createManagerVM(t, m, "alice", "existing")
			ctx := t.Context()
			growth, err := m.diskCommitments(ctx, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			m.config.MinFreeBytes = 1
			m.config.MaxImageUploadBytes = 1 << 30
			free := growth + importMetadataBytes + 4096 + 1
			m.storage.probe = func(path string) (storageSpace, error) {
				st := unix.Statfs_t{Type: unix.BTRFS_SUPER_MAGIC, Blocks: 1 << 30, Frsize: 1, Bavail: uint64(free)}
				st.Fsid.Val[0] = 1
				pool := byte(1)
				if filepath.Base(path) == "images" {
					st.Fsid.Val[0] = 2
					pool = tc.pool
				}
				space, probeErr := filesystemSpace(st)
				space.pool[0] = pool

				return space, probeErr
			}
			limit, err := m.reserveImport(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			defer m.releaseImport()
			if (limit == 2048) != tc.shared {
				t.Fatalf("import limit = %d, shared=%v", limit, tc.shared)
			}
			free = growth + 1
			err = m.checkReservedStorage(ctx)
			if (tc.shared && !errors.Is(err, ErrStorageCapacity)) || (!tc.shared && err != nil) {
				t.Fatalf("VM admission with outstanding import: %v", err)
			}
		})
	}
}
