#!/usr/bin/env bash
# Use a private disk, fresh firmware variables and a NoCloud disk on /dev/vdb.
set -euo pipefail
recipe=$(cd -- "$(dirname -- "$0")" && pwd)
firmware="$recipe/../../internal/gateway/firmware"
cd -- "$1"
mode=$2
case "$mode" in
    build) script=customize.sh; limit=3600 ;;
    test)  script=smoke-test.sh; limit=300 ;;
    *) exit 2 ;;
esac
mkdir seed
printf 'instance-id: devbox-%s\nlocal-hostname: devbox-%s\n' "$mode" "$mode" >seed/meta-data
cat >seed/network-config <<'NET'
version: 2
ethernets:
  all:
    match: {name: "e*"}
    dhcp4: true
    dhcp6: false
    accept-ra: false
NET
{
    echo '#cloud-config'
    if [[ $mode == build ]]; then
        echo 'users: []'
    else
        # Exercise the gateway's hashed_passwd provisioning with a throwaway secret.
        hash=$(openssl rand -hex 24 | openssl passwd -6 -stdin)
        cat <<USER
users:
  - name: devbox
    shell: /bin/bash
    hashed_passwd: '$hash'
    lock_passwd: false
    sudo: ALL=(ALL) ALL
keyboard: {layout: us}
USER
    fi
    cat <<'CLOUD'
disable_root: true
ssh_pwauth: false
runcmd:
  - [systemd-run, --no-block, --property=After=cloud-final.service, /bin/bash, /run/devbox-image.sh]
write_files:
  - path: /run/devbox-image.sh
    permissions: '0700'
    content: |
      exec >/dev/ttyS1 2>&1
      stty -F /dev/ttyS1 115200
      trap 'echo "Guest step failed on line $LINENO: $BASH_COMMAND"' ERR
      trap 'systemctl --no-block poweroff' EXIT
      set -euo pipefail
      timeout 60 cloud-init status --wait --long
CLOUD
    sed 's/^/      /' "$recipe/$script"
    echo "      echo DEVBOX_IMAGE_${mode}_OK"
} >seed/user-data
xorriso -as mkisofs -quiet -V cidata -J -r -o seed.iso seed
cp "$firmware/OVMF_VARS_4M.fd" vars.fd
timeout -k 15 "$limit" qemu-system-x86_64 \
    -machine q35,accel=kvm -cpu host -smp 2 -m 3072 -nodefaults -no-reboot \
    -display none -serial null -serial stdio -monitor none \
    -drive "if=pflash,unit=0,format=raw,readonly=on,file=$firmware/OVMF_CODE_4M.fd" \
    -drive if=pflash,unit=1,format=raw,file=vars.fd \
    -drive if=virtio,format=qcow2,discard=unmap,file=disk.qcow2 \
    -drive if=virtio,format=raw,readonly=on,file=seed.iso \
    -device virtio-gpu-pci -device virtio-tablet-pci -nic user,model=virtio-net-pci \
    </dev/null | tee serial.log
grep -qx "DEVBOX_IMAGE_${mode}_OK" <(tr -d '\r' <serial.log)
