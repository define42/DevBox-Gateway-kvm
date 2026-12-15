package gateway

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/google/uuid"
)

const (
	testRelyingPartyOrigin = "https://gateway.test"
	verifiedPasskey        = protocol.FlagUserPresent | protocol.FlagUserVerified
)

type testPasskey struct {
	private *ecdsa.PrivateKey
	id      []byte
	user    string
}

func makePasskey(t *testing.T) testPasskey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	if _, err = rand.Read(id); err != nil {
		t.Fatal(err)
	}

	return testPasskey{private: key, id: id}
}

func passkeyJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func passkeyCBOR(t *testing.T, value any) []byte {
	t.Helper()
	data, err := webauthncbor.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func signPasskey(t *testing.T, key *ecdsa.PrivateKey, authData, clientData []byte) []byte {
	t.Helper()
	clientHash := sha256.Sum256(clientData)
	hash := sha256.Sum256(bytes.Join([][]byte{authData, clientHash[:]}, nil))
	sig, err := ecdsa.SignASN1(rand.Reader, key, hash[:])
	if err != nil {
		t.Fatal(err)
	}

	return sig
}

// Use real P-256 signatures and browser JSON. The tests exercise the normal
// WebAuthn verifier, including the RP ID hash, flags and signed client data.
func (k testPasskey) reply(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	id := base64.RawURLEncoding.EncodeToString(k.id)

	return passkeyJSON(t, map[string]any{"id": id, "rawId": id, "type": "public-key", "response": fields})
}

func passkeyData(flags protocol.AuthenticatorFlags, counter uint32) []byte {
	rp := sha256.Sum256([]byte("gateway.test"))
	data := append(rp[:], byte(flags))

	return binary.BigEndian.AppendUint32(data, counter)
}

type testAttestation struct {
	model          uuid.UUID
	signer         *ecdsa.PrivateKey
	leaf           []byte
	roots          string
	backupEligible bool
}

func (k testPasskey) registration(t *testing.T, challenge string, att *testAttestation) []byte {
	t.Helper()
	client := passkeyJSON(t, map[string]string{
		"type": "webauthn.create", "origin": testRelyingPartyOrigin, "challenge": challenge,
	})
	pub, err := k.private.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	cose := passkeyCBOR(t, map[int]any{1: 2, 3: -7, -1: 1, -2: pub[1:33], -3: pub[33:]})
	var model uuid.UUID
	flags := verifiedPasskey | protocol.FlagAttestedCredentialData
	if att != nil {
		model = att.model
		if att.backupEligible {
			flags |= protocol.FlagBackupEligible
		}
	}
	authData := append(passkeyData(flags, 0), model[:]...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(k.id)))
	authData = append(authData, k.id...)
	authData = append(authData, cose...)
	object := map[string]any{"authData": authData, "fmt": "none", "attStmt": map[string]any{}}
	if att != nil {
		object["fmt"] = "packed"
		object["attStmt"] = map[string]any{
			"alg": -7, "sig": signPasskey(t, att.signer, authData, client), "x5c": [][]byte{att.leaf},
		}
	}

	return k.reply(t, map[string]any{
		"clientDataJSON":    protocol.URLEncodedBase64(client),
		"attestationObject": protocol.URLEncodedBase64(passkeyCBOR(t, object)),
	})
}

func (k testPasskey) assertion(
	t *testing.T, challenge, origin string, flags protocol.AuthenticatorFlags, count uint32,
) []byte {
	t.Helper()
	client := passkeyJSON(t, map[string]string{"type": "webauthn.get", "origin": origin, "challenge": challenge})
	data := passkeyData(flags, count)

	return k.reply(t, map[string]any{
		"clientDataJSON":    protocol.URLEncodedBase64(client),
		"authenticatorData": protocol.URLEncodedBase64(data), "userHandle": k.user,
		"signature": protocol.URLEncodedBase64(signPasskey(t, k.private, data, client)),
	})
}

func passkeyServer(t *testing.T) (*Server, string) {
	t.Helper()
	accounts, err := OpenAccounts(filepath.Join(t.TempDir(), "state"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := accounts.Close(); err != nil {
			t.Error(err)
		}
	})
	invite, err := accounts.Bootstrap(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	service, err := newWebAuthnService("gateway.test:443", "", "")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		config: Config{Accounts: accounts, PublicAddress: "gateway.test:443", SessionTTL: time.Hour, MaxSessions: 16},
		store:  newSessionStore(), authSlots: make(chan struct{}, 8), fido: service,
	}

	return s, invite
}

func passkeyPost(t *testing.T, s *Server, path string, payload []byte, status int,
	verification string, cookies ...*http.Cookie,
) *http.Response {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, testRelyingPartyOrigin+"/auth/"+path, bytes.NewReader(payload))
	r.RemoteAddr = "127.0.0.1:50000"
	r.Header.Set("Origin", testRelyingPartyOrigin)
	r.Header.Set("Content-Type", "application/json")
	if verification != "" {
		r.Header.Set("X-Devbox-Verification", verification)
	}
	for _, cookie := range cookies {
		if cookie != nil {
			r.AddCookie(cookie)
		}
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s returned %d, want %d", path, w.Code, status)
	}

	return w.Result()
}

func passkeyCookie(t *testing.T, response *http.Response, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range response.Cookies() {
		if cookie.Name == name && cookie.Value != "" && cookie.Secure && cookie.HttpOnly &&
			cookie.SameSite == http.SameSiteStrictMode && cookie.Path == "/" {
			return cookie
		}
	}
	t.Fatalf("%s missing or insecure", name)

	return nil
}

type passkeyOptions struct {
	PublicKey struct {
		Challenge string `json:"challenge"`
		User      struct {
			ID string `json:"id"`
		} `json:"user"`
		AuthenticatorSelection protocol.AuthenticatorSelection      `json:"authenticatorSelection"`
		UserVerification       protocol.UserVerificationRequirement `json:"userVerification"`
		ExcludeCredentials     []protocol.CredentialDescriptor      `json:"excludeCredentials"`
		AllowCredentials       []protocol.CredentialDescriptor      `json:"allowCredentials"`
	} `json:"publicKey"`
}

func passkeyBegin(t *testing.T, s *Server, action, code, verification string, session *http.Cookie,
) (*http.Cookie, passkeyOptions) {
	t.Helper()
	body := passkeyJSON(t, webAuthnRequest{Action: action, Code: code})
	response := passkeyPost(t, s, "begin", body, http.StatusOK, verification, session)
	defer response.Body.Close()
	var options passkeyOptions
	if err := json.NewDecoder(response.Body).Decode(&options); err != nil {
		t.Fatal(err)
	}
	key := options.PublicKey
	if key.Challenge == "" {
		t.Fatal("missing challenge")
	}
	if action == "enroll" || action == "add" {
		sel := key.AuthenticatorSelection
		if key.User.ID == "" || sel.UserVerification != protocol.VerificationRequired ||
			sel.ResidentKey != protocol.ResidentKeyRequirementRequired {
			t.Fatal("registration did not require a discoverable credential and user verification")
		}
	} else if key.UserVerification != protocol.VerificationRequired ||
		(action == "login" && len(key.AllowCredentials) > 0) {
		t.Fatal("unexpected assertion policy")
	}

	return passkeyCookie(t, response, ceremonyCookie), options
}

func passkeyFinish(t *testing.T, s *Server, body []byte, cookies ...*http.Cookie) (webAuthnResult, *http.Response) {
	t.Helper()
	response := passkeyPost(t, s, "finish", body, http.StatusOK, "", cookies...)
	var result webAuthnResult
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || !result.OK {
		t.Fatal("missing successful result")
	}

	return result, response
}

func passkeyEnrollAdmin(t *testing.T, s *Server, invite string) testPasskey {
	t.Helper()
	first := makePasskey(t)
	cookie, opts := passkeyBegin(t, s, "enroll", invite, "", nil)
	first.user = opts.PublicKey.User.ID
	response := first.registration(t, opts.PublicKey.Challenge, nil)
	step, r := passkeyFinish(t, s, response, cookie)
	defer r.Body.Close()
	if step.Code == "" || step.Code == invite {
		t.Fatal("missing fresh backup enrollment code")
	}
	if _, err := s.config.Accounts.Enrollment(t.Context(), invite); err == nil {
		t.Fatal("first invitation reused")
	}

	cookie, opts = passkeyBegin(t, s, "enroll", step.Code, "", nil)
	if opts.PublicKey.User.ID != first.user || len(opts.PublicKey.ExcludeCredentials) != 1 {
		t.Fatal("incorrect backup key registration")
	}
	backup := makePasskey(t)
	done, r2 := passkeyFinish(t, s, backup.registration(t, opts.PublicKey.Challenge, nil), cookie)
	defer r2.Body.Close()
	if done.Code != "" {
		t.Fatal("extra invite issued")
	}

	return first
}

func TestWebAuthnEnrollmentLoginAndStepUp(t *testing.T) {
	t.Parallel()
	s, invite := passkeyServer(t)
	key := passkeyEnrollAdmin(t, s, invite)
	cookie, options := passkeyBegin(t, s, "login", "", "", nil)
	signature := key.assertion(t, options.PublicKey.Challenge, testRelyingPartyOrigin, verifiedPasskey, 1)
	result, r := passkeyFinish(t, s, signature, cookie)
	defer r.Body.Close()
	session := passkeyCookie(t, r, sessionCookie)
	if result.Verification != "" {
		t.Fatal("ordinary login granted a step-up")
	}
	repeated := passkeyPost(t, s, "finish", signature, http.StatusUnauthorized, "", cookie)
	defer repeated.Body.Close()
	cookie, options = passkeyBegin(t, s, "verify", "", "", session)
	if len(options.PublicKey.AllowCredentials) != 2 {
		t.Fatal("wrong step-up credential list")
	}
	signature = key.assertion(t, options.PublicKey.Challenge, testRelyingPartyOrigin, verifiedPasskey, 2)
	verified, verifyResponse := passkeyFinish(t, s, signature, cookie, session)
	defer verifyResponse.Body.Close()
	if verified.Verification == "" {
		t.Fatal("no verification token")
	}
	cookie, options = passkeyBegin(t, s, "add", "", verified.Verification, session)
	third := makePasskey(t)
	_, addResponse := passkeyFinish(t, s, third.registration(t, options.PublicKey.Challenge, nil), cookie, session)
	defer addResponse.Body.Close()
	reused := passkeyPost(t, s, "begin", passkeyJSON(t, webAuthnRequest{Action: "add"}),
		http.StatusUnauthorized, verified.Verification, session)
	defer reused.Body.Close()
	account, err := s.config.Accounts.ByName(t.Context(), "alice")
	if err != nil || !account.Active() || len(account.Credentials) != 3 {
		t.Fatal("backup credential missing")
	}
}

func TestWebAuthnRejectsInvalidAssertions(t *testing.T) {
	t.Parallel()
	s, invite := passkeyServer(t)
	key := passkeyEnrollAdmin(t, s, invite)
	for _, tc := range []struct {
		origin string
		flags  protocol.AuthenticatorFlags
		stale  bool
	}{
		{"https://gateway.test:8444", verifiedPasskey, false},
		{testRelyingPartyOrigin, protocol.FlagUserPresent, false},
		{testRelyingPartyOrigin, verifiedPasskey, true},
	} {
		cookie, options := passkeyBegin(t, s, "login", "", "", nil)
		challenge := options.PublicKey.Challenge
		if tc.stale {
			challenge += "x"
		}
		body := key.assertion(t, challenge, tc.origin, tc.flags, 1)
		rejected := passkeyPost(t, s, "finish", body, http.StatusUnauthorized, "", cookie)
		if err := rejected.Body.Close(); err != nil {
			t.Fatal(err)
		}
		retry := key.assertion(t, options.PublicKey.Challenge, testRelyingPartyOrigin, verifiedPasskey, 1)
		consumed := passkeyPost(t, s, "finish", retry, http.StatusUnauthorized, "", cookie)
		if err := consumed.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func makeTestAttestation(t *testing.T) testAttestation {
	t.Helper()
	parent := makePasskey(t).private
	leaf := makePasskey(t).private
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test authenticator CA"},
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &parent.PublicKey, parent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "root.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER})
	if err = os.WriteFile(path, block, 0o600); err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(2), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
		NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		Subject: pkix.Name{
			CommonName: "Test key", Country: []string{"US"}, Organization: []string{"Gateway"},
			OrganizationalUnit: []string{"Authenticator Attestation"},
		},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, ca, &leaf.PublicKey, parent)
	if err != nil {
		t.Fatal(err)
	}

	return testAttestation{model: uuid.New(), signer: leaf, leaf: der, roots: path}
}

func TestWebAuthnHardwareAttestation(t *testing.T) {
	t.Parallel()
	s, invite := passkeyServer(t)
	att := makeTestAttestation(t)
	other := makeTestAttestation(t)
	service, err := newWebAuthnService("gateway.test:443", att.roots, att.model.String())
	if err != nil {
		t.Fatal(err)
	}
	s.fido = service
	key := makePasskey(t)
	wrongModel, wrongRoot, synced := att, other, att
	wrongModel.model = other.model
	wrongRoot.model = att.model
	synced.backupEligible = true
	for _, invalid := range []*testAttestation{nil, &wrongModel, &wrongRoot, &synced} {
		cookie, opts := passkeyBegin(t, s, "enroll", invite, "", nil)
		body := key.registration(t, opts.PublicKey.Challenge, invalid)
		rejected := passkeyPost(t, s, "finish", body, http.StatusUnauthorized, "", cookie)
		if err = rejected.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	cookie, opts := passkeyBegin(t, s, "enroll", invite, "", nil)
	key.user = opts.PublicKey.User.ID
	step, r := passkeyFinish(t, s, key.registration(t, opts.PublicKey.Challenge, &att), cookie)
	defer r.Body.Close()
	if step.Code == "" {
		t.Fatal("approved hardware identity rejected")
	}
	cookie, opts = passkeyBegin(t, s, "enroll", step.Code, "", nil)
	backup := makePasskey(t).registration(t, opts.PublicKey.Challenge, &att)
	_, registered := passkeyFinish(t, s, backup, cookie)
	defer registered.Body.Close()

	// Recheck the attestation retained in SQLite, including after a root change.
	cookie, opts = passkeyBegin(t, s, "login", "", "", nil)
	body := key.assertion(t, opts.PublicKey.Challenge, testRelyingPartyOrigin, verifiedPasskey, 1)
	_, login := passkeyFinish(t, s, body, cookie)
	defer login.Body.Close()
	s.fido, err = newWebAuthnService(s.config.PublicAddress, other.roots, att.model.String())
	if err != nil {
		t.Fatal(err)
	}
	cookie, opts = passkeyBegin(t, s, "login", "", "", nil)
	body = key.assertion(t, opts.PublicKey.Challenge, testRelyingPartyOrigin, verifiedPasskey, 2)
	denied := passkeyPost(t, s, "finish", body, http.StatusUnauthorized, "", cookie)
	defer denied.Body.Close()
}

func TestWebAuthnPolicyAndOrigins(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"127.0.0.1:8443", "[::1]:8443", "com:443", "co.uk:443", "gateway.test"} {
		if _, err := newWebAuthnService(addr, "", ""); err == nil {
			t.Fatalf("invalid RP accepted: %s", addr)
		}
	}
	service, err := newWebAuthnService("LocalHost:443", "", "")
	if err != nil || service.rp.Config.RPOrigins[0] != "https://localhost" {
		t.Fatal("HTTPS origin normalization failed")
	}
	service, err = newWebAuthnService("gateway.test:8443", "", "")
	if err != nil || service.rp.Config.RPOrigins[0] != "https://gateway.test:8443" {
		t.Fatal("HTTPS origin lost non-default port")
	}
	att := makeTestAttestation(t)
	for _, tc := range []struct{ ca, models string }{
		{att.roots, ""},
		{"", att.model.String()},
		{att.roots, "invalid"},
		{att.roots, uuid.Nil.String()},
		{filepath.Join(t.TempDir(), "missing.pem"), att.model.String()},
	} {
		if _, err := newWebAuthnService("gateway.test:443", tc.ca, tc.models); err == nil {
			t.Fatal("partial hardware policy accepted")
		}
	}
}

func TestWebAuthnEnrollmentRequiresCodeAndCookie(t *testing.T) {
	t.Parallel()
	s, invite := passkeyServer(t)
	missing := passkeyPost(t, s, "begin", passkeyJSON(t, webAuthnRequest{Action: "enroll"}), http.StatusBadRequest, "")
	defer missing.Body.Close()
	denied := passkeyPost(t, s, "begin", passkeyJSON(t, webAuthnRequest{Action: "enroll", Code: "expired"}),
		http.StatusUnauthorized, "")
	defer denied.Body.Close()
	cookie, opts := passkeyBegin(t, s, "enroll", invite, "", nil)
	reply := makePasskey(t).registration(t, opts.PublicKey.Challenge, nil)
	noCookie := passkeyPost(t, s, "finish", reply, http.StatusUnauthorized, "")
	defer noCookie.Body.Close()
	id, _ := tokenKey(cookie.Value)
	s.fido.pending[id].data.Expires = time.Now().Add(-time.Minute)
	expired := passkeyPost(t, s, "finish", reply, http.StatusUnauthorized, "", cookie)
	defer expired.Body.Close()
	account, err := s.config.Accounts.Enrollment(t.Context(), invite)
	if err != nil || len(account.Credentials) != 0 {
		t.Fatal("failed challenge consumed invitation or enrolled key")
	}
}

func TestWebAuthnVerificationBoundToSession(t *testing.T) {
	t.Parallel()
	s, invite := passkeyServer(t)
	key := passkeyEnrollAdmin(t, s, invite)
	account, err := s.config.Accounts.ByName(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	issue := func() *http.Cookie {
		raw, sessionErr := s.newLoginSession(account, "127.0.0.1")
		if sessionErr != nil {
			t.Fatal(sessionErr)
		}

		return &http.Cookie{
			Name: sessionCookie, Value: raw, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		}
	}
	first, second := issue(), issue()
	cookie, opts := passkeyBegin(t, s, "verify", "", "", first)
	reply := key.assertion(t, opts.PublicKey.Challenge, testRelyingPartyOrigin, verifiedPasskey, 1)
	denied := passkeyPost(t, s, "finish", reply, http.StatusUnauthorized, "", cookie, second)
	defer denied.Body.Close()
	body := passkeyJSON(t, webAuthnRequest{Action: "verify"})
	for range 19 {
		response := passkeyPost(t, s, "begin", body, http.StatusOK, "", first)
		if err = response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	limited := passkeyPost(t, s, "begin", body, http.StatusTooManyRequests, "", first)
	defer limited.Body.Close()
	passkeyBegin(t, s, "verify", "", "", second)
	passkeyBegin(t, s, "login", "", "", nil)
}
