package gateway

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Independent reference from libargon2's argon2id_hash_encoded with the
// UTF-8 password below, salt "demo-argon2id-v1" and a 32-byte output.
const (
	vmTestInput = "  æble 🍎 & kaffe  "
	vmTestHash  = "$argon2id$v=19$m=19456,t=2,p=1$ZGVtby1hcmdvbjJpZC12MQ$6Blyxyy3VMd8vzHhsFxFLTW4qc9V9TSCFd1+rr7xzek"
)

func TestVMAccessArgon2id(t *testing.T) {
	t.Parallel()
	if !checkRDPPassword(vmTestHash, vmTestInput) || checkRDPPassword(vmTestHash, strings.TrimSpace(vmTestInput)) {
		t.Fatal("reference verifier must match the exact UTF-8 password")
	}
	first, second := vmTestVerifier(t, vmTestInput), vmTestVerifier(t, vmTestInput)
	if first == second || !checkRDPPassword(first, vmTestInput) || !checkRDPPassword(second, vmTestInput) {
		t.Fatal("expected independently salted Argon2id verifiers")
	}

	// The padding-bit cases change only unused bits in the last Base64
	// symbol. Non-strict decoding would yield the same salt or key.
	for name, pair := range map[string][2]string{
		"algorithm":         {"argon2id", "argon2i"},
		"version":           {"v=19", "v=16"},
		"memory":            {"m=19456", "m=19457"},
		"iterations":        {"t=2", "t=3"},
		"parallelism":       {"p=1", "p=2"},
		"separator":         {"MQ$", "MQ."},
		"salt length":       {"MQ$", "M$"},
		"salt alphabet":     {"MQ$", "!Q$"},
		"salt padding bits": {"MQ$", "MR$"},
		"hash alphabet":     {"zek", "z!k"},
		"hash padding bits": {"zek", "zel"},
		"padded hash":       {"zek", "zek="},
		"trailing data":     {"zek", "zek$abc"},
	} {
		if checkRDPPassword(strings.Replace(vmTestHash, pair[0], pair[1], 1), vmTestInput) {
			t.Errorf("accepted malformed verifier: %s", name)
		}
	}
}

func vmTestVerifier(t *testing.T, password string) string {
	t.Helper()
	hash, err := rdpPasswordHash(password)
	if err != nil {
		t.Fatal(err)
	}

	return hash
}

func vmTestSession(account Account) browserSession {
	return browserSession{owner: account.Username, subject: account.ID, version: account.Version, IsAdmin: account.IsAdmin}
}

func TestVMAccessIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a := testAccountStore(t, filepath.Join(t.TempDir(), "state"), true)
	admin := enrollStoreUser(t, a, Account{}, "operator", 1)
	alice := enrollStoreUser(t, a, admin, "alice", 3)
	sess := vmTestSession(alice)
	first, second := VM{ID: "one", Owner: alice.Username}, VM{ID: "two", Owner: alice.Username}
	access := vmAccess{subject: alice.ID, version: alice.Version, hash: vmTestHash}
	if err := a.bindVM(ctx, first, access); err != nil {
		t.Fatal(err)
	}
	access.hash = vmTestVerifier(t, "second desktop test")
	if err := a.bindVM(ctx, second, access); err != nil {
		t.Fatal(err)
	}
	if err := a.bindVM(ctx, first, access); err == nil {
		t.Fatal("overwrote an existing verifier on creation")
	}
	if err := a.bindVM(ctx, VM{ID: "other", Owner: admin.Username}, access); !errors.Is(err, ErrAuthentication) {
		t.Fatal("bound a VM to the wrong account")
	}
	if err := a.checkVM(ctx, VM{ID: first.ID, Owner: admin.Username}); !errors.Is(err, ErrAuthentication) {
		t.Fatal("VM metadata overrode the account owner")
	}
	if err := a.resetRDP(ctx, vmTestSession(admin), first.ID, access.hash); !errors.Is(err, ErrAuthentication) {
		t.Fatal("administrator reset another owner's RDP password")
	}

	c := rdpCredentials{Username: sess.owner, Password: vmTestInput}
	if err := a.verifyRDP(ctx, sess, first.ID, c); err != nil {
		t.Fatal(err)
	}
	if err := a.verifyRDP(ctx, sess, second.ID, c); !errors.Is(err, ErrAuthentication) {
		t.Fatal("same owner's password from a different desktop was accepted")
	}
	c.Username = admin.Username
	for _, wrong := range []browserSession{sess, vmTestSession(admin)} {
		if err := a.verifyRDP(ctx, wrong, first.ID, c); !errors.Is(err, ErrAuthentication) {
			t.Fatal("incorrect username or administrator's session authorized another user's desktop")
		}
	}
	c.Username = sess.owner
	for _, disabled := range []bool{true, false} {
		if err := a.SetDisabled(ctx, admin, alice.ID, disabled); err != nil {
			t.Fatal(err)
		}
		if err := a.verifyRDP(ctx, sess, first.ID, c); !errors.Is(err, ErrAuthentication) {
			t.Fatal("stale session verified after account status changed")
		}
		if err := a.resetRDP(ctx, sess, first.ID, access.hash); !errors.Is(err, ErrAuthentication) {
			t.Fatal("stale session changed the RDP password")
		}
	}
}

func vmTestManager(t *testing.T, cfg ManagerConfig) *Manager {
	t.Helper()
	m, err := NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})

	return m
}

func TestVMAccessLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := managerTestConfig(t)
	cfg.Accounts = testAccountStore(t, cfg.DataDir, true)
	alice := enrollStoreUser(t, cfg.Accounts, Account{}, "alice", 1)
	m := vmTestManager(t, cfg)
	s := &Server{
		config: Config{
			PublicAddress: "gateway.test:443", Backend: m, Accounts: cfg.Accounts,
			SessionTTL: time.Hour, MaxSessions: 1,
		},
		store: newSessionStore(), authSlots: make(chan struct{}, 1),
	}
	raw, err := s.newLoginSession(alice, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	_, sess, ok := s.store.session(raw, "127.0.0.1")
	if !ok {
		t.Fatal("missing account session")
	}
	form := desktopForm(sess.csrf, "desktop", DefaultImageID, vmTestInput)
	if w := webRequest(s, http.MethodPost, "/vms", raw, form); w.Code != http.StatusSeeOther {
		t.Fatalf("create returned %d", w.Code)
	}
	list, err := m.List(ctx, alice.Username)
	if err != nil || len(list) != 1 {
		t.Fatalf("created desktops: %d, %v", len(list), err)
	}
	vm := list[0]
	checkVMAccessFiles(t, m, vm, sess)
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if err = cfg.Accounts.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Accounts = testAccountStore(t, cfg.DataDir, false)
	reopened := vmTestManager(t, cfg)
	checkVMPasswordReset(t, reopened, vm, sess)
	if err = reopened.Delete(ctx, alice.Username, vm.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = cfg.Accounts.vmHash(ctx, sess, vm.ID); !errors.Is(err, ErrAuthentication) {
		t.Fatal("deleted desktop retained an RDP verifier")
	}
}

func checkVMAccessFiles(t *testing.T, m *Manager, vm VM, sess browserSession) {
	t.Helper()
	hash, err := m.config.Accounts.vmHash(t.Context(), sess, vm.ID)
	if err != nil || !checkRDPPassword(hash, vmTestInput) {
		t.Fatal("creation did not persist an independent Argon2id verifier")
	}
	for _, name := range []string{"vm.json", "seed.iso"} {
		data, err := os.ReadFile(filepath.Join(m.directory(vm.ID), name))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(vmTestInput)) || bytes.Contains(data, []byte(hash)) {
			t.Fatalf("RDP secret leaked into %s", name)
		}
		if bytes.Contains(data, []byte("hashed_passwd: $6$")) != (name == "seed.iso") {
			t.Fatal("expected a SHA-512 crypt password in the Linux seed only")
		}
	}
}

func checkVMPasswordReset(t *testing.T, m *Manager, vm VM, sess browserSession) {
	t.Helper()
	ctx := t.Context()
	a := m.config.Accounts
	seed := filepath.Join(m.directory(vm.ID), "seed.iso")
	before, err := os.ReadFile(seed)
	if err != nil {
		t.Fatal(err)
	}
	c := rdpCredentials{Username: sess.owner, Password: vmTestInput}
	if err := a.verifyRDP(ctx, sess, vm.ID, c); err != nil {
		t.Fatalf("persisted credentials: %v", err)
	}
	const replacement = "replacement password"
	if err := a.resetRDP(ctx, sess, vm.ID, vmTestVerifier(t, replacement)); err != nil {
		t.Fatal(err)
	}
	if err := a.verifyRDP(ctx, sess, vm.ID, c); !errors.Is(err, ErrAuthentication) {
		t.Fatal("old RDP password still works")
	}
	c.Password = replacement
	if err := a.verifyRDP(ctx, sess, vm.ID, c); err != nil {
		t.Fatalf("new RDP password rejected: %v", err)
	}
	if after, err := os.ReadFile(seed); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("RDP reset changed the Linux seed: %v", err)
	}
}

func TestVMAccessCreationRollbackAndUnboundStartup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := managerTestConfig(t)
	cfg.Accounts = testAccountStore(t, cfg.DataDir, true)
	alice := enrollStoreUser(t, cfg.Accounts, Account{}, "alice", 1)
	m := vmTestManager(t, cfg)
	guestHash, err := GuestPasswordHash(vmTestInput)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Create(ctx, alice.Username, "desktop", guestHash); !errors.Is(err, ErrAuthentication) {
		t.Fatal("creation without account binding succeeded")
	}
	creator := accountCreator{manager: m, access: vmAccess{subject: alice.ID, version: alice.Version, hash: vmTestHash}}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err = creator.CreateWithProgress(canceled, alice.Username, "desktop", guestHash, DefaultImageID,
		func(p CreateProgress) {
			if p.Phase == "finalizing" {
				cancel()
			}
		})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel creation: %v", err)
	}
	var count int
	err = cfg.Accounts.db.QueryRowContext(ctx, "SELECT count(*) FROM vm_access").Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("canceled creation left %d bindings: %v", count, err)
	}
	vm, err := creator.CreateWithProgress(ctx, alice.Username, "desktop", guestHash, DefaultImageID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if err = cfg.Accounts.forgetVM(ctx, vm.ID); err != nil {
		t.Fatal(err)
	}
	if reopened, openErr := NewManager(cfg); !errors.Is(openErr, ErrInvalid) {
		if reopened != nil {
			_ = reopened.Close()
		}
		t.Fatalf("startup with an unbound desktop: %v", openErr)
	}
}

func TestVMAccessDurableMarkers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := managerTestConfig(t)
	cfg.Accounts = testAccountStore(t, cfg.DataDir, true)
	alice := enrollStoreUser(t, cfg.Accounts, Account{}, "alice", 1)
	sess := vmTestSession(alice)
	m := vmTestManager(t, cfg)
	creator := accountCreator{manager: m, access: vmAccess{subject: alice.ID, version: alice.Version, hash: vmTestHash}}
	guestHash, err := GuestPasswordHash(vmTestInput)
	if err != nil {
		t.Fatal(err)
	}
	checkVMCreationSync(t, creator, sess, guestHash)
	vm, err := creator.CreateWithProgress(ctx, alice.Username, "desktop", guestHash, DefaultImageID, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Until the deletion marker is durable, a crash could restore the live
	// VM. Its hash must still be there, even though it has left inventory.
	m.vmFS = vmFaultFilesystem{syncDirectory: func(string) error { return syscall.EIO }, removeAll: os.RemoveAll}
	if err = m.Delete(ctx, alice.Username, vm.ID); !errors.Is(err, syscall.EIO) {
		t.Fatalf("deletion sync: %v", err)
	}
	if _, err = m.GetAny(ctx, vm.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("desktop remained visible after staged deletion")
	}
	if hash, hashErr := cfg.Accounts.vmHash(ctx, sess, vm.ID); hashErr != nil || hash != vmTestHash {
		t.Fatalf("lost verifier before persisting deletion intent: %v", hashErr)
	}
	staged := filepath.Join(cfg.DataDir, "vms", ".deleting-"+vm.ID)
	if _, err = os.Stat(staged); err != nil {
		t.Fatalf("missing deletion marker: %v", err)
	}
	reopenDeletionTestManager(t, m)
	if _, err = cfg.Accounts.vmHash(ctx, sess, vm.ID); !errors.Is(err, ErrAuthentication) {
		t.Fatal("restart retained the deleted VM's verifier")
	}
	if _, err = os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restart did not finish deletion: %v", err)
	}
}

func checkVMCreationSync(t *testing.T, creator accountCreator, sess browserSession, guestHash string) {
	t.Helper()
	// The first sync must persist the creation marker before the verifier
	// is committed. A failed sync cannot leave a binding in the database.
	creator.manager.vmFS = vmFaultFilesystem{
		syncDirectory: func(root string) error {
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), ".creating-") {
				t.Fatalf("expected a pending creation marker before storing the verifier: %v", err)
			}
			id := strings.TrimPrefix(entries[0].Name(), ".creating-")
			_, err = creator.manager.config.Accounts.vmHash(t.Context(), sess, id)
			if !errors.Is(err, ErrAuthentication) {
				t.Fatal("verifier persisted before creation marker")
			}

			return syscall.EIO
		},
		removeAll: os.RemoveAll,
	}
	_, err := creator.CreateWithProgress(t.Context(), sess.owner, "desktop", guestHash, DefaultImageID, nil)
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("creation sync: %v", err)
	}
	creator.manager.vmFS = nil
}
