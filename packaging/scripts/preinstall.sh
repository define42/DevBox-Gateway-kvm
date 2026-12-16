#!/bin/sh
set -eu

# The installed launcher identifies packages that keep spawning the running
# binary through /proc/self/exe. Never mix versions or stop a live desktop
# during unattended installation. Older launchers need one planned stop.
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ] &&
    systemctl is-active --quiet devbox-kvm.service; then
    if ! grep -Fxq '# devbox-kvm: pinned-worker-exec-v1' /usr/libexec/devbox-kvm/start-service; then
        echo 'Stop the previous gateway in a maintenance window before upgrading this version.' >&2
        exit 1
    fi
    echo 'Active desktops will continue running. Restart the gateway in a maintenance window to activate this update.'
fi
