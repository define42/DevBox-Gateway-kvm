package gateway

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"time"
)

const deleteVMPurpose = "delete-vm"

// The zero scope is for existing non-deletion actions. A delete assertion is
// restricted to the VM selected before issuing the WebAuthn challenge.
type verificationScope struct {
	Purpose string `json:"purpose,omitempty"`
	VM      string `json:"vm,omitempty"`
}

// Each sensitive change requires a just-completed assertion for this session.
// Return the nonce to the requesting tab only. The store retains a digest.
func (s *Server) markVerified(r *http.Request, user Account, scope verificationScope) (string, bool) {
	key, sess, ok := s.requestSession(r)
	if !ok || !user.Active() || sess.subject != user.ID || user.Version != sess.version {
		return "", false
	}
	token, err := randomToken()
	if err != nil {
		return "", false
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	live := s.store.sessions[key]
	if live == nil || !time.Now().Before(live.expires) {
		return "", false
	}
	live.verification, _ = tokenKey(token)
	live.verifiedScope = scope
	live.verifiedUntil = minTime(time.Now().Add(time.Minute), live.expires)

	return token, true
}

func (s *Server) consumeVerification(r *http.Request, scope verificationScope) bool {
	digest, ok := tokenKey(r.Header.Get("X-Devbox-Verification"))
	if !ok {
		return false
	}
	key, _, ok := s.requestSession(r)
	if !ok {
		return false
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	live := s.store.sessions[key]
	if live == nil || live.verifiedScope != scope || !time.Now().Before(live.verifiedUntil) ||
		subtle.ConstantTimeCompare(live.verification[:], digest[:]) != 1 {
		return false
	}
	live.verifiedUntil = time.Time{}
	live.verifiedScope = verificationScope{}
	clear(live.verification[:])

	return true
}

func (s *sessionStore) revokeAccount(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, sess := range s.sessions {
		if sess.subject == id {
			s.revokeLocked(key)
		}
	}
}

func (s *sessionStore) disconnectVM(vm string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for token, grant := range s.grants {
		if grant.vm == vm {
			delete(s.grants, token)
		}
	}
	for _, sess := range s.sessions {
		for lease := range sess.connections {
			if lease.vm == vm {
				lease.cancel()
			}
		}
	}
}

type securityKeyView struct {
	ID, Fingerprint string
}
type securityView struct {
	AccountID string
	Users     []accountSummary
	Keys      []securityKeyView
	CanRemove bool
	CanAdd    bool
}

func (s *Server) securityPage(w http.ResponseWriter, r *http.Request) {
	_, sess, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	db := s.config.Accounts
	account, err := db.ByID(r.Context(), sess.subject)
	if err != nil || !account.Active() {
		http.Error(w, "Sign in again.", http.StatusUnauthorized)

		return
	}
	view := securityView{AccountID: account.ID, CanRemove: len(account.Credentials) > account.requiredKeys()}
	view.CanAdd = len(account.Credentials) < maxAccountKeys
	for _, cred := range account.Credentials {
		short := sha256.Sum256(cred.ID)
		view.Keys = append(view.Keys, securityKeyView{
			ID: base64.RawURLEncoding.EncodeToString(cred.ID), Fingerprint: hex.EncodeToString(short[:6]),
		})
	}
	if sess.IsAdmin {
		view.Users, err = db.List(r.Context())
		if err != nil {
			http.Error(w, "Cannot load accounts.", http.StatusServiceUnavailable)

			return
		}
	}
	vms, err := s.config.Backend.List(r.Context(), sess.owner)
	if err != nil {
		http.Error(w, "Cannot load desktops.", http.StatusServiceUnavailable)

		return
	}
	data := pageData{User: sess.owner, CSRF: sess.csrf, Admin: sess.IsAdmin, Security: &view}
	for _, vm := range vms {
		if vm.Owner == sess.owner {
			data.VMs = append(data.VMs, vm)
		}
	}
	s.render(w, http.StatusOK, "security.html", data)
}

func (s *Server) securityAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	password := takeFormSecret(r, "guest_password")
	confirmation := takeFormSecret(r, "guest_password_confirm")
	key, sess, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	action := r.PathValue("action")
	if !sess.IsAdmin && action != "reset-rdp" && action != "remove-key" {
		webAuthnError(w, http.StatusForbidden, "Administrator access is required.")

		return
	}
	if !s.consumeVerification(r, verificationScope{}) {
		webAuthnError(w, http.StatusForbidden, "Verify your passkey again before making changes.")

		return
	}
	if action == "reset-rdp" {
		s.resetDesktopPassword(w, r, key, sess, password, confirmation)

		return
	}
	target := r.PostForm.Get("id")
	ctx := r.Context()
	accounts := s.config.Accounts
	actor := Account{ID: sess.subject, Version: sess.version}
	var code string
	var err error
	switch action {
	case "invite":
		code, err = accounts.Invite(ctx, actor, r.PostForm.Get("username"), r.PostForm.Get("admin") == "on")
	case "disable", "enable":
		err = accounts.SetDisabled(ctx, actor, target, action == "disable")
	case "replace-invitation":
		code, err = accounts.ReplaceInvitation(ctx, actor, target)
	case "remove-key":
		target = sess.subject
		var credential []byte
		credential, err = base64.RawURLEncoding.DecodeString(r.PostForm.Get("key"))
		if err == nil {
			err = accounts.RemoveKey(ctx, actor, credential)
		}
	default:
		http.NotFound(w, r)

		return
	}
	if err != nil {
		webAuthnError(w, http.StatusConflict, "Cannot make this change. Check the username, role and registered keys.")

		return
	}
	if action != "invite" && action != "replace-invitation" {
		s.store.revokeAccount(target)
	}
	if action == "invite" {
		target = r.PostForm.Get("username")
	}
	s.audit.record(auditEvent{
		Event: "account." + action, Outcome: "success", Peer: clientIP(r.RemoteAddr), Actor: sess.subject, Target: target,
	})
	webAuthnReply(w, http.StatusOK, webAuthnResult{OK: true, Code: code})
}

func (s *Server) resetDesktopPassword(w http.ResponseWriter, r *http.Request, key [sha256.Size]byte,
	sess browserSession, password, confirmation string,
) {
	vm, err := s.ownedVM(r, sess.owner, r.PostForm.Get("vm"))
	if err != nil {
		webAuthnError(w, http.StatusNotFound, "Desktop unavailable.")

		return
	}
	if !validDesktopPassword(password) || password != confirmation {
		webAuthnError(w, http.StatusBadRequest, "Enter matching passwords with 12–255 characters and up to 511 UTF-8 bytes.")

		return
	}
	if !s.store.allowGuestPasswordCheck(key) {
		webAuthnError(w, http.StatusTooManyRequests, "Wait a minute and try again.")

		return
	}
	select {
	case s.authSlots <- struct{}{}:
		defer func() { <-s.authSlots }()
	default:
		webAuthnError(w, http.StatusServiceUnavailable, "Password processing is busy. Please try again.")

		return
	}
	hash, err := rdpPasswordHash(password)
	if err != nil || s.config.Accounts.resetRDP(r.Context(), sess, vm.ID, hash) != nil {
		webAuthnError(w, http.StatusConflict, "Cannot change the RDP password.")

		return
	}
	s.store.disconnectVM(vm.ID)
	s.audit.record(auditEvent{
		Event: "account.reset-rdp", Outcome: "success", Peer: clientIP(r.RemoteAddr), Actor: sess.subject, Target: vm.ID,
	})
	webAuthnReply(w, http.StatusOK, webAuthnResult{OK: true})
}
