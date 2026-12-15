package gateway

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tredoe/osutil/user/crypt/sha512_crypt"
)

func TestCreationRequiresGuestPassword(t *testing.T) {
	t.Parallel()
	valid := "a sample passphrase"
	for _, tc := range []struct {
		name                     string
		passwords, confirmations []string
	}{
		{"absent", nil, nil},
		{"empty", []string{""}, []string{""}},
		{"missing password", nil, []string{valid}},
		{"missing confirmation", []string{valid}, nil},
		{"mismatch", []string{valid}, []string{valid + " "}},
		{"duplicate password", []string{valid, valid}, []string{valid}},
		{"duplicate confirmation", []string{valid}, []string{valid, valid}},
		{"too few characters", []string{strings.Repeat("ø", 11)}, []string{strings.Repeat("ø", 11)}},
		{"too many bytes", []string{strings.Repeat("ø", 256)}, []string{strings.Repeat("ø", 256)}},
		{"only spaces", []string{strings.Repeat(" ", 12)}, []string{strings.Repeat(" ", 12)}},
		{"control", []string{valid + "\x00"}, []string{valid + "\x00"}},
		{"invalid UTF-8", []string{valid + "\xff"}, []string{valid + "\xff"}},
		{"login password", []string{"test-password"}, []string{"test-password"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, b, raw, sess := webFixture(t)
			form := url.Values{
				"csrf": {sess.csrf}, "name": {"desktop"},
				"guest_password": tc.passwords, "guest_password_confirm": tc.confirmations,
			}
			r := creationRequest(t, raw, sess.csrf)
			// Query parameters must never supply missing credentials.
			r.URL.RawQuery = "guest_password=query-passphrase&guest_password_confirm=query-passphrase"
			data := form.Encode()
			r.Body = io.NopCloser(strings.NewReader(data))
			r.ContentLength = int64(len(data))
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest || b.passwordHash != "" || len(b.calls) != 0 {
				t.Fatalf("invalid guest credentials reached creation, response %d", w.Code)
			}
			for _, field := range []string{"guest_password", "guest_password_confirm"} {
				if r.PostForm.Has(field) || r.Form.Has(field) {
					t.Fatalf("retained %s in request", field)
				}
				for _, value := range form[field] {
					if value != "" && strings.Contains(w.Body.String(), value) {
						t.Fatal("returned password in error")
					}
				}
			}
		})
	}
}

func TestGuestPasswordChecksAreSessionBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, b, raw, sess := webFixture(t)
		other, err := s.newSession("alice", "127.0.0.1", "test-password")
		if err != nil {
			t.Fatal(err)
		}
		key, second, ok := s.store.session(other, "127.0.0.1")
		if !ok || sess.loginPasswordTag == second.loginPasswordTag {
			t.Fatal("sessions share a password tag")
		}
		form := desktopForm(sess.csrf, "work", "", "test-password")
		for range 10 {
			if w := webRequest(s, http.MethodPost, "/vms", raw, form); w.Code != http.StatusBadRequest {
				t.Fatalf("expected rejection, got %d", w.Code)
			}
		}
		if w := webRequest(s, http.MethodPost, "/vms", raw, form); w.Code != http.StatusTooManyRequests {
			t.Fatalf("comparison limit returned %d", w.Code)
		}
		if !s.store.allowGuestPasswordCheck(key) || !s.store.allowLogin("127.0.0.1") {
			t.Fatal("guest checks exhausted the budget for other sessions or gateway logins")
		}
		time.Sleep(time.Minute)
		if w := webRequest(s, http.MethodPost, "/vms", raw, form); w.Code != http.StatusBadRequest || b.passwordHash != "" {
			t.Fatal("comparison window did not reset or password reuse succeeded")
		}
	})
}

func TestCreatedVMSeedsUseTheirOwnPasswords(t *testing.T) {
	t.Parallel()
	s, _, raw, sess := webFixture(t)
	manager, err := NewManager(managerTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Error(err)
		}
	})
	s.config.Backend = manager
	passwords := map[string]string{"first": "  blå &+æ abc ", "second": strings.Repeat("ø", 12)}
	for name, pw := range passwords {
		form := desktopForm(sess.csrf, name, DefaultImageID, pw)
		w := webRequest(s, http.MethodPost, "/vms", raw, form)
		if w.Code != http.StatusSeeOther || strings.Contains(w.Body.String(), pw) {
			t.Fatalf("create %s returned %d or disclosed the password", name, w.Code)
		}
	}
	vms, err := manager.List(t.Context(), "alice")
	if err != nil || len(vms) != len(passwords) {
		t.Fatalf("listing created VMs returned %d, %v", len(vms), err)
	}
	hashField := regexp.MustCompile(`hashed_passwd: (\$6\$[^\s]+)`)
	for _, vm := range vms {
		seed, err := os.ReadFile(filepath.Join(manager.directory(vm.ID), "seed.iso"))
		if err != nil {
			t.Fatal(err)
		}
		hashes := hashField.FindAllSubmatch(seed, -1)
		if len(hashes) != 1 || !validPasswordHash(string(hashes[0][1])) {
			t.Fatal("expected a single Linux password hash in the VM seed")
		}
		hash := string(hashes[0][1])
		if bytes.Contains(seed, []byte("test-password")) || sha512_crypt.New().Verify(hash, []byte("test-password")) == nil {
			t.Fatal("gateway credential reached seed")
		}
		for name, pw := range passwords {
			matches := sha512_crypt.New().Verify(hash, []byte(pw)) == nil
			if matches != (name == vm.Name) || bytes.Contains(seed, []byte(pw)) {
				t.Fatal("seed contains the wrong hash or plaintext password")
			}
		}
	}
}
