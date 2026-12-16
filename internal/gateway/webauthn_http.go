package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

type webAuthnRequest struct {
	Action string `json:"action"`
	Code   string `json:"code,omitempty"`
	verificationScope
}

type webAuthnResult struct {
	Verification string `json:"verification,omitempty"`
	OK           bool   `json:"ok"`
	Code         string `json:"code,omitempty"`
	Error        string `json:"error,omitempty"`
}

func (s *Server) registerWebAuthn(mux *http.ServeMux) {
	mux.HandleFunc("POST /auth/begin", withRequestTimeout(ordinaryHTTPTimeout, s.webAuthnRequest))
	mux.HandleFunc("POST /auth/finish", withRequestTimeout(ordinaryHTTPTimeout, s.webAuthnRequest))
}

func webAuthnReply(w http.ResponseWriter, status int, reply any) {
	content, err := json.Marshal(reply)
	if err != nil {
		http.Error(w, "Authentication unavailable.", http.StatusInternalServerError)

		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(content)
}

func webAuthnError(w http.ResponseWriter, status int, message string) {
	webAuthnReply(w, status, webAuthnResult{Error: message})
}

// Reject simple cross-site form posts. The outer HTTP handler also verifies
// Host and Origin. Each response is tied to a short-lived HttpOnly cookie.
func (s *Server) webAuthnRequest(w http.ResponseWriter, r *http.Request) {
	audit := auditEvent{Event: "webauthn", Peer: clientIP(r.RemoteAddr), Stage: "begin", Outcome: "failure"}
	if r.URL.Path == "/auth/finish" {
		audit.Stage = "finish"
	}
	defer func() {
		// Issuing a challenge alone does not establish an identity.
		if audit.Stage == "finish" || audit.Outcome != "success" {
			s.audit.record(audit)
		}
	}()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || len(r.Header.Values("Origin")) != 1 ||
		r.Header.Get("Origin") != s.fido.rp.Config.RPOrigins[0] {
		webAuthnError(w, http.StatusForbidden, "Use the gateway sign-in page.")

		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		webAuthnError(w, http.StatusBadRequest, "Invalid request.")

		return
	}
	select {
	case s.authSlots <- struct{}{}:
		defer func() { <-s.authSlots }()
	default:
		webAuthnError(w, http.StatusServiceUnavailable, "Authentication is busy. Please try again shortly.")

		return
	}
	if r.URL.Path == "/auth/begin" {
		s.beginWebAuthn(w, r, body, &audit)

		return
	}
	s.finishWebAuthn(w, r, body, &audit)
}

func ceremonyCookieValue(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: ceremonyCookie, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	}
}

func (s *Server) beginWebAuthn(w http.ResponseWriter, r *http.Request, body []byte, audit *auditEvent) {
	var request webAuthnRequest
	if len(body) > 4096 || json.Unmarshal(body, &request) != nil || (request.Action == "enroll") != (request.Code != "") {
		webAuthnError(w, http.StatusBadRequest, "Select a sign-in or registration action.")

		return
	}
	switch request.Action {
	case "login", "enroll", "add", "verify":
		audit.Event = "webauthn." + request.Action
	}
	key, session, signedIn := s.requestSession(r)
	audit.Actor = session.subject
	if signedIn != (request.Action == "add" || request.Action == "verify") {
		webAuthnError(w, http.StatusUnauthorized, "Reload the page and try again.")

		return
	}
	if (signedIn && !s.store.allowWebAuthnCheck(key)) || (!signedIn && !s.store.allowLogin(audit.Peer)) {
		s.audit.count(auditWebLimit)
		webAuthnError(w, http.StatusTooManyRequests, "Too many requests. Please wait a minute and try again.")

		return
	}
	if request.verificationScope != (verificationScope{}) {
		if request.Action != "verify" || request.Purpose != deleteVMPurpose || request.VM == "" {
			webAuthnError(w, http.StatusBadRequest, "Select a desktop to delete.")

			return
		}
		if err := s.checkDeletionTarget(r, session, request.VM); err != nil {
			status, message := backendError(err)
			webAuthnError(w, status, message)

			return
		}
	}
	ceremony := &webAuthnCeremony{
		action: request.Action, ip: audit.Peer, session: key, subject: session.subject, version: session.version,
		scope: request.verificationScope,
	}
	options, err := s.webAuthnOptions(r, ceremony, request.Code)
	if err != nil {
		webAuthnError(w, http.StatusUnauthorized, "Cannot start authentication. Check your invitation or sign in again.")

		return
	}
	raw, err := randomToken()
	if err != nil || !s.fido.remember(raw, ceremony) {
		webAuthnError(w, http.StatusServiceUnavailable, "Authentication is busy. Please try again shortly.")

		return
	}
	http.SetCookie(w, ceremonyCookieValue(raw, int(ceremonyLifetime/time.Second)))
	audit.Outcome = "success"
	webAuthnReply(w, http.StatusOK, options)
}

func (s *Server) webAuthnOptions(r *http.Request, c *webAuthnCeremony, code string) (any, error) {
	var (
		account Account
		options any
		err     error
	)
	switch c.action {
	case "login":
		options, c.data, err = s.fido.rp.BeginDiscoverableLogin()

		return options, err
	case "enroll":
		account, err = s.config.Accounts.Enrollment(r.Context(), code)
		if err != nil || account.Disabled {
			return nil, ErrAuthentication
		}
		digest := sha256.Sum256([]byte(code))
		c.invitation = digest[:]
	case "add", "verify":
		if c.action == "add" && !s.consumeVerification(r, verificationScope{}) {
			return nil, ErrAuthentication
		}
		account, err = s.config.Accounts.ByID(r.Context(), c.subject)
		if err != nil || !account.Active() || c.version != account.Version {
			return nil, ErrAuthentication
		}
	default:
		return nil, ErrAuthentication
	}
	c.subject, c.version = account.ID, account.Version
	if c.action == "verify" {
		options, c.data, err = s.fido.rp.BeginLogin(&account)
	} else {
		excluded := webauthn.Credentials(account.Credentials).CredentialDescriptors()
		options, c.data, err = s.fido.rp.BeginRegistration(&account,
			webauthn.WithExclusions(excluded), webauthn.WithExtensions(webauthn.WithExtensionCredProps()))
	}

	return options, err
}

func (s *Server) finishWebAuthn(w http.ResponseWriter, r *http.Request, body []byte, audit *auditEvent) {
	cookie, err := r.Cookie(ceremonyCookie)
	if err != nil {
		webAuthnError(w, http.StatusUnauthorized, "Authentication expired. Please try again.")

		return
	}
	http.SetCookie(w, ceremonyCookieValue("", -1))
	c := s.fido.take(cookie.Value, audit.Peer)
	if c == nil {
		webAuthnError(w, http.StatusUnauthorized, "Authentication expired. Please try again.")

		return
	}
	audit.Event = "webauthn." + c.action
	result, err := s.validateWebAuthn(w, r, c, body)
	audit.Actor = c.subject
	if err != nil {
		webAuthnError(w, http.StatusUnauthorized, "Unable to verify this security key. Try again with an approved key.")

		return
	}
	audit.Outcome = "success"
	webAuthnReply(w, http.StatusOK, result)
}

func (s *Server) validateWebAuthn(
	w http.ResponseWriter, r *http.Request, c *webAuthnCeremony, body []byte,
) (webAuthnResult, error) {
	key, session, signedIn := s.requestSession(r)
	if c.action == "verify" || c.action == "add" {
		if !signedIn || key != c.session || c.subject != session.subject || c.version != session.version {
			return webAuthnResult{}, ErrAuthentication
		}
	} else if signedIn {
		return webAuthnResult{}, ErrAuthentication
	}

	if c.action == "add" || c.action == "enroll" {
		account, err := s.config.Accounts.ByID(r.Context(), c.subject)
		if err != nil || account.Disabled || account.Version != c.version {
			return webAuthnResult{}, ErrAuthentication
		}
		response, err := protocol.ParseCredentialCreationResponseBytes(body)
		if err != nil {
			return webAuthnResult{}, ErrAuthentication
		}
		credential, err := s.fido.rp.CreateCredential(&account, *c.data, response)
		if err != nil || !bytes.Equal(credential.ID, response.RawID) || !s.fido.accepts(credential) {
			return webAuthnResult{}, ErrAuthentication
		}

		code, err := s.config.Accounts.AddKeyDigest(r.Context(), c.subject, c.invitation, c.version, *credential)

		return webAuthnResult{OK: true, Code: code}, err
	}
	account, err := s.verifyAssertion(r, c, body)
	if err != nil {
		return webAuthnResult{}, ErrAuthentication
	}
	if c.action == "login" {
		c.subject = account.ID

		return webAuthnResult{OK: true}, s.completeLogin(w, r, account)
	}
	nonce, ok := s.markVerified(r, account, c.scope)
	if !ok {
		return webAuthnResult{}, ErrAuthentication
	}

	return webAuthnResult{OK: true, Verification: nonce}, nil
}

func (s *Server) verifyAssertion(r *http.Request, c *webAuthnCeremony, body []byte) (Account, error) {
	response, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		return Account{}, ErrAuthentication
	}
	id := c.subject
	if c.action == "login" {
		handle := response.Response.UserHandle
		if len(handle) == 0 || len(handle) > 64 {
			return Account{}, ErrAuthentication
		}
		id = string(handle)
	}
	account, err := s.config.Accounts.ByID(r.Context(), id)
	if err != nil || !account.Active() || (c.action == "verify" && account.Version != c.version) {
		return Account{}, ErrAuthentication
	}
	var credential *webauthn.Credential
	if c.action == "login" {
		lookup := func(_, userHandle []byte) (webauthn.User, error) {
			if !bytes.Equal(account.WebAuthnID(), userHandle) {
				return nil, ErrAuthentication
			}

			return &account, nil
		}
		_, credential, err = s.fido.rp.ValidatePasskeyLogin(lookup, *c.data, response)
	} else {
		credential, err = s.fido.rp.ValidateLogin(&account, *c.data, response)
	}
	if err != nil || !s.fido.accepts(credential) {
		return Account{}, ErrAuthentication
	}
	if err = s.config.Accounts.UpdateKey(r.Context(), account.ID, account.Version, *credential); err != nil {
		return Account{}, ErrAuthentication
	}

	return account, nil
}
