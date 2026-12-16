package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

func testAccountStore(t *testing.T, dir string, initialize bool) *Accounts {
	t.Helper()
	store, err := OpenAccounts(dir, initialize)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})

	return store
}

func accountStoreKey(id byte) webauthn.Credential {
	return webauthn.Credential{
		ID: []byte{id}, PublicKey: []byte{id, 1},
		Flags: webauthn.CredentialFlags{UserPresent: true, UserVerified: true},
	}
}

func enrollStoreUser(t *testing.T, a *Accounts, actor Account, name string, first byte) Account {
	t.Helper()
	ctx := t.Context()
	var code string
	var err error
	if actor.ID == "" {
		code, err = a.Bootstrap(ctx, name)
	} else {
		code, err = a.Invite(ctx, actor, name, false)
	}
	if err != nil {
		t.Fatal(err)
	}
	nextID := first
	for code != "" {
		pending, lookupErr := a.Enrollment(ctx, code)
		if lookupErr != nil || pending.Active() || nextID > first+1 {
			t.Fatalf("unexpected enrollment state: %v", lookupErr)
		}
		code, err = a.AddKey(ctx, pending.ID, code, pending.Version, accountStoreKey(nextID))
		if err != nil {
			t.Fatal(err)
		}
		nextID++
	}
	active, err := a.ByName(ctx, name)
	if err != nil || !active.Active() {
		t.Fatalf("activation: %v", err)
	}

	return active
}

func TestAccountStoreCanceledInitialization(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := OpenAccountsContext(ctx, dir, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled initialization: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "accounts.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled initialization created a database: %v", err)
	}
}

func TestAccountStorePrivateInitialization(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	dir := filepath.Join(base, "data ? # &")
	path := filepath.Join(dir, "accounts.db")
	if _, err := OpenAccounts(dir, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing database: %v", err)
	}
	a := testAccountStore(t, dir, true)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private database: %v", err)
	}
	if _, err = OpenAccounts(dir, true); !errors.Is(err, os.ErrExist) {
		t.Fatalf("initialized twice: %v", err)
	}
	if err = a.BindRP(ctx, "gateway.example"); err != nil {
		t.Fatal(err)
	}
	admin := enrollStoreUser(t, a, Account{}, "operator", 1)
	if err = a.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := testAccountStore(t, dir, false)
	if err = reopened.BindRP(ctx, "gateway.example"); err != nil {
		t.Fatal(err)
	}
	if err = reopened.BindRP(ctx, "elsewhere.example"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("changed RP: %v", err)
	}
	reloaded, err := reopened.ByID(ctx, admin.ID)
	if err != nil || !reloaded.Active() || !reloaded.IsAdmin || reloaded.Username != "operator" ||
		len(reloaded.Credentials) != 2 || !reloaded.Credentials[0].Flags.UserVerified ||
		!bytes.Equal(admin.WebAuthnID(), reloaded.WebAuthnID()) {
		t.Fatalf("account did not survive reopen: %v", err)
	}
	if err = reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err = OpenAccounts(dir, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("shared file: %v", err)
	}
	if err = os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err = OpenAccounts(dir, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("hard link: %v", err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(path+".link", path); err != nil {
		t.Fatal(err)
	}
	if _, err = OpenAccounts(dir, false); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestAccountStoreEnrollmentAndAdminBackup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	a := testAccountStore(t, dir, true)
	if _, err := a.Bootstrap(ctx, "root"); !errors.Is(err, ErrInvalid) {
		t.Fatal("reserved user accepted")
	}
	if _, err := a.Invite(ctx, Account{}, "user", false); !errors.Is(err, ErrAuthentication) {
		t.Fatal("empty browser actor could invite a regular account")
	}
	if _, err := a.Invite(ctx, Account{}, "operator", true); !errors.Is(err, ErrAuthentication) {
		t.Fatal("empty browser actor could bootstrap an administrator")
	}
	before := time.Now()
	code, err := a.Bootstrap(ctx, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Bootstrap(ctx, "other"); !errors.Is(err, ErrConflict) {
		t.Fatal("repeat bootstrap accepted")
	}
	pending, err := a.Enrollment(ctx, code)
	if err != nil || pending.Active() || len(pending.ID) != 32 {
		t.Fatalf("initial invite: %v", err)
	}
	digest := sha256.Sum256([]byte(code))
	checkInviteDigest(t, a, digest, before)
	one := accountStoreKey(1)
	second, err := a.AddKeyDigest(ctx, pending.ID, digest[:], pending.Version, one)
	if err != nil || second == code || second == "" {
		t.Fatalf("no second invitation: %v", err)
	}
	if _, err = a.Enrollment(ctx, code); !errors.Is(err, ErrAuthentication) {
		t.Fatal("spent code accepted")
	}
	if _, err = a.AddKey(ctx, pending.ID, code, pending.Version, accountStoreKey(2)); !errors.Is(err, ErrAuthentication) {
		t.Fatal("concurrent first flow allowed to complete twice")
	}
	if _, err = a.Invite(ctx, pending, "other", true); !errors.Is(err, ErrAuthentication) {
		t.Fatal("admin with one key could invite")
	}
	if _, err = a.AddKey(ctx, pending.ID, second, pending.Version, one); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate key counted as backup")
	}
	one.ID = []byte{9}
	if _, err = a.AddKey(ctx, pending.ID, second, pending.Version, one); !errors.Is(err, ErrConflict) {
		t.Fatal("same public key counted as backup")
	}
	if _, err = a.db.ExecContext(ctx, "UPDATE account_invites SET expires=0"); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Enrollment(ctx, second); !errors.Is(err, ErrAuthentication) {
		t.Fatal("expired code accepted")
	}
	_, err = a.AddKey(ctx, pending.ID, second, pending.Version, accountStoreKey(2))
	if !errors.Is(err, ErrAuthentication) {
		t.Fatal("accepted after expiry during registration")
	}
	replacement, err := a.RecoverLocal(ctx, pending.ID)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := a.Enrollment(ctx, replacement)
	if err != nil || restarted.Version == pending.Version || len(restarted.Credentials) != 0 || restarted.Active() {
		t.Fatalf("local recovery failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "accounts.db"))
	if err != nil || bytes.Contains(data, []byte(code)) || bytes.Contains(data, []byte(second)) ||
		bytes.Contains(data, []byte(replacement)) {
		t.Fatalf("plaintext invitation in store or read failure: %v", err)
	}
}

func TestAccountStoreLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a := testAccountStore(t, filepath.Join(t.TempDir(), "state"), true)
	admin := enrollStoreUser(t, a, Account{}, "operator", 1)
	ordinary := enrollStoreUser(t, a, admin, "alice", 3)
	checkStorePrivileges(t, a, admin, ordinary)
	if _, err := a.AddKey(ctx, ordinary.ID, "", ordinary.Version, accountStoreKey(4)); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveKey(ctx, ordinary, admin.Credentials[0].ID); !errors.Is(err, ErrConflict) {
		t.Fatal("removed another user's key")
	}
	if err := a.RemoveKey(ctx, ordinary, ordinary.Credentials[0].ID); err != nil {
		t.Fatal(err)
	}
	updated, err := a.ByID(ctx, ordinary.ID)
	if err != nil || !updated.Active() || updated.Version <= ordinary.Version || len(updated.Credentials) != 1 {
		t.Fatalf("backup replacement: %v", err)
	}
	if err = a.UpdateKey(ctx, ordinary.ID, ordinary.Version, accountStoreKey(4)); !errors.Is(err, ErrAuthentication) {
		t.Fatal("stale assertion accepted after key change")
	}
	if err = a.SetDisabled(ctx, admin, ordinary.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Invite(ctx, admin, "alice", false); !errors.Is(err, ErrConflict) {
		t.Fatal("disabled name reused")
	}
	disabled, err := a.ByID(ctx, ordinary.ID)
	if err != nil || disabled.Active() || disabled.Version <= updated.Version {
		t.Fatalf("disabled: %v", err)
	}
	if _, err = a.RecoverLocal(ctx, ordinary.ID); !errors.Is(err, ErrConflict) {
		t.Fatal("recovered a disabled user")
	}
	if err = a.SetDisabled(ctx, admin, ordinary.ID, false); err != nil {
		t.Fatal(err)
	}
	replacement, err := a.RecoverLocal(ctx, ordinary.ID)
	if err != nil {
		t.Fatal(err)
	}
	recovering, err := a.Enrollment(ctx, replacement)
	if err != nil || recovering.Active() || recovering.ID != ordinary.ID {
		t.Fatalf("recovery: %v", err)
	}
	if err = a.UpdateKey(ctx, recovering.ID, recovering.Version, accountStoreKey(4)); !errors.Is(err, ErrAuthentication) {
		t.Fatal("accepted removed key")
	}
	if err = a.SetDisabled(ctx, admin, ordinary.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Enrollment(ctx, replacement); !errors.Is(err, ErrAuthentication) {
		t.Fatal("retained revoked invite")
	}
	var events int
	err = a.db.QueryRowContext(ctx, `SELECT count(*) FROM account_events
            WHERE account_id=? AND ((actor_id=? AND action IN ('invite','disable','enable'))
                OR (actor_id='console' AND action='recover'))`,
		ordinary.ID, admin.ID).Scan(&events)
	if err != nil || events != 5 {
		t.Fatalf("expected 4 admin events and 1 console recovery, got %d: %v", events, err)
	}
}

func TestAccountStoreRejectsRevokedActor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a := testAccountStore(t, filepath.Join(t.TempDir(), "state"), true)
	admin := enrollStoreUser(t, a, Account{}, "operator", 1)
	target := enrollStoreUser(t, a, admin, "alice", 3)
	// Model an already verified operation held until another session removes
	// a key. Keep enough keys that the minimum-key rule cannot mask a stale actor.
	for _, id := range []byte{4, 5} {
		if _, err := a.AddKey(ctx, admin.ID, "", admin.Version, accountStoreKey(id)); err != nil {
			t.Fatal(err)
		}
	}
	stale := Account{ID: admin.ID, Version: admin.Version}
	if err := a.RemoveKey(ctx, admin, admin.Credentials[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invite(ctx, stale, "bob", true); !errors.Is(err, ErrAuthentication) {
		t.Fatal("stale administrator could invite")
	}
	if err := a.SetDisabled(ctx, stale, target.ID, true); !errors.Is(err, ErrAuthentication) {
		t.Fatal("stale administrator could disable")
	}
	if _, err := a.ReplaceInvitation(ctx, stale, target.ID); !errors.Is(err, ErrAuthentication) {
		t.Fatal("stale administrator could replace an invitation")
	}
	if err := a.RemoveKey(ctx, stale, admin.Credentials[1].ID); !errors.Is(err, ErrAuthentication) {
		t.Fatal("stale actor could remove another key")
	}
	current, err := a.ByID(ctx, admin.ID)
	if err != nil || current.Version == stale.Version || len(current.Credentials) != 3 {
		t.Fatalf("unexpected administrator state after revocation: %v", err)
	}
	fresh := Account{ID: current.ID, Version: current.Version}
	if _, err = a.Invite(ctx, fresh, "bob", false); err != nil {
		t.Fatalf("current administrator rejected: %v", err)
	}
	if err = a.RemoveKey(ctx, fresh, admin.Credentials[1].ID); err != nil {
		t.Fatalf("current actor could not remove a key: %v", err)
	}
}

func TestAccountStoreRejectsUnverifiedCredentials(t *testing.T) {
	t.Parallel()
	a := testAccountStore(t, filepath.Join(t.TempDir(), "state"), true)
	user := enrollStoreUser(t, a, Account{}, "operator", 1)
	for _, flags := range []webauthn.CredentialFlags{{UserPresent: true}, {UserVerified: true}} {
		key := accountStoreKey(3)
		key.Flags = flags
		if _, err := a.AddKey(t.Context(), user.ID, "", user.Version, key); !errors.Is(err, ErrInvalid) {
			t.Fatal("registered a key without both user presence and verification")
		}
		key = user.Credentials[0]
		key.Flags = flags
		if err := a.UpdateKey(t.Context(), user.ID, user.Version, key); !errors.Is(err, ErrAuthentication) {
			t.Fatal("accepted an assertion without both user presence and verification")
		}
	}
}

func TestAccountStoreConcurrentCeremonies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	first := testAccountStore(t, dir, true)
	second := testAccountStore(t, dir, false)
	admin := enrollStoreUser(t, first, Account{}, "operator", 1)
	code, err := first.Invite(ctx, admin, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := second.Enrollment(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	race := func(fn func(*Accounts) error) {
		t.Helper()
		results := make(chan error, 2)
		for _, store := range []*Accounts{first, second} {
			go func() { results <- fn(store) }()
		}
		x, y := <-results, <-results
		if x != nil {
			x, y = y, x
		}
		if x != nil || !errors.Is(y, ErrAuthentication) {
			t.Fatalf("want exactly one success: %v and %v", x, y)
		}
	}
	key := accountStoreKey(3)
	race(func(a *Accounts) error {
		_, err := a.AddKey(ctx, pending.ID, code, pending.Version, key)

		return err
	})
	if err = first.UpdateKey(ctx, pending.ID, pending.Version, key); err != nil {
		t.Fatalf("authenticator without a counter failed: %v", err)
	}
	key.Authenticator.SignCount = 4
	race(func(a *Accounts) error { return a.UpdateKey(ctx, pending.ID, pending.Version, key) })
	key.Authenticator.SignCount = 3
	if err = first.UpdateKey(ctx, pending.ID, pending.Version, key); !errors.Is(err, ErrAuthentication) {
		t.Fatal("accepted counter rollback")
	}
	key.Authenticator.SignCount = 5
	key.Authenticator.CloneWarning = true
	if err = first.UpdateKey(ctx, pending.ID, pending.Version, key); !errors.Is(err, ErrAuthentication) {
		t.Fatal("accepted clone warning")
	}
	key.Authenticator.CloneWarning = false
	key.Flags.BackupState = true
	key.Flags.BackupEligible = true
	if err = first.UpdateKey(ctx, pending.ID, pending.Version, key); !errors.Is(err, ErrAuthentication) {
		t.Fatal("accepted changed backup eligibility")
	}
}

func checkInviteDigest(t *testing.T, a *Accounts, digest [sha256.Size]byte, before time.Time) {
	t.Helper()
	var stored []byte
	var expiry int64
	err := a.db.QueryRowContext(t.Context(), "SELECT digest,expires FROM account_invites").Scan(&stored, &expiry)
	if err != nil || !bytes.Equal(stored, digest[:]) || expiry < before.Add(10*time.Minute).Unix() ||
		expiry > time.Now().Add(10*time.Minute).Unix() {
		t.Fatalf("invitation storage: %v", err)
	}
}

func checkStorePrivileges(t *testing.T, a *Accounts, admin, ordinary Account) {
	t.Helper()
	ctx := t.Context()
	users, err := a.List(ctx)
	if err != nil || len(users) != 2 || users[0].ID != ordinary.ID || users[1].ID != admin.ID {
		t.Fatalf("account list: %v", err)
	}
	if !users[0].Active || users[0].KeyCount != 1 || !users[1].Active || users[1].KeyCount != 2 {
		t.Fatal("wrong activation state or credential counts in account summaries")
	}
	forged := Account{ID: ordinary.ID, Version: ordinary.Version, IsAdmin: true}
	if _, err = a.Invite(ctx, forged, "other", true); !errors.Is(err, ErrAuthentication) {
		t.Fatal("regular user could invite an admin")
	}
	if _, err = a.ReplaceInvitation(ctx, Account{}, ordinary.ID); !errors.Is(err, ErrAuthentication) {
		t.Fatal("empty browser actor could replace an invitation")
	}
	if err = a.SetDisabled(ctx, admin, admin.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatal("disabled last admin")
	}
	if _, err = a.ReplaceInvitation(ctx, admin, admin.ID); !errors.Is(err, ErrConflict) {
		t.Fatal("administrator invitation replaced")
	}
	if err = a.SetDisabled(ctx, ordinary, admin.ID, true); !errors.Is(err, ErrAuthentication) {
		t.Fatal("ordinary user disabled an admin")
	}
	if err = a.RemoveKey(ctx, admin, admin.Credentials[0].ID); !errors.Is(err, ErrConflict) {
		t.Fatal("admin lost mandatory backup")
	}
	if err = a.RemoveKey(ctx, ordinary, ordinary.Credentials[0].ID); !errors.Is(err, ErrConflict) {
		t.Fatal("regular user lost their only credential")
	}
}

func TestAccountStoreRejectsIncompatibleSchema(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 3} {
		t.Run(fmt.Sprintf("version%d", version), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dir := filepath.Join(t.TempDir(), "state")
			store := testAccountStore(t, dir, true)
			var initial int
			if err := store.db.QueryRowContext(ctx, "SELECT schema_version FROM settings").Scan(&initial); err != nil {
				t.Fatal(err)
			}
			if initial != 2 {
				t.Fatalf("new database has schema version %d, want 2", initial)
			}
			if _, err := store.db.ExecContext(ctx, "UPDATE settings SET schema_version=?", version); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "accounts.db")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := OpenAccounts(dir, false)
			if reopened != nil {
				_ = reopened.Close()
				t.Fatalf("opened unsupported schema version %d", version)
			}
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "fresh state directory") {
				t.Fatalf("expected guidance for incompatible state, got %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("opening an incompatible account database changed its contents")
			}
		})
	}
}

func TestAccountStoreOfflineRecoverySurvivesRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	db := testAccountStore(t, dir, true)
	admin := enrollStoreUser(t, db, Account{}, "operator", 1)
	user := enrollStoreUser(t, db, admin, "alice", 3)
	vm := VM{ID: "desktop", Owner: user.Username}
	const password = "original desktop password"
	access := vmAccess{subject: user.ID, version: user.Version, hash: vmTestVerifier(t, password)}
	if err := db.bindVM(ctx, vm, access); err != nil {
		t.Fatal(err)
	}
	code, err := db.RecoverLocal(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := testAccountStore(t, dir, false)
	if _, err := restarted.ReplaceInvitation(ctx, admin, user.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("could replace a recovery code after restart: %v", err)
	}
	pending, err := restarted.Enrollment(ctx, code)
	if err != nil || pending.ID != user.ID || pending.Active() {
		t.Fatalf("new console recovery did not survive restart: %v", err)
	}
	if _, err := restarted.AddKey(ctx, pending.ID, code, pending.Version, accountStoreKey(4)); err != nil {
		t.Fatal(err)
	}
	if restarted.current(ctx, vmTestSession(user)) {
		t.Fatal("original session remained valid after recovery")
	}
	credentials := rdpCredentials{Username: user.Username, Password: password}
	if err := restarted.verifyRDP(ctx, vmTestSession(pending), vm.ID, credentials); err != nil {
		t.Fatalf("offline recovery lost VM ownership or reset its password: %v", err)
	}
}

func TestAccountStoreFirstInvitationRotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	db := testAccountStore(t, dir, true)
	other := testAccountStore(t, dir, false)
	admin := enrollStoreUser(t, db, Account{}, "operator", 1)
	code, err := db.Invite(ctx, admin, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := other.Enrollment(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.db.ExecContext(ctx, "UPDATE account_invites SET expires=0 WHERE account_id=?", pending.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, err = db.ReplaceInvitation(ctx, admin, pending.ID)
	if err != nil {
		t.Fatalf("could not replace expired first invitation: %v", err)
	}

	// Either the original enrollment finishes or the administrator rotates
	// the still-unused code. Both cannot commit, even on separate connections.
	registered := make(chan error, 1)
	go func() {
		_, err := other.AddKey(ctx, pending.ID, code, pending.Version, accountStoreKey(3))
		registered <- err
	}()
	replacement, rotationErr := db.ReplaceInvitation(ctx, admin, pending.ID)
	registrationErr := <-registered
	wantEvents := 1
	if registrationErr == nil {
		if !errors.Is(rotationErr, ErrConflict) || replacement != "" {
			t.Fatalf("invitation rotated after enrollment: %v", rotationErr)
		}
	} else {
		if !errors.Is(registrationErr, ErrAuthentication) || rotationErr != nil {
			t.Fatalf("enrollment and rotation: %v, %v", registrationErr, rotationErr)
		}
		if _, err := other.AddKey(ctx, pending.ID, replacement, pending.Version, accountStoreKey(3)); err != nil {
			t.Fatal(err)
		}
		wantEvents++
	}
	var events int
	err = db.db.QueryRowContext(ctx, `SELECT count(*) FROM account_events
        WHERE actor_id=? AND action='replace-invitation' AND account_id=?`, admin.ID, pending.ID).Scan(&events)
	if err != nil || events != wantEvents {
		t.Fatalf("invitation events = %d, expected %d: %v", events, wantEvents, err)
	}
}
