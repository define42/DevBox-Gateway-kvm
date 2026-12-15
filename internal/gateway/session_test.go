package gateway

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAdministratorSessionKeepsVerifiedIdentity(t *testing.T) {
	t.Parallel()
	s := &Server{config: Config{SessionTTL: time.Hour, MaxSessions: 16}, store: newSessionStore()}
	identity := Identity{Username: "operator", IsAdmin: true}
	token, err := s.newIdentitySession(identity, "127.0.0.1", "guest-hash")
	if err != nil {
		t.Fatal(err)
	}
	key, session, ok := s.store.session(token, "127.0.0.1")
	if !ok || session.owner != identity.Username || !session.IsAdmin {
		t.Fatalf("verified administrator role was not preserved: %#v, %v", session, ok)
	}
	s.store.revoke(key)
	if _, _, ok := s.store.session(token, "127.0.0.1"); ok {
		t.Fatal("revoked administrator session remains active")
	}
	ordinary, err := s.newSession("administrator", "127.0.0.1", "guest-hash")
	if err != nil {
		t.Fatal(err)
	}
	_, session, ok = s.store.session(ordinary, "127.0.0.1")
	if !ok || session.IsAdmin {
		t.Fatal("ordinary session inferred administrator access from account name")
	}
}

type Identity struct {
	Username string
	IsAdmin  bool
}

func testServerAccounts(t *testing.T) *Accounts {
	t.Helper()
	db := testAccountStore(t, filepath.Join(t.TempDir(), "state"), true)
	admin := enrollStoreUser(t, db, Account{}, "operator", 1)
	enrollStoreUser(t, db, admin, "alice", 3)

	return db
}

// Existing backend tests start at the authenticated session boundary.
func (s *Server) newSession(owner, ip, _ string) (string, error) {
	return s.newIdentitySession(Identity{Username: owner}, ip, "")
}

func (s *Server) newIdentitySession(identity Identity, ip, _ string) (string, error) {
	account := Account{Username: identity.Username, IsAdmin: identity.IsAdmin, ID: "fixture-" + identity.Username}
	if s.config.Accounts != nil {
		var err error
		account, err = s.config.Accounts.ByName(context.Background(), identity.Username)
		if err != nil {
			return "", err
		}
	}

	return s.newLoginSession(account, ip)
}

func TestLoginSessionRejectsUnsafeIdentity(t *testing.T) {
	t.Parallel()
	s := &Server{store: newSessionStore()}
	for _, user := range []string{"", "root", "bad name", "name\admin", "user\u0000", "A.login"} {
		if _, err := s.newSession(user, "127.0.0.1", ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted invalid identity %q", user)
		}
	}
}

func TestGrantMustStillBeValidAfterPasswordValidation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"expired", "replaced", "logout"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _, raw, _ := webFixture(t)
			key, _, _ := s.store.session(raw, "127.0.0.1")
			token, err := s.store.grant(key, "mine")
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, release, ok := s.store.pendingGrant(context.Background(), token, "127.0.0.1")
			if !ok {
				t.Fatal("valid pending grant was rejected")
			}
			defer release()
			switch name {
			case "expired":
				verifier, _ := tokenKey(token)
				s.store.mu.Lock()
				grant := s.store.grants[verifier]
				grant.expires = time.Now().Add(-time.Second)
				s.store.grants[verifier] = grant
				s.store.mu.Unlock()
			case "replaced":
				if _, err := s.store.grant(key, "mine"); err != nil {
					t.Fatal(err)
				}
			case "logout":
				s.store.revoke(key)
			}
			if s.store.claimGrant(token, "127.0.0.1") {
				t.Fatal("grant invalidated during authentication reached the desktop")
			}
		})
	}
}
