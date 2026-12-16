package gateway

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalRecoveryRevokesOnlyTarget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), strings.Repeat("x", 115))
	store := testAccountStore(t, dir, true)
	admin := enrollStoreUser(t, store, Account{}, "admin", 1)
	user := enrollStoreUser(t, store, admin, "alice", 4)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	state, err := OpenGatewayState(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	m, err := state.NewManager(ManagerConfig{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := &Server{store: newSessionStore(), config: Config{
		Backend: m, Accounts: m.Accounts(), SessionTTL: time.Hour, MaxSessions: 4,
	}}
	const ip = "127.0.0.1"
	adminToken, err := s.newLoginSession(admin, ip)
	if err != nil {
		t.Fatal(err)
	}
	userToken, err := s.newLoginSession(user, ip)
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := s.store.session(userToken, ip)
	grant, err := s.store.grant(key, "vm")
	if err != nil {
		t.Fatal(err)
	}
	lease, _, _, release, ok := s.store.pendingGrant(ctx, grant, ip)
	if !ok {
		t.Fatal("missing connection")
	}
	defer release()
	path, closeDir, err := recoveryPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDir()
	abandoned, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	abandoned.SetUnlinkOnClose(false)
	if err := abandoned.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	} //nolint:gosec // Simulate exit before chmod.
	stop, err := s.startRecovery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if code, err := RecoverOnline(ctx, dir, "absent"); err == nil || code != "" {
		t.Fatal("unknown user recovered")
	}
	code, err := RecoverOnline(ctx, dir, user.Username)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := m.Accounts().Enrollment(ctx, code)
	if err != nil || pending.ID != user.ID || pending.Active() || pending.Version <= user.Version {
		t.Fatalf("bad recovery state: %v", err)
	}
	if _, _, ok := s.store.session(userToken, ip); ok || lease.Err() == nil || s.store.claimGrant(grant, ip) {
		t.Fatal("previous access still active")
	}
	if _, _, ok := s.store.session(adminToken, ip); !ok {
		t.Fatal("other user disconnected")
	}
	again, err := RecoverOnline(ctx, dir, user.Username)
	if err != nil || code == again {
		t.Fatal("unable to reissue lost code")
	}
	if _, err := m.Accounts().Enrollment(ctx, code); err == nil {
		t.Fatal("old code valid")
	}
}

func TestLocalRecoveryProtectsExistingFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "recovery.sock")
	if err := os.WriteFile(path, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := new(Server).listenRecovery(t.Context(), path); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "file" {
		t.Fatal("replaced existing file")
	}
}
