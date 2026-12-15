package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/tredoe/osutil/user/crypt/sha512_crypt"
)

func validOwner(s string) bool {
	if len(s) == 0 || len(s) > 32 || (s[0] != '_' && (s[0] < 'a' || s[0] > 'z')) {
		return false
	}
	for _, c := range s {
		if c != '_' && c != '.' && c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}

	return true
}

// GuestPasswordHash derives a salted SHA-512 crypt hash for a cloud-init guest account.
// The plaintext is never stored by the gateway.
func GuestPasswordHash(password string) (string, error) {
	if password == "" || len(password) > 1024 {
		return "", fmt.Errorf("%w: guest password must contain 1–1024 bytes", ErrInvalid)
	}
	var salt [8]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}

	return sha512_crypt.New().Generate([]byte(password), []byte("$6$rounds=100000$"+hex.EncodeToString(salt[:])+"$"))
}
