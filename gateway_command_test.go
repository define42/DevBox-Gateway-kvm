package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/define42/DevBox-Gateway-kvm/internal/cert"
	"github.com/define42/DevBox-Gateway-kvm/internal/cloudinit"
	"github.com/define42/DevBox-Gateway-kvm/internal/gateway"
)

func TestSeedRawAndGenerated(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, data := range map[string]string{"user": "#cloud-config\nusers: []\n", "meta": "instance-id: stable-test\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw := filepath.Join(dir, "raw.iso")
	rawArgs := []string{"-out", raw, "-user-data", filepath.Join(dir, "user"), "-meta-data", filepath.Join(dir, "meta")}
	if err := runSeed(rawArgs, strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := cloudinit.ValidateISO(raw); err != nil {
		t.Fatal(err)
	}
	generated := filepath.Join(dir, "desktop.iso")
	generatedArgs := []string{"-out", generated, "-user", "rocky", "-password-stdin"}
	if err := runSeed(generatedArgs, strings.NewReader("test-desktop-password\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := cloudinit.ValidateISO(generated); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(generated + ".credentials.json")
	if err != nil {
		t.Fatal(err)
	}
	var credential localCredential
	if err := json.Unmarshal(data, &credential); err != nil {
		t.Fatal(err)
	}
	if credential.Username != "rocky" || credential.Password != "test-desktop-password" {
		t.Fatal("incorrect generated credentials")
	}
}

func TestPublishFailurePreservesExistingFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	existing := filepath.Join(dir, "exists")
	if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(dir, "credentials")
	credential := localCredential{Username: "test", Password: "secret"}
	err := publishWithCredentials(existing, []byte("replace"), credentials, credential, io.Discard)
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(credentials); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("credentials left after failure: %v", err)
	}
	data, err := os.ReadFile(existing)
	if err != nil || string(data) != "keep" {
		t.Fatal("existing file changed")
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestGatewayCommandRejectsUnsafeConfiguration(t *testing.T) {
	clearServeEnvironment(t)
	for _, args := range [][]string{
		{"-fido-attestation-ca", "roots.pem"},
		{"-fido-allowed-aaguids", "11111111-2222-3333-4444-555555555555"},
		{"unexpected"},
	} {
		if err := runServe(context.Background(), args, io.Discard); !errors.Is(err, errCommandUsage) {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for _, password := range []string{"short\n", strings.Repeat("a", 73), "test-password\nnext"} {
		if _, err := commandPassword(true, strings.NewReader(password)); !errors.Is(err, errCommandUsage) {
			t.Fatalf("invalid password accepted: %v", err)
		}
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeRejectsLockedStateBeforeAccountsAndTLS(t *testing.T) {
	clearServeEnvironment(t)
	ctx := t.Context()
	rejectLocked := func(dir string) {
		t.Helper()
		lock, err := gateway.LockStateDirectory(dir, true)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		args := []string{"-state", dir, "-public-address", "other.example.com:8443"}
		err = runServeWithHostCheck(ctx, args, io.Discard, func(string) error { return nil })
		if !errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, errHostRequirements) {
			t.Errorf("expected state lock contention, got %v", err)
		}
	}

	// A lock held during first setup must win over a missing accounts.db.
	dir := filepath.Join(t.TempDir(), "gateway")
	rejectLocked(dir)
	if err := runAccounts(ctx, []string{"init", "-data-dir", dir, "-user", "admin"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	// The conflicting hostname would normally renew the generated certificate.
	config := gateway.Config{PublicAddress: "gateway.example.com:8443"}
	if err := serveIdentity(dir, &config, cert.Options{}); err != nil {
		t.Fatal(err)
	}
	defer config.TLSManager.Close()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		return data
	}
	before := make(map[string][]byte)
	for _, name := range []string{"gateway.crt", "gateway.key", "accounts.db"} {
		before[name] = read(name)
	}
	rejectLocked(dir)
	for name, original := range before {
		if !bytes.Equal(read(name), original) {
			t.Errorf("rejected startup changed %s", name)
		}
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeReleasesStateOnStartupError(t *testing.T) {
	clearServeEnvironment(t)
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "gateway")
	if err := runAccounts(ctx, []string{"init", "-data-dir", dir, "-user", "admin"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_ROOT_DIR", dir)
	check := func(string) error { return nil }
	// Fail first during TLS setup and then during manager construction.
	args := []string{"-tls-cert", "only.crt"}
	if err := runServeWithHostCheck(ctx, args, io.Discard, check); !errors.Is(err, errCommandUsage) {
		t.Fatalf("expected incomplete TLS configuration, got %v", err)
	}
	args = []string{"-image", filepath.Join(dir, "missing.qcow2")}
	if err := runServeWithHostCheck(ctx, args, io.Discard, check); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing base image, got %v", err)
	}
	lock, err := gateway.LockStateDirectory(dir, false)
	if err != nil {
		t.Fatalf("failed startup retained the state lock: %v", err)
	}
	defer lock.Close()
}

func TestLocalTLSIdentityPersists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := gateway.Config{ListenAddr: "127.0.0.1:8443", PublicAddress: "localhost:8443"}
	if err := serveIdentity(dir, &config, cert.Options{ACMECA: "production"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "gateway.key"))
	if err != nil {
		t.Fatal(err)
	}
	config.TLSManager.Close()
	if err := serveIdentity(dir, &config, cert.Options{ACMECA: "production"}); err != nil {
		t.Fatal(err)
	}
	defer config.TLSManager.Close()
	after, err := os.ReadFile(filepath.Join(dir, "gateway.key"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("TLS identity changed")
	}
}

func TestRemoteTLSIdentityGenerated(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := gateway.Config{ListenAddr: "0.0.0.0:8443", PublicAddress: "gateway.example.com:8443"}
	if err := serveIdentity(dir, &config, cert.Options{ACMECA: "production"}); err != nil {
		t.Fatalf("generate remote self-signed identity: %v", err)
	}
	defer config.TLSManager.Close()
	if config.TLSManager == nil {
		t.Fatal("no TLS manager configured")
	}
}

func TestGatewayTLSModesRejectConflicts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, certificate, key string
		acme                   bool
	}{
		{name: "missing key", certificate: "server.crt"},
		{name: "missing certificate", key: "server.key"},
		{name: "static and ACME", certificate: "server.crt", key: "server.key", acme: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			config := gateway.Config{PublicAddress: "gateway.example.com:443", CertFile: test.certificate, KeyFile: test.key}
			if err := serveIdentity(t.TempDir(), &config, cert.Options{ACME: test.acme}); !errors.Is(err, errCommandUsage) {
				t.Fatalf("invalid TLS mode accepted: %v", err)
			}
		})
	}
}

//nolint:paralleltest // clearServeEnvironment changes the process environment.
func TestServeHelpDoesNotRequireHostSupport(t *testing.T) {
	clearServeEnvironment(t)
	var output bytes.Buffer
	check := func(string) error {
		t.Fatal("help must not probe host requirements")

		return errHostRequirements
	}
	err := runServeWithHostCheck(t.Context(), []string{"-help"}, &output, check)
	if !errors.Is(err, flag.ErrHelp) || !strings.Contains(output.String(), "Usage: devbox-kvm serve") {
		t.Fatalf("help failed: %v, output %q", err, output.String())
	}
}
