package cert

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGeneratedIdentityRecoversPublication(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"partial write", "staged", "key linked", "cert linked", "both linked", "cleanup"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "state")
			if err := privateDirectory(dir); err != nil {
				t.Fatal(err)
			}
			opts := Options{StateDir: dir, Hostname: "first.example.com", ACME: step == "key linked"}
			cert, key, err := newIdentity(opts.Hostname)
			if err != nil {
				t.Fatal(err)
			}
			stagedKey, stagedCert := filepath.Join(dir, ".gateway-init.key"), filepath.Join(dir, ".gateway-init.crt")
			keyPath, certPath := filepath.Join(dir, "gateway.key"), filepath.Join(dir, "gateway.crt")
			if step == "partial write" {
				writeFile(t, stagedKey, key[:20])
			} else {
				writeFile(t, stagedKey, key)
				writeFile(t, stagedCert, cert)
			}
			linked := step != "partial write" && step != "staged"
			if linked && step != "cert linked" {
				if err := os.Link(stagedKey, keyPath); err != nil {
					t.Fatal(err)
				}
			}
			if linked && step != "key linked" {
				if err := os.Link(stagedCert, certPath); err != nil {
					t.Fatal(err)
				}
			}
			if step == "cleanup" {
				if err := os.Remove(stagedKey); err != nil {
					t.Fatal(err)
				}
			}
			m, err := New(opts)
			if err != nil {
				t.Fatal(err)
			}
			m.Close()
			if linked && (!bytes.Equal(key, readFile(t, keyPath)) || !bytes.Equal(cert, readFile(t, certPath))) {
				t.Fatal("partially published identity replaced")
			}
			for _, path := range []string{stagedKey, stagedCert} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("staging survived: %v", err)
				}
			}
		})
	}
}

func TestGeneratedIdentityRejectsUnrelatedStaging(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "state")
	if err := privateDirectory(dir); err != nil {
		t.Fatal(err)
	}
	cert, key, err := newIdentity("first.example.com")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "gateway.key")
	writeFile(t, keyPath, key)
	writeFile(t, filepath.Join(dir, ".gateway-init.key"), key)
	writeFile(t, filepath.Join(dir, ".gateway-init.crt"), cert)
	if _, err := New(Options{StateDir: dir, Hostname: "first.example.com"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unrelated file accepted: %v", err)
	}
	if !bytes.Equal(readFile(t, keyPath), key) {
		t.Fatal("unrelated key changed")
	}
	if _, err := os.Lstat(filepath.Join(dir, "gateway.crt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected certificate")
	}
}
