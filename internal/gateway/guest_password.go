package gateway

import (
	"crypto/sha256"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf16"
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

// The guest uses libxcrypt (512 bytes including NUL). RDP Unicode passwords
// allow 512 bytes including a two-byte terminator.
func validDesktopPassword(password string) bool {
	return len(password) <= 511 && utf8.ValidString(password) && utf8.RuneCountInString(password) >= 12 &&
		len(utf16.Encode([]rune(password))) <= 255 && strings.TrimSpace(password) != "" &&
		strings.IndexFunc(password, unicode.IsControl) < 0
}

func (s *Server) creationPasswordHash(
	w http.ResponseWriter, r *http.Request, key [sha256.Size]byte, sess browserSession, password, confirm string,
) (string, vmAccess, bool) {
	var access vmAccess
	if !validDesktopPassword(password) {
		http.Error(w, "Choose a DevBox password with at least 12 characters, at most 255 UTF-16 units "+
			"and 511 UTF-8 bytes. Avoid blank passwords and control characters.", http.StatusBadRequest)

		return "", access, false
	}
	if password != confirm {
		http.Error(w, "DevBox passwords must match.", http.StatusBadRequest)

		return "", access, false
	}
	if !s.store.allowGuestPasswordCheck(key) {
		http.Error(w, "Too many requests. Please wait a minute and try again.", http.StatusTooManyRequests)

		return "", access, false
	}
	select {
	case s.authSlots <- struct{}{}:
		defer func() { <-s.authSlots }()
	default:
		http.Error(w, "Password processing is busy. Please try again shortly.", http.StatusServiceUnavailable)

		return "", access, false
	}
	hash, err := GuestPasswordHash(password)
	if err == nil && r.Context().Err() == nil && s.config.Accounts != nil {
		access.subject, access.version = sess.subject, sess.version
		access.hash, err = rdpPasswordHash(password)
	}
	if err != nil || r.Context().Err() != nil {
		http.Error(w, "Cannot set the DevBox password. Please try again.", http.StatusServiceUnavailable)

		return "", vmAccess{}, false
	}

	return hash, access, true
}
