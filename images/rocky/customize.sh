#!/usr/bin/env bash
# Runs inside the temporary GenericCloud VM after cloud-final.
set -euo pipefail

# shellcheck disable=SC1091
. /etc/os-release
[[ $ID == rocky && ${VERSION_ID%%.*} == "${release:?}" && -d /sys/firmware/efi ]]
[[ $(findmnt -no SOURCE /) == /dev/vda* ]]
case $release in
    9)  apps=(gnome-terminal gedit) ;;
    10) apps=(ptyxis gnome-text-editor) ;;
    *)  exit 2 ;;
esac

# GenericCloud includes only the core kernel modules. The matching
# kernel-modules package adds virtio_snd for the gateway's sound card.
dnf -y --setopt=install_weak_deps=False upgrade
dnf -y --setopt=install_weak_deps=False install \
    cloud-init cloud-utils-growpart NetworkManager sudo kernel-modules \
    grubby grub2-efi-x64 shim-x64 \
    gdm gnome-shell gnome-session-wayland-session gnome-settings-daemon \
    gnome-control-center gnome-keyring gnome-keyring-pam rocky-backgrounds \
    mesa-dri-drivers mesa-libEGL mesa-libGL xorg-x11-server-Xwayland \
    libinput ibus xdg-user-dirs xdg-utils xdg-desktop-portal-gnome \
    dejavu-sans-fonts google-noto-sans-fonts glibc-langpack-en \
    alsa-utils pipewire pipewire-alsa pipewire-pulseaudio wireplumber pulseaudio-utils \
    nautilus firefox "${apps[@]}" git vim-enhanced gcc gcc-c++ make golang podman

systemctl enable NetworkManager.service gdm.service
systemctl set-default graphical.target
test -s /usr/share/wayland-sessions/gnome.desktop
test -s /boot/efi/EFI/BOOT/BOOTX64.EFI

if [[ $release == 9 ]]; then
    # GDM 40 leaves its startup DRM listener armed when graphics detection
    # times out on the gateway's non-VGA virtio GPU. Consume that first change
    # at the greeter so the first RDP resize won't reopen the login screen.
    install -d /usr/local/libexec
    cat >/usr/local/libexec/devbox-gdm-display <<'DISPLAY'
#!/usr/bin/env bash
set -eu
for _ in {1..60}; do
    session=$(loginctl show-seat seat0 -p ActiveSession --value)
    if [[ -n $session ]]; then
        case $(loginctl show-session "$session" -p Class --value) in
            greeter) exec udevadm trigger --action=change --subsystem-match=drm --sysname-match=card0 --settle ;;
            user) exit 0 ;;
        esac
    fi
    sleep 1
done
DISPLAY
    chmod 755 /usr/local/libexec/devbox-gdm-display
    cat >/etc/systemd/system/devbox-gdm-display.service <<'UNIT'
[Unit]
Description=Notify the Rocky 9 login screen of the virtual display
After=gdm.service
PartOf=gdm.service
ConditionPathExists=/sys/class/drm/card0
ConditionPathExists=!/sys/class/drm/card0/device/boot_vga

[Service]
Type=oneshot
ExecStart=/usr/local/libexec/devbox-gdm-display

[Install]
WantedBy=gdm.service
UNIT
    restorecon /usr/local/libexec/devbox-gdm-display /etc/systemd/system/devbox-gdm-display.service
    systemctl enable devbox-gdm-display.service
fi

# Each DevBox gets fresh firmware variables. Let the fallback shim find
# Rocky's GRUB alongside it, without a boot entry from the build VM.
cp /boot/efi/EFI/rocky/{grubx64.efi,grub.cfg} /boot/efi/EFI/BOOT/
grubby --update-kernel=ALL --remove-args='console' --args='console=tty0'
printf 'datasource_list: [ NoCloud, None ]\n' >/etc/cloud/cloud.cfg.d/99-devbox.cfg
restorecon /etc/cloud/cloud.cfg.d/99-devbox.cfg

# Leave guest account creation, host keys and network configuration to
# the first boot with an individual NoCloud seed.
if getent passwd 1000; then exit 1; fi
dnf clean all
cloud-init clean --logs --seed --machine-id --configs network
systemctl stop systemd-random-seed.service
rm -f /etc/ssh/ssh_host_* /var/lib/systemd/random-seed /var/lib/NetworkManager/secret_key
rm -f /etc/NetworkManager/system-connections/cloud-init-*.nmconnection
ln -sf /etc/machine-id /var/lib/dbus/machine-id
rm -rf /var/log/journal/*
sync
fstrim /
