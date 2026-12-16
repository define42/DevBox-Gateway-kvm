package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type securityClient struct {
	s       *Server
	account Account
	session browserSession
	raw     string
}

func securityServer(t *testing.T) *Server {
	t.Helper()
	s, _, raw, _ := webFixture(t)
	key, _ := tokenKey(raw)
	s.store.revoke(key)
	s.config.Accounts = testServerAccounts(t)
	fido, err := newWebAuthnService(s.config.PublicAddress, "", "")
	if err != nil {
		t.Fatal(err)
	}
	s.fido = fido
	s.verifyRDP = s.config.Accounts.verifyRDP

	return s
}

func securityLogin(t *testing.T, s *Server, name string) securityClient {
	t.Helper()
	a, err := s.config.Accounts.ByName(t.Context(), name)
	if err != nil || !a.Active() {
		t.Fatalf("login %q: %v", name, err)
	}
	raw, err := s.newLoginSession(a, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	_, session, ok := s.store.session(raw, "127.0.0.1")
	if !ok {
		t.Fatal("no session")
	}

	return securityClient{s, a, session, raw}
}

func (c securityClient) request(action, token string, form url.Values) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "https://gateway.test/security/"+action, strings.NewReader(form.Encode()))
	r.RemoteAddr = "127.0.0.1:4567"
	r.AddCookie(&http.Cookie{
		Name: sessionCookie, Value: c.raw, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "https://gateway.test")
	r.Header.Set("X-Devbox-Verification", token)

	return r
}

func (c securityClient) verify(t *testing.T) string {
	t.Helper()
	token, ok := c.s.markVerified(c.request("", "", nil), c.account, verificationScope{})
	if !ok {
		t.Fatal("session verification failed")
	}

	return token
}

func (c securityClient) post(t *testing.T, action, token string, form url.Values, want int) string {
	t.Helper()
	if !form.Has("csrf") {
		form.Set("csrf", c.session.csrf)
	}
	w := httptest.NewRecorder()
	c.s.routes().ServeHTTP(w, c.request(action, token, form))
	if w.Code != want {
		t.Fatalf("%s status %d, want %d", action, w.Code, want)
	}

	return w.Body.String()
}

func (c securityClient) pending(t *testing.T, vm string) (string, context.Context) {
	t.Helper()
	key, _ := tokenKey(c.raw)
	token, err := c.s.store.grant(key, vm)
	if err != nil {
		t.Fatal(err)
	}
	ctx, _, _, release, ok := c.s.store.pendingGrant(t.Context(), token, c.session.clientIP)
	if !ok {
		t.Fatal("grant rejected")
	}
	t.Cleanup(release)

	return token, ctx
}

func TestSecurityVerificationIsSessionBoundAndSingleUse(t *testing.T) {
	t.Parallel()
	s := securityServer(t)
	admin := securityLogin(t, s, "operator")
	other := securityLogin(t, s, "operator")
	user := securityLogin(t, s, "alice")
	for _, c := range []securityClient{admin, user} {
		w := webRequest(s, http.MethodGet, "/security", c.raw, nil)
		if w.Code != 200 || strings.Contains(w.Body.String(), `id="users"`) != c.account.IsAdmin ||
			strings.Contains(w.Body.String(), "secret-work") {
			t.Fatalf("incorrect security page for %s", c.account.Username)
		}
	}
	invite := func() url.Values { return url.Values{"username": {"bob"}} }
	user.post(t, "invite", user.verify(t), invite(), 403)
	admin.post(t, "invite", "", invite(), 403)
	token := admin.verify(t)
	other.post(t, "invite", token, invite(), 403)
	admin.post(t, "invite", token, url.Values{"csrf": {"invalid"}}, 403)
	body := admin.post(t, "invite", token, invite(), 200)
	var result webAuthnResult
	if err := json.Unmarshal([]byte(body), &result); err != nil || result.Code == "" {
		t.Fatal("missing invitation")
	}
	if a, err := s.config.Accounts.Enrollment(t.Context(), result.Code); err != nil || a.Username != "bob" || a.Active() {
		t.Fatal("invitation did not reserve a pending account")
	}
	admin.post(t, "invite", token, invite(), 403)
	token = admin.verify(t)
	key, _ := tokenKey(admin.raw)
	s.store.mu.Lock()
	s.store.sessions[key].verifiedUntil = time.Now().Add(-time.Second)
	s.store.mu.Unlock()
	admin.post(t, "invite", token, invite(), 403)
}

func TestSecurityResetRevokesOnlySelectedVM(t *testing.T) {
	t.Parallel()
	s := securityServer(t)
	c := securityLogin(t, s, "alice")
	db := s.config.Accounts
	const oldPassword = "original desktop password"
	const newPassword = "updated desktop password"
	access := vmAccess{subject: c.account.ID, version: c.account.Version, hash: vmTestVerifier(t, oldPassword)}
	if err := db.bindVM(t.Context(), VM{ID: "mine", Owner: "alice"}, access); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"vm": {"mine"}, "guest_password": {newPassword}, "guest_password_confirm": {newPassword}}
	grant, conn := c.pending(t, "mine")
	other, unaffected := c.pending(t, "another")
	c.post(t, "reset-rdp", "", form, 403)
	form.Set("vm", "foreign")
	c.post(t, "reset-rdp", c.verify(t), form, 404)
	form.Set("vm", "mine")
	form.Set("guest_password_confirm", oldPassword)
	c.post(t, "reset-rdp", c.verify(t), form, 400)
	if conn.Err() != nil {
		t.Fatal("failed reset cancelled the desktop")
	}
	form.Set("guest_password_confirm", newPassword)
	token := c.verify(t)
	result := c.post(t, "reset-rdp", token, form, 200)
	if strings.Contains(result, newPassword) || strings.Contains(result, access.hash) {
		t.Fatal("secret in response")
	}
	c.post(t, "reset-rdp", token, form, 403)
	if conn.Err() == nil || s.store.claimGrant(grant, c.session.clientIP) {
		t.Fatal("reset left a connection or grant active")
	}
	if unaffected.Err() != nil || !s.store.claimGrant(other, c.session.clientIP) {
		t.Fatal("reset affected unrelated VM")
	}
	for _, pw := range []string{oldPassword, newPassword} {
		err := db.verifyRDP(t.Context(), c.session, "mine", rdpCredentials{Username: "alice", Password: pw})
		if (err == nil) != (pw == newPassword) {
			t.Fatal("unexpected password result after reset")
		}
	}
}

func (c securityClient) addKey(t *testing.T, id byte) error {
	t.Helper()
	_, err := c.s.config.Accounts.AddKey(t.Context(), c.account.ID, "", c.account.Version, accountStoreKey(id))

	return err
}

func TestSecurityAccountRevocation(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"disable", "recover", "remove-key"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s := securityServer(t)
			user := securityLogin(t, s, "alice")
			second := securityLogin(t, s, "alice")
			actor := securityLogin(t, s, "operator")
			args := url.Values{"id": {user.account.ID}}
			if action == "remove-key" {
				actor = user
				args.Set("key", base64.RawURLEncoding.EncodeToString(user.account.Credentials[0].ID))
				actor.post(t, action, actor.verify(t), args, 409)
				if err := user.addKey(t, 10); err != nil {
					t.Fatal(err)
				}
			}
			grant, conn := second.pending(t, "mine")
			actor.post(t, action, actor.verify(t), args, 200)
			if conn.Err() == nil || s.store.claimGrant(grant, second.session.clientIP) {
				t.Fatal("RDP access survived revocation")
			}
			for _, c := range []securityClient{user, second} {
				if _, _, ok := s.store.session(c.raw, c.session.clientIP); ok {
					t.Fatal("browser session survived revocation")
				}
			}
			if action == "disable" {
				actor.post(t, "enable", actor.verify(t), args, 200)
				if s.config.Accounts.current(t.Context(), user.session) {
					t.Fatal("reactivation revived an old session")
				}
				securityLogin(t, s, "alice")
			}
		})
	}
}

func TestSecurityKeyLimit(t *testing.T) {
	t.Parallel()
	s := securityServer(t)
	user := securityLogin(t, s, "alice")
	for i := 1; i < maxAccountKeys; i++ {
		if err := user.addKey(t, byte(20+i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := user.addKey(t, 99); !errors.Is(err, ErrConflict) {
		t.Fatal("key limit not enforced")
	}
	page := webRequest(s, http.MethodGet, "/security", user.raw, nil)
	if page.Code != 200 || strings.Contains(page.Body.String(), `id="add-key"`) {
		t.Fatal("offered more keys beyond the limit")
	}
}
