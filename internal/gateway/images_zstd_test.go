package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func compressTestImage(t *testing.T, data []byte, opts ...zstd.EOption) []byte {
	t.Helper()
	encoder, err := zstd.NewWriter(nil, opts...)
	if err != nil {
		t.Fatal(err)
	}
	output := encoder.EncodeAll(data, nil)
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}

	return output
}

func TestAdminUploadZstdImage(t *testing.T) {
	t.Parallel()
	s, _, raw, sess := adminFixture(t)
	m := newTestManager(t, "graceful")
	s.config.Backend = m
	disk := catalogQCOW2("uploaded via Zstandard")
	archive := compressTestImage(t, disk)
	const name = "Rocky.qcow2.ZST"
	request := func(data []byte, extra, truncate bool, status int) string {
		t.Helper()
		result := uploadNamedImage(t, s, raw, sess.csrf, name, data, extra, truncate)
		if result.Code != status {
			t.Fatalf("upload status = %d, want %d (%s)", result.Code, status, result.Body.String())
		}

		return result.Body.String()
	}
	request(archive, true, false, http.StatusBadRequest)
	request(archive, false, true, http.StatusBadRequest)
	message := request(archive[:len(archive)-1], false, false, http.StatusBadRequest)
	if !strings.Contains(message, ".qcow2.zst") {
		t.Fatalf("missing archive advice: %s", message)
	}
	m.config.MaxImageUploadBytes = int64(len(disk) - 1)
	request(archive, false, false, http.StatusRequestEntityTooLarge)
	m.config.MaxImageUploadBytes = int64(len(disk))
	request(archive, false, false, http.StatusSeeOther)
	images, err := m.Images(t.Context())
	if err != nil || len(images) != 2 || images[1].Name != "Rocky.qcow2" {
		t.Fatalf("catalog: %+v, %v", images, err)
	}
	saved, err := os.ReadFile(filepath.Join(m.imageDirectory(images[1].ID), "disk.qcow2"))
	if err != nil || !bytes.Equal(saved, disk) {
		t.Fatalf("expanded disk changed: %v", err)
	}
	result := uploadRequest(t, s, raw, sess.csrf, disk, false, false)
	if result.Code != http.StatusConflict {
		t.Fatalf("duplicate uncompressed upload status = %d", result.Code)
	}
}

func TestImageCatalogZstdFailures(t *testing.T) {
	t.Parallel()
	disk := catalogQCOW2("marker")
	archive := compressTestImage(t, disk)
	corrupt := bytes.Clone(archive)
	corrupt[len(corrupt)-1] ^= 1
	padded := compressTestImage(t, disk, zstd.WithEncoderPadding(len(disk)+1))
	// An empty frame advertising a 128 MiB history window.
	largeWindow := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 0x88, 1, 0, 0}
	for _, tc := range []struct {
		name string
		data []byte
		want error
	}{
		{"uncompressed", disk, errInvalidZstdImage},
		{"checksum", corrupt, errInvalidZstdImage},
		{"window limit", largeWindow, zstd.ErrWindowSizeExceeded},
		{"trailing data", append(bytes.Clone(archive), 1, 2), errInvalidZstdImage},
		{"invalid disk", compressTestImage(t, []byte("not QCOW2")), ErrInvalid},
		{"archive limit", padded, ErrImageTooLarge},
		{"expanded limit across frames", bytes.Repeat(archive, 2), ErrImageTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newTestManager(t, "graceful")
			m.config.MaxImageUploadBytes = int64(len(disk))
			_, err := m.ImportImage(t.Context(), "test.qcow2.zst", bytes.NewReader(tc.data))
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			entries, err := os.ReadDir(filepath.Join(m.config.DataDir, "images"))
			if err != nil || len(entries) != 0 {
				t.Fatalf("failed import left files: %v, %v", entries, err)
			}
		})
	}
}

func TestImageCatalogZstdCancellation(t *testing.T) {
	t.Parallel()
	m := newTestManager(t, "graceful")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	archive := compressTestImage(t, catalogQCOW2("cancelled"))
	input := &imageCancelReader{reader: bytes.NewReader(archive), cancel: cancel}
	_, err := m.ImportImage(ctx, "cancel.qcow2.zst", input)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled import returned %v", err)
	}
}

// Check the staging file when the importer asks for the next frame, before EOF.
type imageUploadProbe struct {
	t    *testing.T
	path string
}

func (p imageUploadProbe) Read([]byte) (int, error) {
	p.t.Helper()
	info, err := os.Stat(p.path)
	if err != nil || info.Size() == 0 {
		p.t.Fatalf("no decompressed data before second frame: %v", err)
	}

	return 0, io.EOF
}

func TestZstdImageUploadStreams(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "upload.qcow2")
	disk := catalogQCOW2("streamed")
	mid := len(disk) / 2
	input := io.MultiReader(
		bytes.NewReader(compressTestImage(t, disk[:mid])),
		imageUploadProbe{t: t, path: path},
		bytes.NewReader(compressTestImage(t, disk[mid:])),
	)
	if err := saveZstdImageUpload(t.Context(), path, input, int64(len(disk))); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, disk) {
		t.Fatalf("streamed disk changed: %v", err)
	}
}
