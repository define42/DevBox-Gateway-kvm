package gateway

import (
	"crypto/hmac"
	"crypto/sha256"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Accept a single body value only. Drop both form references before any
// authentication, error rendering or long-running image copy.
func takeFormSecret(r *http.Request, name string) string {
	values := r.PostForm[name]
	r.PostForm.Del(name)
	r.Form.Del(name)
	if len(values) != 1 {
		return ""
	}

	return values[0]
}

func (s *Server) creationPasswordHash(
	w http.ResponseWriter, r *http.Request, key [sha256.Size]byte, sess browserSession, password, confirm string,
) (string, bool) {
	// Leave room for the terminating NUL in libxcrypt's 512-byte passphrase buffer.
	if len(password) > 511 || !utf8.ValidString(password) || utf8.RuneCountInString(password) < 12 ||
		strings.TrimSpace(password) == "" || strings.IndexFunc(password, unicode.IsControl) >= 0 {
		http.Error(w, "Use at least 12 characters and at most 511 UTF-8 bytes for the DevBox password. "+
			"Avoid blank passwords and control characters.", http.StatusBadRequest)

		return "", false
	}
	if password != confirm {
		http.Error(w, "DevBox passwords must match.", http.StatusBadRequest)

		return "", false
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		http.Error(w, "Please sign in again.", http.StatusUnauthorized)

		return "", false
	}
	if !s.store.allowGuestPasswordCheck(key) {
		http.Error(w, "Too many password checks. Please wait a minute and try again.", http.StatusTooManyRequests)

		return "", false
	}
	tag := loginPasswordTag(cookie.Value, password)
	if hmac.Equal(tag[:], sess.loginPasswordTag[:]) {
		http.Error(w, "Choose a DevBox password different from your gateway password.", http.StatusBadRequest)

		return "", false
	}
	select {
	case s.authSlots <- struct{}{}:
		defer func() { <-s.authSlots }()
	default:
		http.Error(w, "Password processing is busy. Please try again shortly.", http.StatusServiceUnavailable)

		return "", false
	}
	hash, err := GuestPasswordHash(password)
	if err != nil || r.Context().Err() != nil {
		http.Error(w, "Cannot set the DevBox password. Please try again.", http.StatusServiceUnavailable)

		return "", false
	}

	return hash, true
}
