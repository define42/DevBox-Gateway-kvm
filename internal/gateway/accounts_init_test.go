package gateway

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func lockedAccountsDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state ? # &")
	lock, err := LockStateDirectory(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})

	return dir
}

func TestInitAccountsRetryAfterInterruption(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"schema", "bootstrap"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dir := lockedAccountsDir(t)
			// Leave exactly the staged database a stopped initializer would leave.
			store, err := openAccountsFile(ctx, dir, stagedAccountsFilename, true)
			if err != nil {
				t.Fatal(err)
			}
			var lostCode string
			if step == "bootstrap" {
				lostCode, err = store.Bootstrap(ctx, "first")
			}
			if err := errors.Join(err, store.Close()); err != nil {
				t.Fatal(err)
			}
			staged := filepath.Join(dir, stagedAccountsFilename)
			if err := os.WriteFile(staged+"-journal", []byte("interrupted"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenAccounts(dir, false); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unfinished setup visible to serve: %v", err)
			}
			code, err := InitAccounts(ctx, dir, "admin")
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{staged, staged + "-journal"} {
				if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("staging file retained: %s (%v)", name, err)
				}
			}
			published := testAccountStore(t, dir, false)
			admin, err := published.Enrollment(ctx, code)
			if err != nil || !admin.IsAdmin || admin.Username != "admin" {
				t.Fatalf("missing first administrator: %v", err)
			}
			if lostCode != "" {
				if _, err := published.Enrollment(ctx, lostCode); !errors.Is(err, ErrAuthentication) {
					t.Fatalf("abandoned code accepted: %v", err)
				}
			}
		})
	}
}

func TestInitAccountsProtectsExistingFiles(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		path string
		link func(string, string) error
		want error
	}{
		{"staging symlink", stagedAccountsFilename, os.Symlink, ErrInvalid},
		{"staging hard link", stagedAccountsFilename, os.Link, ErrInvalid},
		{"orphan live journal", accountsFilename + "-journal", nil, ErrConflict},
		{"orphan live WAL", accountsFilename + "-wal", nil, ErrConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dir := lockedAccountsDir(t)
			path := filepath.Join(dir, test.path)
			target := path
			if test.link != nil {
				target = filepath.Join(dir, "unrelated")
			}
			if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			if test.link != nil {
				if err := test.link(target, path); err != nil {
					t.Fatal(err)
				}
			}
			if code, err := InitAccounts(t.Context(), dir, "admin"); !errors.Is(err, test.want) || code != "" {
				t.Fatalf("unexpected initialization result: %v", err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
				t.Fatalf("existing file changed: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, accountsFilename)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed initialization published a database: %v", err)
			}
			if test.link == nil {
				if _, err := os.Lstat(filepath.Join(dir, stagedAccountsFilename)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed initialization left a staged database: %v", err)
				}
			}
		})
	}
}

func TestPublishAccountsCancellationAndNoReplace(t *testing.T) {
	t.Parallel()
	dir := lockedAccountsDir(t)
	staged := filepath.Join(dir, stagedAccountsFilename)
	final := filepath.Join(dir, accountsFilename)
	if err := os.WriteFile(staged, []byte("staged"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := publishAccounts(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled publication: %v", err)
	}
	if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled setup published a database: %v", err)
	}
	// A destination that appears after the initial check must also be safe.
	if err := os.WriteFile(final, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishAccounts(t.Context(), dir); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publishing over an existing store: %v", err)
	}
	if data, err := os.ReadFile(final); err != nil || string(data) != "original" {
		t.Fatalf("replaced existing store: %v", err)
	}
}
