package gateway

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGuestIdleLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, existing, want string
	}{
		{"stock GNOME", "", "user-db:user"},
		{"local profile", "etc/dconf/profile/user", "user-db:user\nsystem-db:local"},
		{"vendor profile", "usr/share/dconf/profile/user", "user-db:user\nsystem-db:vendor"},
		{"other desktop", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			write := func(name, data string, mode os.FileMode) {
				t.Helper()
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(data), mode); err != nil {
					t.Fatal(err)
				}
			}
			read := func(name string) string {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(root, "etc/dconf", name))
				if err != nil {
					t.Fatal(err)
				}

				return string(data)
			}
			if tc.existing != "" {
				write(tc.existing, tc.want, 0o600)
			}
			if tc.want != "" {
				write("usr/bin/gnome-shell", "", 0o700)
			}
			write("usr/bin/restorecon", "#!/bin/sh\nexit 0\n", 0o700)
			// A gateway host need not have GNOME installed. Check the compile
			// call and inspect the keyfiles supplied to dconf in the guest.
			write("usr/bin/dconf", `#!/bin/sh
set -eu
[ "$1" = compile ] && [ "$3" = "$2.d" ] || exit 1
[ -s "$3/00-idle-lock" ] && [ -s "$3/locks/00-idle-lock" ] || exit 1
printf compiled >"$2"
`, 0o700)
			for range 2 {
				cmd := exec.CommandContext(t.Context(), "sh", "guest/idle-lock.sh", root)
				cmd.Env = []string{"PATH=" + root + "/usr/bin:/usr/bin:/bin"}
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("guest idle lock setup failed: %v\n%s", err, out)
				}
			}
			if tc.want == "" {
				if _, err := os.Stat(filepath.Join(root, "etc/dconf")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("configured GNOME policy on another desktop")
				}

				return
			}
			profile := read("profile/user")
			if !slices.Equal(strings.Fields(profile), strings.Fields(tc.want+"\nsystem-db:devbox")) {
				t.Fatalf("unexpected dconf profile after re-running setup: %q", profile)
			}
			if read("db/devbox") != "compiled" {
				t.Fatal("missing compiled policy")
			}
			settings := read("db/devbox.d/00-idle-lock")
			locks := strings.Fields(read("db/devbox.d/locks/00-idle-lock"))
			for _, entry := range []struct{ group, key, value string }{
				{"session", "idle-delay", "uint32 300"},
				{"screensaver", "lock-enabled", "true"},
				{"screensaver", "lock-delay", "uint32 0"},
				{"lockdown", "disable-lock-screen", "false"},
			} {
				group := "org/gnome/desktop/" + entry.group
				_, section, found := strings.Cut(settings, "["+group+"]\n")
				section, _, _ = strings.Cut(section, "[")
				if !found || !slices.Contains(strings.Split(section, "\n"), entry.key+"="+entry.value) ||
					!slices.Contains(locks, "/"+group+"/"+entry.key) {
					t.Errorf("missing required setting or lock for %s/%s", group, entry.key)
				}
			}
		})
	}
}
