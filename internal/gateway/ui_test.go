package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func TestDashboardResourcesHaveRestrictedTypesAndPolicy(t *testing.T) {
	t.Parallel()
	s := &Server{config: Config{PublicAddress: "gateway.test:443"}}
	for _, tc := range []struct{ path, contentType string }{
		{"/static/theme.css", "text/css"},
		{"/static/dashboard.css", "text/css"},
		{"/static/devbox-kvm.css", "text/css"},
		{"/static/dashboard.js", "text/javascript"},
		{"/static/passkeys.js", "text/javascript"},
		{"/static/vendor/bootstrap/5.3.9/bootstrap.min.css", "text/css"},
		{"/static/vendor/bootstrap-icons/1.13.2/bootstrap-icons.min.css", "text/css"},
		{"/static/vendor/bootstrap-icons/1.13.2/fonts/bootstrap-icons.woff", "font/woff"},
		{"/static/vendor/bootstrap-icons/1.13.2/fonts/bootstrap-icons.woff2", "font/woff2"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			result := webRequest(s, http.MethodGet, tc.path, "", nil)
			if result.Code != http.StatusOK || result.Body.Len() == 0 ||
				!strings.HasPrefix(result.Header().Get("Content-Type"), tc.contentType) {
				t.Fatalf("resource returned %d, %s", result.Code, result.Header().Get("Content-Type"))
			}
			policy := result.Header().Get("Content-Security-Policy")
			if strings.Contains(policy, "unsafe-") ||
				!strings.Contains(policy, "script-src 'self'") ||
				!strings.Contains(policy, "font-src 'self'") ||
				!strings.Contains(policy, "connect-src 'self'") {
				t.Fatalf("frontend policy permits unsafe scripts or blocks local resources: %s", policy)
			}
		})
	}
	for _, path := range []string{
		"/static/", "/static/login.html", "/static/security.html", "/static/README.md", "/static/missing.js",
	} {
		if result := webRequest(s, http.MethodGet, path, "", nil); result.Code != http.StatusNotFound {
			t.Errorf("unexpected resource exposed at %s: %d", path, result.Code)
		}
	}
}

func TestDashboardLatencyRequiresLiveSession(t *testing.T) {
	t.Parallel()
	s, _, session, _ := webFixture(t)
	unauthenticated := webRequest(s, http.MethodGet, "/health/latency", "", nil)
	if unauthenticated.Code != http.StatusSeeOther || unauthenticated.Header().Get("Location") != "/login" {
		t.Fatalf("unauthenticated latency response %d", unauthenticated.Code)
	}
	authenticated := webRequest(s, http.MethodGet, "/health/latency", session, nil)
	if authenticated.Code != http.StatusNoContent || authenticated.Body.Len() != 0 ||
		authenticated.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("authenticated latency response %d", authenticated.Code)
	}
	key, _, _ := s.store.session(session, "127.0.0.1")
	s.store.revoke(key)
	if result := webRequest(s, http.MethodGet, "/health/latency", session, nil); result.Code != http.StatusSeeOther {
		t.Fatalf("revoked session accepted: %d", result.Code)
	}
}

func TestPasskeySignInPage(t *testing.T) {
	t.Parallel()
	s, invite := passkeyServer(t)
	page := webRequest(s, http.MethodGet, "/login", "", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, `src="/static/passkeys.js"`) ||
		!strings.Contains(body, `id="passkey-login"`) || !strings.Contains(body, `id="enrollment-code"`) {
		t.Fatal("login page lacks passkey sign-in or invitation enrollment")
	}
	for _, disallowed := range []string{invite, `name="password"`, `name="username"`, `action="/login"`} {
		if strings.Contains(body, disallowed) {
			t.Fatal("login page exposed a code or a legacy password prompt")
		}
	}
}

func TestSecurityPageScopesAccountAndDesktopControls(t *testing.T) {
	t.Parallel()
	s, _, stale, _ := webFixture(t)
	s.config.Accounts = testServerAccounts(t)
	service, err := newWebAuthnService(s.config.PublicAddress, "", "")
	if err != nil {
		t.Fatal(err)
	}
	s.fido = service
	for _, session := range []string{"", stale} {
		if w := webRequest(s, http.MethodGet, "/security", session, nil); w.Code != http.StatusSeeOther ||
			w.Header().Get("Location") != "/login" {
			t.Fatal("anonymous or stale session reached account settings")
		}
	}
	for _, user := range []string{"alice", "operator"} {
		raw, err := s.newSession(user, "127.0.0.1", "")
		if err != nil {
			t.Fatal(err)
		}
		page := webRequest(s, http.MethodGet, "/security", raw, nil)
		body := page.Body.String()
		if page.Code != http.StatusOK || !strings.Contains(body, `src="/static/passkeys.js"`) ||
			!strings.Contains(body, `id="add-key"`) || strings.Contains(body, "/security/remove-key") {
			t.Fatalf("%s: wrong controls for minimum required key count", user)
		}
		admin := user == "operator"
		if strings.Contains(body, "/security/invite") != admin || strings.Contains(body, "/security/recover") ||
			strings.Contains(body, "/security/replace-invitation") ||
			strings.Contains(body, "secret-work") || strings.Contains(body, "my-work") != (user == "alice") {
			t.Fatalf("%s: account or desktop access leaked across roles", user)
		}
	}
}

func TestSecurityPageOffersReplacementOnlyBeforeEnrollment(t *testing.T) {
	t.Parallel()
	s := securityServer(t)
	admin := securityLogin(t, s, "operator")
	user := securityLogin(t, s, "alice")
	db := s.config.Accounts
	code, err := db.Invite(t.Context(), admin.account, "pending", false)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := db.Enrollment(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Invite(t.Context(), admin.account, "next-admin", true); err != nil {
		t.Fatal(err)
	}
	const action = `action="/security/replace-invitation"`
	for _, viewer := range []securityClient{admin, user} {
		page := webRequest(s, http.MethodGet, "/security", viewer.raw, nil)
		body := page.Body.String()
		if page.Code != http.StatusOK || strings.Contains(body, "/security/recover") || strings.Contains(body, code) {
			t.Fatal("account settings exposed recovery or an invitation code")
		}
		if viewer.account.IsAdmin {
			target := action + ` data-security="replace-invitation"><input type="hidden" name="id" value="` + pending.ID + `"`
			if strings.Count(body, action) != 1 || !strings.Contains(body, target) {
				t.Fatal("expected a replacement form only for the pending regular user")
			}
		} else if strings.Contains(body, action) || strings.Contains(body, pending.ID) {
			t.Fatal("regular user could see pending invitations")
		}
	}
	if _, err := db.AddKey(t.Context(), pending.ID, code, pending.Version, accountStoreKey(4)); err != nil {
		t.Fatal(err)
	}
	page := webRequest(s, http.MethodGet, "/security", admin.raw, nil)
	if page.Code != http.StatusOK || strings.Contains(page.Body.String(), action) {
		t.Fatal("invitation replacement is still available after enrollment")
	}
}
