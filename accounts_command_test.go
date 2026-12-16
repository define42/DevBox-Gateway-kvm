package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/define42/DevBox-Gateway-kvm/internal/gateway"
)

func TestAccountsCommands(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "gateway")
	initArgs := []string{"init", "-data-dir", directory, "-user", "admin"}
	recoverArgs := []string{"recover", "-data-dir", directory, "-user", "admin"}
	var out bytes.Buffer
	run := func(args []string) error {
		out.Reset()

		return runAccounts(t.Context(), args, &out)
	}
	if err := run(recoverArgs); err == nil {
		t.Fatal("account recovery unexpectedly created a new store")
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery created state: %v", err)
	}
	if err := run(initArgs); err != nil {
		t.Fatal(err)
	}
	first := readEnrollmentCode(t, out.String())
	for path, mode := range map[string]os.FileMode{directory: 0o700, filepath.Join(directory, "accounts.db"): 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("private account state %s should have permissions %v, stat error %v", path, mode, err)
		}
	}
	path := filepath.Join(directory, "accounts.db")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(initArgs); !errors.Is(err, os.ErrExist) || out.Len() != 0 {
		t.Fatal("repeated initialization replaced a pending administrator")
	}
	if err := run(append(recoverArgs, "-online")); !errors.Is(err, os.ErrNotExist) || out.Len() != 0 {
		t.Fatal("online recovery without a listener must not fall back to offline recovery")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("rejected account command changed the account database: %v", err)
	}
	lock, err := gateway.LockStateDirectory(directory, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(recoverArgs); err == nil || out.Len() != 0 {
		t.Fatal("accepted account recovery with an active gateway")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := run(recoverArgs); err != nil {
		t.Fatal(err)
	}
	if readEnrollmentCode(t, out.String()) == first {
		t.Fatal("account recovery reused the same registration code")
	}
	if err := run([]string{"recover", "-data-dir", directory, "-user", "no_such_user"}); err == nil || out.Len() != 0 {
		t.Fatal("cannot recover an unknown account")
	}
}

type failedEnrollmentOutput func(string)

func (fail failedEnrollmentOutput) Write(p []byte) (int, error) {
	fail(string(p))

	return 0, io.ErrClosedPipe
}

func TestAccountsInitOutputFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "gateway")
	var lostCode, adminID string
	// Losing the console at the first write must leave a recoverable administrator.
	fail := failedEnrollmentOutput(func(message string) {
		lostCode = readEnrollmentCode(t, message)
		if lock, err := gateway.LockStateDirectory(dir, false); !errors.Is(err, syscall.EWOULDBLOCK) {
			if lock != nil {
				_ = lock.Close()
			}
			t.Fatalf("state directory must stay locked through enrollment output: %v", err)
		}
		accounts, err := gateway.OpenAccountsContext(ctx, dir, false)
		if err != nil {
			t.Fatal(err)
		}
		defer accounts.Close()
		admin, err := accounts.Enrollment(ctx, lostCode)
		if err != nil || !admin.IsAdmin || admin.Username != "admin" {
			t.Fatalf("administrator missing at enrollment output: %v", err)
		}
		adminID = admin.ID
	})
	err := runAccounts(ctx, []string{"init", "-data-dir", dir, "-user", "admin"}, fail)
	if !errors.Is(err, io.ErrClosedPipe) || strings.Contains(err.Error(), lostCode) {
		t.Fatal("initialization must report the output failure without disclosing the code")
	}
	var out bytes.Buffer
	if err := runAccounts(ctx, []string{"recover", "-data-dir", dir, "-user", "admin"}, &out); err != nil {
		t.Fatal(err)
	}
	accounts, err := gateway.OpenAccountsContext(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer accounts.Close()
	admin, err := accounts.Enrollment(ctx, readEnrollmentCode(t, out.String()))
	if err != nil || admin.ID != adminID || !admin.IsAdmin {
		t.Fatalf("recovery failed to issue a code for the original administrator: %v", err)
	}
	if _, err := accounts.Enrollment(ctx, lostCode); !errors.Is(err, gateway.ErrAuthentication) {
		t.Fatalf("lost enrollment code still accepted after recovery: %v", err)
	}
}

func readEnrollmentCode(t *testing.T, message string) string {
	t.Helper()
	header, code, found := strings.Cut(strings.TrimSpace(message), "\n")
	if !found || !strings.Contains(header, "10 minutes") || len(code) < 22 || strings.ContainsAny(code, " \n\t") {
		t.Fatal("missing or malformed single-use enrollment code")
	}

	return code
}

func TestAccountsUsage(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "gateway")
	for _, args := range [][]string{
		{},
		{"unknown"},
		{"init"},
		{"init", "-user", "root"},
		{"init", "-user", "admin", "extra"},
		{"init", "-online", "-user", "admin"},
		{"recover", "-user", "../wrong"},
	} {
		if len(args) != 0 {
			args = append(args, "-data-dir", dir)
		}
		if err := runAccounts(t.Context(), args, io.Discard); !errors.Is(err, errCommandUsage) {
			t.Fatalf("invalid command %q returned %v", args, err)
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid account arguments created state: %v", err)
	}
	var out bytes.Buffer
	if err := runAccounts(t.Context(), []string{"-help"}, &out); !errors.Is(err, flag.ErrHelp) ||
		!strings.Contains(out.String(), "recover") {
		t.Fatal("missing account management help")
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeRequiresExistingAccounts(t *testing.T) {
	clearServeEnvironment(t)
	directory := filepath.Join(t.TempDir(), "gateway")
	t.Setenv("DATA_ROOT_DIR", directory)
	check := func(string) error { return nil }
	err := runServeWithHostCheck(t.Context(), nil, io.Discard, check)
	if !errors.Is(err, errHostRequirements) || !strings.Contains(err.Error(), "accounts init") {
		t.Fatalf("missing accounts should require explicit setup, got %v", err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unauthorized initialization created state: %v", err)
	}
	if err := runAccounts(t.Context(), []string{"init", "-user", "admin"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	accounts, err := gateway.OpenAccounts(directory, false)
	if err != nil {
		t.Fatal(err)
	}
	defer accounts.Close()
	if _, err := accounts.ByName(t.Context(), "admin"); err != nil {
		t.Fatal(err)
	}
}
