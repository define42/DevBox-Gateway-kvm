#!/usr/bin/env bash
# Runs inside the test overlay once the fresh NoCloud seed has been applied.
set -euo pipefail

# shellcheck disable=SC1091
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 26.04 && -d /sys/firmware/efi ]]
[[ $(hostname) == devbox-test && $(id -u devbox) == 1000 ]]
[[ $(passwd -S devbox | cut -d' ' -f2) == P ]]
[[ $(passwd -S root | cut -d' ' -f2) == L ]]
grep -Eq '^[0-9a-f]{32}$' /etc/machine-id
ip -4 -o addr show scope global | grep -E '^[0-9]+: e[^ ]+ +inet '
[[ $(systemctl get-default) == graphical.target ]]
test -s /usr/share/wayland-sessions/ubuntu.desktop
test -d /sys/module/virtio_gpu
test -d /sys/module/virtio_input
modinfo virtio_snd >/dev/null
for tool in ptyxis gdctl pipewire wireplumber git go docker; do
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
pgrep -x gnome-shell >/dev/null
