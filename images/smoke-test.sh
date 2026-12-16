#!/usr/bin/env bash
# Runs in a disposable overlay after cloud-init has applied a new seed.
set -euo pipefail

# shellcheck disable=SC1091
. /etc/os-release
[[ $ID == "${family:?}" && -d /sys/firmware/efi ]]
case "$family" in
    ubuntu)
        [[ $VERSION_ID == "${release:?}" ]]
        test -s /usr/share/wayland-sessions/ubuntu.desktop
        apps=(ptyxis gdctl docker)
        ;;
    rocky)
        [[ ${VERSION_ID%%.*} == "${release:?}" ]]
        test -s /usr/share/wayland-sessions/gnome.desktop
        apps=(firefox podman)
        if [[ $release == 9 ]]; then apps+=(gnome-terminal); else apps+=(ptyxis); fi
        ;;
    *) exit 2 ;;
esac
[[ $(hostname) == devbox-test && $(id -u devbox) == 1000 ]]
# passwd -S status abbreviations differ between EL releases.
[[ $(getent shadow devbox | cut -d: -f2) == "${expected_hash:?}" ]]
getent shadow root | grep -q '^root:[!*]'
grep -Eq '^[0-9a-f]{32}$' /etc/machine-id
ip -4 -o addr show scope global | grep -E '^[0-9]+: e[^ ]+ +inet '
[[ $(systemctl get-default) == graphical.target ]]
test -d /sys/module/virtio_gpu
test -d /sys/module/virtio_input
modinfo virtio_snd >/dev/null
for tool in dconf pipewire wireplumber git go "${apps[@]}"; do
    command -v "$tool"
done
gnome-shell --version

# A running display manager alone can hide a crashing or absent greeter.
for _ in {1..60}; do
    session=$(loginctl show-seat seat0 -p ActiveSession --value)
    if [[ -n $session ]] && pgrep -x gnome-shell >/dev/null &&
        [[ $(loginctl show-session "$session" -p Type --value) == wayland ]]; then
        break
    fi
    sleep 1
done
systemctl is-active --quiet gdm.service
test -n "$session"
loginctl show-session "$session" -p Type -p Class -p State
[[ $(loginctl show-session "$session" -p Type --value) == wayland ]]
[[ $(loginctl show-session "$session" -p Class --value) == greeter ]]
[[ $(loginctl show-session "$session" -p State --value) == active ]]
pgrep -x gnome-shell >/dev/null

if [[ $family == rocky && $release == 9 ]]; then
    unit=devbox-gdm-display.service
    systemctl is-enabled --quiet "$unit"
    for _ in {1..15}; do
        [[ $(systemctl show "$unit" -p ActiveState --value) == activating ]] || break
        sleep 1
    done
    systemctl show "$unit" -p ExecMainStartTimestamp -p Result
    [[ $(systemctl show "$unit" -p ExecMainStartTimestampMonotonic --value) -gt 0 ]]
    [[ $(systemctl show "$unit" -p ActiveState --value) == inactive ]]
    [[ $(systemctl show "$unit" -p Result --value) == success ]]
fi
