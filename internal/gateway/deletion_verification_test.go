package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
)

func (c securityClient) beginDelete(t *testing.T, vm string, want int) (*http.Cookie, *http.Cookie, string) {
	t.Helper()
	session := &http.Cookie{
		Name: sessionCookie, Value: c.raw, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	}
	body := passkeyJSON(t, map[string]string{"action": "verify", "purpose": "delete-vm", "vm": vm})
	begin := passkeyPost(t, c.s, "begin", body, want, "", session)
	defer begin.Body.Close()
	if want != http.StatusOK {
		return nil, nil, ""
	}
	var opts passkeyOptions
	if err := json.NewDecoder(begin.Body).Decode(&opts); err != nil {
		t.Fatal(err)
	}
	if opts.PublicKey.UserVerification != protocol.VerificationRequired {
		t.Fatal("deletion must require user verification")
	}

	return session, passkeyCookie(t, begin, ceremonyCookie), opts.PublicKey.Challenge
}

func (c securityClient) verifyDelete(t *testing.T, key testPasskey, vm string) string {
	t.Helper()
	session, cookie, challenge := c.beginDelete(t, vm, 200)
	signature := key.assertion(t, challenge, testRelyingPartyOrigin, verifiedPasskey, 0)
	result, finish := passkeyFinish(t, c.s, signature, cookie, session)
	defer finish.Body.Close()
	if result.Verification == "" {
		t.Fatal("missing VM deletion verification")
	}

	return result.Verification
}

func (c securityClient) submitDelete(t *testing.T, path, token string, want int) {
	t.Helper()
	r := c.request("", token, url.Values{"csrf": {c.session.csrf}})
	r.URL.Path, r.RequestURI = path, path
	w := httptest.NewRecorder()
	c.s.routes().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s status %d, want %d", path, w.Code, want)
	}
}

func TestWebAuthnVMDeletion(t *testing.T) {
	t.Parallel()
	s, bootstrap := passkeyServer(t)
	m := newTestManager(t, "graceful")
	s.config.Backend = m
	adminKey := passkeyEnrollAdmin(t, s, bootstrap)
	admin := securityLogin(t, s, "alice")
	invite, err := s.config.Accounts.Invite(t.Context(), admin.account, "bob", false)
	if err != nil {
		t.Fatal(err)
	}
	cookie, opts := passkeyBegin(t, s, "enroll", invite, "", nil)
	key := makePasskey(t)
	key.user = opts.PublicKey.User.ID
	_, enrolled := passkeyFinish(t, s, key.registration(t, opts.PublicKey.Challenge, nil), cookie)
	defer enrolled.Body.Close()
	owner := securityLogin(t, s, "bob")
	first := createManagerVM(t, m, "bob", "first")
	second := createManagerVM(t, m, "bob", "second")
	foreign := createManagerVM(t, m, "alice", "other")
	path := "/vms/" + first.ID + "/delete"
	session, ceremony, challenge := owner.beginDelete(t, first.ID, 200)
	unverified := key.assertion(t, challenge, testRelyingPartyOrigin, protocol.FlagUserPresent, 0)
	denied := passkeyPost(t, s, "finish", unverified, 401, "", ceremony, session)
	defer denied.Body.Close()
	owner.submitDelete(t, path, "", 403)
	owner.submitDelete(t, path, owner.verify(t), 403)
	for _, malformed := range []map[string]string{
		{"action": "verify", "purpose": "delete-vm"},
		{"action": "verify", "vm": first.ID},
		{"action": "verify", "purpose": "unknown", "vm": first.ID},
		{"action": "add", "purpose": "delete-vm", "vm": first.ID},
	} {
		rejected := passkeyPost(t, s, "begin", passkeyJSON(t, malformed), 400, "", session)
		if err := rejected.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	owner.beginDelete(t, foreign.ID, 404)
	owner.submitDelete(t, "/admin"+path, owner.verifyDelete(t, key, first.ID), 403)
	owner.submitDelete(t, path, owner.verifyDelete(t, key, second.ID), 403)
	owner.post(t, "reset-rdp", owner.verifyDelete(t, key, first.ID), url.Values{"vm": {first.ID}}, 403)
	other := securityLogin(t, s, "bob")
	other.submitDelete(t, path, owner.verifyDelete(t, key, first.ID), 403)
	expired := owner.verifyDelete(t, key, first.ID)
	id, _ := tokenKey(owner.raw)
	s.store.mu.Lock()
	until := s.store.sessions[id].verifiedUntil
	s.store.sessions[id].verifiedUntil = time.Now().Add(-time.Second)
	s.store.mu.Unlock()
	if time.Until(until) > time.Minute {
		t.Fatal("VM deletion verification valid for longer than one minute")
	}
	owner.submitDelete(t, path, expired, 403)

	// The desktop can start after verification. A rejected delete must
	// consume the proof even if the desktop later stops again.
	token := owner.verifyDelete(t, key, first.ID)
	if err := m.Start(t.Context(), first.Owner, first.ID); err != nil {
		t.Fatal(err)
	}
	owner.beginDelete(t, first.ID, 409)
	owner.submitDelete(t, path, token, 409)
	if err := m.Stop(t.Context(), first.Owner, first.ID); err != nil {
		t.Fatal(err)
	}
	owner.submitDelete(t, path, token, 403)
	owner.submitDelete(t, path, owner.verifyDelete(t, key, first.ID), 303)

	adminPath := "/admin/vms/" + second.ID + "/delete"
	admin.submitDelete(t, adminPath, admin.verify(t), 403)
	admin.submitDelete(t, adminPath, admin.verifyDelete(t, adminKey, foreign.ID), 403)
	admin.submitDelete(t, adminPath, admin.verifyDelete(t, adminKey, second.ID), 303)
	for _, vm := range []VM{first, second} {
		if _, err := m.GetAny(t.Context(), vm.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("desktop %s still present after verified deletion: %v", vm.ID, err)
		}
	}
	if _, err := m.GetAny(t.Context(), foreign.ID); err != nil {
		t.Fatal("unrelated desktop deleted")
	}
}
