#!/usr/bin/env bash
# Runs only inside the temporary Ubuntu VM, after cloud-final.
set -euo pipefail

# shellcheck disable=SC1091
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == "${release:?}" && -d /sys/firmware/efi ]]
[[ $(findmnt -no SOURCE /) == /dev/vda1 ]]
export DEBIAN_FRONTEND=noninteractive
export NEEDRESTART_MODE=l

# Keep the server cloud image's netplan/networkd setup. The gateway supplies
# DHCP configuration for each VM. No guest RDP service or display agent is used.
systemctl stop apt-daily.timer apt-daily-upgrade.timer
apt-get -q -o Acquire::Retries=4 -o Dpkg::Use-Pty=0 update --error-on=any
apt-get -q -o Acquire::Retries=4 -o Dpkg::Use-Pty=0 -y --with-new-pkgs upgrade
# Avoid starting Docker and GDM (and generating machine-specific state) here.
test ! -e /usr/sbin/policy-rc.d
printf '#!/bin/sh\nexit 101\n' >/usr/sbin/policy-rc.d
chmod 755 /usr/sbin/policy-rc.d
apt-get -q -o Acquire::Retries=4 -o Dpkg::Use-Pty=0 -y --no-install-recommends install \
    cloud-init gdm3 ubuntu-session ubuntu-settings gnome-shell-ubuntu-extensions \
    gnome-control-center gnome-keyring libpam-gnome-keyring mutter-common-bin \
    libgl1-mesa-dri libegl-mesa0 xwayland xdg-user-dirs xdg-utils \
    fonts-ubuntu fonts-dejavu-core fonts-noto-color-emoji yaru-theme-gtk yaru-theme-icon \
    pipewire-audio alsa-utils pulseaudio-utils \
    nautilus ptyxis gnome-text-editor epiphany-browser \
    git build-essential curl vim golang-go docker.io docker-buildx docker-compose-v2
rm /usr/sbin/policy-rc.d

systemctl enable gdm.service docker.service
systemctl set-default graphical.target
test -s /usr/share/wayland-sessions/ubuntu.desktop
test -s /boot/efi/EFI/BOOT/BOOTX64.EFI
# The gateway has a graphical console and no serial port.
cat >/etc/default/grub.d/99-devbox.cfg <<'GRUB'
GRUB_TIMEOUT=0
GRUB_TERMINAL=console
GRUB_CMDLINE_LINUX_DEFAULT="console=tty0"
GRUB
update-grub
printf 'datasource_list: [ NoCloud, None ]\n' >/etc/cloud/cloud.cfg.d/99-devbox.cfg

# Leave no build account, host keys, seed or network identity in the template.
if getent passwd 1000; then exit 1; fi
apt-get clean
rm -rf /var/lib/apt/lists/*
cloud-init clean --logs --seed --machine-id --configs network
systemctl stop systemd-random-seed.service
rm -f /etc/ssh/ssh_host_* /var/lib/systemd/random-seed /etc/netplan/50-cloud-init.yaml
# Newer Ubuntu images use /etc/machine-id directly.
if [[ -d /var/lib/dbus ]]; then
    ln -sf /etc/machine-id /var/lib/dbus/machine-id
fi
rm -rf /var/log/journal/*
sync
fstrim /
