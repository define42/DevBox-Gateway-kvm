#!/bin/sh
# First boot, before the desktop account logs in. Leave other desktops alone.
set -eu
root=${1:-}
[ -x "$root/usr/bin/gnome-shell" ] || exit 0
umask 022

conf=$root/etc/dconf
profile=$conf/profile/user
vendor=$root/usr/share/dconf/profile/user
policy=$conf/db/devbox.d
mkdir -p "$conf/profile" "$policy/locks"

cat >"$policy/00-idle-lock" <<'SETTINGS'
[org/gnome/desktop/session]
idle-delay=uint32 300

[org/gnome/desktop/screensaver]
lock-enabled=true
lock-delay=uint32 0

[org/gnome/desktop/lockdown]
disable-lock-screen=false
SETTINGS
cat >"$policy/locks/00-idle-lock" <<'LOCKS'
/org/gnome/desktop/session/idle-delay
/org/gnome/desktop/screensaver/lock-enabled
/org/gnome/desktop/screensaver/lock-delay
/org/gnome/desktop/lockdown/disable-lock-screen
LOCKS
dconf compile "$conf/db/devbox" "$policy"

# Keep distro databases and append ours last so its locks take precedence.
if [ ! -s "$profile" ]; then
    if [ -s "$vendor" ]; then
        cat "$vendor" >"$profile"
    else
        printf 'user-db:user\n' >"$profile"
    fi
fi
if ! grep -Fxq 'system-db:devbox' "$profile"; then
    printf '\nsystem-db:devbox\n' >>"$profile"
fi
if command -v restorecon >/dev/null 2>&1; then
    restorecon -R "$profile" "$policy" "$conf/db/devbox"
fi
