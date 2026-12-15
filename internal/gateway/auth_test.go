package gateway

import (
	"errors"
	"strings"
	"testing"

	"github.com/tredoe/osutil/user/crypt/sha512_crypt"
)

func TestGuestPasswordHashUsesFreshSaltAndValidatesInput(t *testing.T) {
	t.Parallel()
	first, err := GuestPasswordHash("desktop-secret")
	if err != nil {
		t.Fatal(err)
	}
	second, err := GuestPasswordHash("desktop-secret")
	if err != nil {
		t.Fatal(err)
	}
	if first == second || !strings.HasPrefix(first, "$6$") {
		t.Fatal("password hashes lack fresh SHA-512 crypt salts")
	}
	if err := sha512_crypt.New().Verify(first, []byte("desktop-secret")); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", strings.Repeat("x", 1025)} {
		if _, err := GuestPasswordHash(value); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid guest password accepted")
		}
	}
}
