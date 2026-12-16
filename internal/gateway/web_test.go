package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type testAuthenticator func(context.Context, string, string) (string, error)

func (f testAuthenticator) Authenticate(ctx context.Context, user, pass string) (string, error) {
	return f(ctx, user, pass)
}

type webBackend struct {
	mu                  sync.Mutex
	vms                 []VM
	endpoint            Endpoint
	listErr             error
	calls               []string
	owner, passwordHash string
}

func (b *webBackend) List(context.Context, string) ([]VM, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return append([]VM(nil), b.vms...), b.listErr
}

func (b *webBackend) Create(_ context.Context, owner, name, hash string) (VM, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.owner, b.passwordHash = owner, hash
	b.calls = append(b.calls, "create")
	vm := VM{ID: "new", Name: name, Owner: owner, State: "stopped"}
	b.vms = append(b.vms, vm)

	return vm, nil
}

func (b *webBackend) action(owner, id, action string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, action+":"+owner+":"+id)

	return nil
}

func (b *webBackend) Start(_ context.Context, owner, id string) error {
	return b.action(owner, id, "start")
}

func (b *webBackend) Stop(_ context.Context, owner, id string) error {
	return b.action(owner, id, "stop")
}

func (b *webBackend) Delete(_ context.Context, owner, id string) error {
	return b.action(owner, id, "delete")
}

func (b *webBackend) RDP(_ context.Context, owner, id string) (Endpoint, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	owned := false
	for _, vm := range b.vms {
		if vm.ID == id && vm.Owner == owner {
			owned = true

			break
		}
	}
	if !owned {
		return Endpoint{}, ErrNotFound
	}
	b.calls = append(b.calls, "rdp:"+owner+":"+id)

	return b.endpoint, nil
}

func webFixture(t *testing.T) (*Server, *webBackend, string, browserSession) {
	t.Helper()
	backend := &webBackend{
		vms: []VM{
			{
				ID:    "mine",
				Name:  "my-work",
				Owner: "alice",
				State: "running",
			},
			{
				ID:    "foreign",
				Name:  "secret-work",
				Owner: "bob",
				State: "running",
			},
		},
	}
	s := &Server{
		config: Config{
			PublicAddress: "gateway.test:443",
			SessionTTL:    time.Hour,
			MaxSessions:   16,
			Backend:       backend,
		},
		store:     newSessionStore(),
		authSlots: make(chan struct{}, 8),
	}
	raw, err := s.newSession("alice", "127.0.0.1", "test-password")
	if err != nil {
		t.Fatal(err)
	}
	_, sess, ok := s.store.session(raw, "127.0.0.1")
	if !ok {
		t.Fatal("missing session")
	}

	return s, backend, raw, sess
}

func webRequest(s *Server, method, path, raw string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://gateway.test"+path, strings.NewReader(form.Encode()))
	r.RemoteAddr = "127.0.0.1:45678"
	if raw != "" {
		r.AddCookie(
			&http.Cookie{
				Name:     sessionCookie,
				Value:    raw,
				Secure:   true,
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			},
		)
	}
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://gateway.test")
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)

	return w
}

func TestDashboardRequiresSessionAndFiltersOwners(t *testing.T) {
	t.Parallel()
	s, _, raw, _ := webFixture(t)
	if w := webRequest(s, http.MethodGet, "/", "", nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous dashboard: %d %s", w.Code, w.Body.String())
	}
	w := webRequest(s, http.MethodGet, "/", raw, nil)
	if w.Code != 200 ||
		!strings.Contains(
			w.Body.String(),
			"my-work",
		) ||
		strings.Contains(
			w.Body.String(),
			"secret-work",
		) {
		t.Fatalf("owner filtering: %d %s", w.Code, w.Body.String())
	}
	for _, h := range []string{"Content-Security-Policy", "Strict-Transport-Security", "X-Content-Type-Options"} {
		if w.Header().Get(h) == "" {
			t.Errorf("missing %s", h)
		}
	}
}

func TestVMOperationsRequireCSRFAndOwnership(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"start", "stop", "delete", "rdp"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s, b, raw, sess := webFixture(t)
			for _, id := range []string{"mine", "foreign"} {
				w := webRequest(s, http.MethodPost, "/vms/"+id+"/"+action, raw, url.Values{"csrf": {"bad"}})
				if w.Code != 403 {
					t.Fatalf("missing CSRF: %d", w.Code)
				}
			}
			w := webRequest(s, http.MethodPost, "/vms/foreign/"+action, raw, url.Values{"csrf": {sess.csrf}})
			if w.Code != 404 || len(b.calls) != 0 {
				t.Fatalf("foreign VM allowed: %d, calls=%v", w.Code, b.calls)
			}
			w = webRequest(s, http.MethodPost, "/vms/mine/"+action, raw, url.Values{"csrf": {sess.csrf}})
			if action == "delete" {
				if w.Code != http.StatusForbidden || len(b.calls) != 0 {
					t.Fatalf("delete without verification: %d, calls=%v", w.Code, b.calls)
				}

				return
			}
			want := 303
			if action == "rdp" {
				want = 200
			}
			if w.Code != want {
				t.Fatalf("own VM failed: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestOriginAndSessionIPCannotBeSpoofed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, origin, remote, host string }{
		{
			"cross-origin",
			"https://evil.test",
			"127.0.0.1:1",
			"gateway.test",
		},
		{
			"missing-origin",
			"",
			"127.0.0.1:1",
			"gateway.test",
		},
		{
			"opaque-origin",
			"null",
			"127.0.0.1:1",
			"gateway.test",
		},
		{
			"different-ip",
			"https://gateway.test",
			"127.0.0.2:1",
			"gateway.test",
		},
		{
			"wrong-host",
			"https://gateway.test",
			"127.0.0.1:1",
			"evil.test",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, b, raw, sess := webFixture(t)
			r := httptest.NewRequest(
				http.MethodPost,
				"https://"+tc.host+"/vms/mine/stop",
				strings.NewReader(
					url.Values{
						"csrf": {sess.csrf},
					}.Encode(),
				),
			)
			r.RemoteAddr = tc.remote
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("X-Forwarded-For", "127.0.0.1")
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.AddCookie(
				&http.Cookie{
					Name:     sessionCookie,
					Value:    raw,
					Secure:   true,
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				},
			)
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if len(b.calls) != 0 || w.Code == 200 {
				t.Fatalf("request accepted: %d %v", w.Code, b.calls)
			}
		})
	}
}

func TestWebAuthnLoginAndDesktopPassword(t *testing.T) {
	t.Parallel()
	s, invite := passkeyServer(t)
	key := passkeyEnrollAdmin(t, s, invite)
	ceremony, options := passkeyBegin(t, s, "login", "", "", nil)
	assertion := key.assertion(t, options.PublicKey.Challenge, testRelyingPartyOrigin, verifiedPasskey, 1)
	_, r := passkeyFinish(t, s, assertion, ceremony)
	defer r.Body.Close()
	session := passkeyCookie(t, r, sessionCookie)
	_, sess, ok := s.store.session(session.Value, "127.0.0.1")
	if !ok || sess.owner != "alice" || !sess.IsAdmin {
		t.Fatal("login did not preserve the account identity and role")
	}
	cfg := managerTestConfig(t)
	cfg.Accounts = s.config.Accounts
	manager, err := NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Error(err)
		}
	})
	s.config.Backend = manager
	const password = "distinct guest passphrase"
	form := desktopForm(sess.csrf, "new-work", DefaultImageID, password)
	form.Set("owner", "bob")
	created := webRequest(s, http.MethodPost, "/vms", session.Value, form)
	if created.Code != http.StatusSeeOther || strings.Contains(created.Body.String(), password) {
		t.Fatalf("create returned %d or disclosed the password", created.Code)
	}
	vms, err := manager.List(t.Context(), "alice")
	if err != nil || len(vms) != 1 || vms[0].Owner != "alice" {
		t.Fatalf("expected one VM owned by the authenticated account, got %d, %v", len(vms), err)
	}
	credentials := rdpCredentials{Username: sess.owner, Password: password}
	if err := cfg.Accounts.verifyRDP(t.Context(), sess, vms[0].ID, credentials); err != nil {
		t.Fatalf("desktop password rejected for RDP: %v", err)
	}
	credentials.Password = invite
	if err := cfg.Accounts.verifyRDP(t.Context(), sess, vms[0].ID, credentials); !errors.Is(err, ErrAuthentication) {
		t.Fatal("enrollment code accepted as an RDP password")
	}
}

func TestWebAuthnLoginRejectsPasswordFallbackAndCrossOrigin(t *testing.T) {
	t.Parallel()
	s, _ := passkeyServer(t)
	form := url.Values{"username": {"alice"}, "password": {"desktop password"}}
	if w := webRequest(s, http.MethodPost, "/login", "", form); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("legacy login POST returned %d", w.Code)
	}
	for _, tc := range []struct{ origin, contentType string }{
		{"", "application/json"},
		{"https://other.test", "application/json"},
		{testRelyingPartyOrigin, "application/x-www-form-urlencoded"},
	} {
		r := httptest.NewRequest(http.MethodPost, testRelyingPartyOrigin+"/auth/begin",
			strings.NewReader(`{"action":"login"}`))
		r.Header.Set("Content-Type", tc.contentType)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("invalid sign-in request returned %d or granted a challenge", w.Code)
		}
	}
}

func TestDownloadedRDPEnablesPlaybackOnly(t *testing.T) {
	t.Parallel()
	s, _, raw, sess := webFixture(t)
	w := webRequest(s, http.MethodPost, "/vms/mine/rdp", raw, url.Values{"csrf": {sess.csrf}})
	if w.Code != http.StatusOK {
		t.Fatalf("download failed: %d", w.Code)
	}
	for _, setting := range []string{"audiomode:i:0", "audiocapturemode:i:0"} {
		if !strings.Contains(w.Body.String(), setting+"\r\n") {
			t.Errorf("RDP file is missing %q", setting)
		}
	}
}

func TestDownloadedTokenSingleUseIPBoundAndLogoutRevocable(t *testing.T) {
	t.Parallel()
	s, _, raw, sess := webFixture(t)
	w := webRequest(s, http.MethodPost, "/vms/mine/rdp", raw, url.Values{"csrf": {sess.csrf}})
	if w.Code != 200 {
		t.Fatalf("download failed: %d", w.Code)
	}
	_, rest, ok := strings.Cut(w.Body.String(), "loadbalanceinfo:s:")
	if !ok {
		t.Fatal("no routing token")
	}
	token, _, _ := strings.Cut(rest, "\r\n")
	body := w.Body.String()
	settings := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(body, "\r\n"), "\r\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			t.Fatalf("invalid RDP setting %q", line)
		}
		if _, exists := settings[parts[0]]; exists {
			t.Fatalf("duplicate RDP setting %q", parts[0])
		}
		settings[parts[0]] = parts[1] + ":" + parts[2]
	}
	wantSettings := map[string]string{
		"full address":                     "s:gateway.test:443",
		"username":                         "s:alice",
		"authentication level":             "i:1",
		"redirectclipboard":                "i:0",
		"enablecredsspsupport":             "i:1",
		"negotiate security layer":         "i:1",
		"prompt for credentials":           "i:1",
		"prompt for credentials on client": "i:1",
	}
	for name, want := range wantSettings {
		if got := settings[name]; got != want {
			t.Errorf("RDP setting %q = %q, want %q", name, got, want)
		}
	}
	if strings.Contains(body, "password") || strings.Contains(body, "public mode:") {
		t.Fatal("RDP file must not contain a password or public-mode setting")
	}
	if _, _, _, _, ok := s.store.pendingGrant(context.Background(), token, "127.0.0.2"); ok {
		t.Fatal("different IP consumed token")
	}
	ctx, granted, vm, release, ok := s.store.pendingGrant(context.Background(), token, "127.0.0.1")
	if !ok || granted.owner != "alice" || vm != "mine" {
		t.Fatal("valid grant rejected")
	}
	defer release()
	if s.store.claimGrant(token, "127.0.0.2") {
		t.Fatal("different IP claimed token")
	}
	if !s.store.claimGrant(token, "127.0.0.1") {
		t.Fatal("valid token could not be claimed")
	}
	if _, _, _, _, ok := s.store.pendingGrant(context.Background(), token, "127.0.0.1"); ok {
		t.Fatal("token replay accepted")
	}
	key, _, _ := s.store.session(raw, "127.0.0.1")
	fresh, err := s.store.grant(key, "mine")
	if err != nil {
		t.Fatal(err)
	}
	out := webRequest(s, http.MethodPost, "/logout", raw, url.Values{"csrf": {sess.csrf}})
	if out.Code != 303 {
		t.Fatalf("logout failed: %d", out.Code)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("logout did not cancel active RDP")
	}
	if _, _, _, _, ok := s.store.pendingGrant(context.Background(), fresh, "127.0.0.1"); ok {
		t.Fatal("logout retained token")
	}
	if _, _, ok := s.store.session(raw, "127.0.0.1"); ok {
		t.Fatal("logout retained browser session")
	}
}

func TestSessionLimitsExpiryAndTokenWindow(t *testing.T) {
	t.Parallel()
	s, _, raw, _ := webFixture(t)
	s.config.MaxSessions = 1
	if _, err := s.newSession("bob", "127.0.0.2", "hash"); !errors.Is(err, ErrConflict) {
		t.Fatalf("session limit ignored: %v", err)
	}
	key, _, _ := s.store.session(raw, "127.0.0.1")
	token, err := s.store.grant(key, "mine")
	if err != nil {
		t.Fatal(err)
	}
	verifier, _ := tokenKey(token)
	s.store.mu.Lock()
	grant := s.store.grants[verifier]
	remaining := time.Until(grant.expires)
	grant.expires = time.Now().Add(-time.Second)
	s.store.grants[verifier] = grant
	s.store.mu.Unlock()
	if remaining <= 119*time.Second || remaining > connectWindow {
		t.Fatalf("incorrect grant window: %s", remaining)
	}
	if _, _, _, _, ok := s.store.pendingGrant(context.Background(), token, "127.0.0.1"); ok {
		t.Fatal("expired token accepted")
	}
	s.store.mu.Lock()
	s.store.sessions[key].expires = time.Now().Add(-time.Second)
	s.store.mu.Unlock()
	if _, _, ok := s.store.session(raw, "127.0.0.1"); ok {
		t.Fatal("expired session accepted")
	}
	if _, err := s.newSession("bob", "127.0.0.2", "hash"); err != nil {
		t.Fatal("expired session did not release capacity")
	}
}

func testTLSIdentity(t *testing.T, name string) (tls.Certificate, []byte, string, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(
			1,
		),
		Subject: pkix.Name{
			CommonName: name,
		},
		DNSNames: []string{
			name,
		},
		NotBefore: time.Now().Add(
			-time.Hour,
		),
		NotAfter: time.Now().Add(
			time.Hour,
		),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
		},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}

	return identity, certPEM, certFile, keyFile
}

// Normal browser form POSTs serialize Origin as null under no-referrer, so
// preserving same-origin referrers is required by the strict Origin guard.
func TestGatewayFormPagesPreserveBrowserOrigin(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/login", "/"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			s, _, session, _ := webFixture(t)
			if path == "/login" {
				session = ""
			}
			page := webRequest(s, http.MethodGet, path, session, nil)
			if page.Code != http.StatusOK {
				t.Fatalf("form page returned %d", page.Code)
			}
			if policy := page.Header().Get("Referrer-Policy"); policy != "same-origin" {
				t.Fatalf("form page policy %q must preserve same-origin POST Origin and suppress cross-origin referrers", policy)
			}
		})
	}
}
