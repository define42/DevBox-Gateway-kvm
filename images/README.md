# GNOME images for DevBox Gateway KVM

Each recipe creates an uncompressed, standalone x86-64 QCOW2 template.
The gateway connects RDP clients to the guest's virtual display. GDM handles
login and GNOME runs on Wayland. The images use cloud-init for new accounts
and have no preset desktop password or guest XRDP service.

| Recipe | Source | Desktop and developer tools |
| --- | --- | --- |
| [ubuntu26.04-gnome](ubuntu26.04-gnome/) (default) | [Ubuntu 26.04 LTS](https://cloud-images.ubuntu.com/releases/resolute/release/) | Ptyxis, GNOME Web, Go, Docker, Buildx, Compose |
| [ubuntu26.10-gnome](ubuntu26.10-gnome/) | [Ubuntu 26.10](https://cloud-images.ubuntu.com/releases/stonking/release/) | Ptyxis, GNOME Web, Go, Docker, Buildx, Compose |
| [rocky9-gnome](rocky9-gnome/) | [Rocky Linux 9 GenericCloud](https://download.rockylinux.org/pub/rocky/9/images/x86_64/) | GNOME Terminal, Firefox, Go, Podman |
| [rocky10-gnome](rocky10-gnome/) | [Rocky Linux 10 GenericCloud](https://download.rockylinux.org/pub/rocky/10/images/x86_64/) | Ptyxis, Firefox, Go, Podman |

All four include Git, Vim, a C/C++ toolchain, Files, Mesa software rendering,
XWayland and PipeWire. Ubuntu keeps AppArmor and normal Docker socket
permissions. Use `sudo docker` from the provisioned account. Rocky keeps
SELinux and uses NetworkManager.

## Download a desktop image

Open [GNOME desktop image releases](https://github.com/define42/DevBox-Gateway-kvm/releases?q=gnome-images)
and select one release. In **Assets**, download the `.qcow2.zst` file for your
desktop. [Upload it directly](#connect-through-the-gateway) under **Admin → Base Images**.
The gateway decompresses the file as it arrives. The optional `.manifest.json`
records the build source.

If the release lists numbered parts, download every part for that desktop
into an empty directory and join them before uploading. For example, for
Rocky Linux 10 version 1.0.0, run

```bash
cat rocky10-gnome-v1.0.0.qcow2.zst.part-* > rocky10-gnome-v1.0.0.qcow2.zst
```

### Verify the release checksum locally

The published SHA-256 covers the **uncompressed QCOW2**. To verify it before
uploading, download the matching `.qcow2.sha256` alongside the complete archive.
On Ubuntu, install `zstd` with `sudo apt-get install zstd` if needed.

```bash
disk=rocky10-gnome-v1.0.0.qcow2
zstd -d "$disk.zst"
sha256sum --check "$disk.sha256"
```

For split archives, you can skip creating the joined archive and replace the
`zstd -d` line with `cat "$disk".zst.part-* | zstd -d > "$disk"`. After the
checksum passes, [upload the verified disk](#connect-through-the-gateway).

## Publish desktop images

Open [GNOME desktop images](https://github.com/define42/DevBox-Gateway-kvm/actions/workflows/gnome-images.yml),
select **Run workflow**, choose `main` and a recipe or `all`, then run it.
The version defaults to [images/VERSION](VERSION). A numeric `MAJOR.MINOR.PATCH`
override applies to that run. Changing `images/VERSION` on `main` also builds all
four images automatically.

After every selected image passes its KVM boot test, the workflow verifies
the manifests and checksums and publishes one GitHub release. The run summary
links to the downloads. Tags include the image version, run ID and attempt
so rebuilding a version preserves earlier downloads. The gateway package
release stays marked **Latest**.

Workflow artifacts expire after seven days. The release assets remain available
independently. Manual builds on other branches produce artifacts only.
Pull requests run the recipe and release script checks without publishing.

## Build and verify

Use a Git checkout on x86-64 Linux with read/write access to `/dev/kvm`.
Both the build and gateway hosts must expose the guest CPU features required
by the selected distribution. [Rocky Linux](https://docs.rockylinux.org/releases/)
requires x86-64-v2 for 9 and x86-64-v3 for 10. Allow 2 virtual CPUs, 3 GiB
of RAM and about 25 GiB of free disk per build. The host needs HTTPS access
to the image servers. The temporary guest needs network access to the
distribution's package archives through QEMU user networking.

On an Ubuntu host, install the build dependencies once.

```bash
sudo apt-get update
sudo apt-get install -y --no-install-recommends \
    bash coreutils curl git gpg gpgv make openssl python3 qemu-system-x86 \
    qemu-utils ubuntu-keyring util-linux xorriso
```

Set `image` to a recipe from the table. Run these commands as a regular user
from the repository root.

```bash
image=rocky10-gnome
make image-check IMAGE="$image"
make image IMAGE="$image"
make image-test IMAGE="$image"
```

- `image-check` checks Bash syntax and the bundled OVMF firmware files without
  downloading an image or starting a VM.
- `image` verifies the source, expands a private disk to 16 GiB, boots it using
  the gateway's firmware and installs the desktop. It resets machine identity,
  SSH host keys, networking and cloud-init state before shutting down.
- `image-test` verifies the output digest and QCOW2 consistency, then boots a
  disposable overlay with fresh UEFI variables and NoCloud data. It checks the
  release, new user and password hash, locked root, DHCP, machine ID, virtio
  drivers, developer tools and an active GNOME Wayland greeter.

The [builder](build.sh) checks Ubuntu's signed SHA-256 list using the host's
Ubuntu cloud image keyring. For Rocky it checks the downloaded [release
key](https://rockylinux.org/resources/gpg-key-info) against the SHA-256 pinned
in each recipe before verifying the signed checksum file. All downloaded
images, including cached copies, must match the verified checksum. The cache
is under `.cache/images/$image/`. The [VM runner](run-vm.sh) executes the
[Ubuntu](ubuntu/customize.sh) or [Rocky](rocky/customize.sh) customization
and the [smoke test](smoke-test.sh) only inside temporary guests.

The local default version is `0.0.0`. Set the same numeric `IMAGE_VERSION=1.2.3` on
the build and test commands for a different version. A rebuild replaces the
same version's files and may include new packages or an updated source image.
For the example above, `dist/images/rocky10-gnome/` contains these files.

```text
rocky10-gnome-v0.0.0.qcow2
rocky10-gnome-v0.0.0.qcow2.sha256
rocky10-gnome-v0.0.0.qcow2.manifest.json
```

The manifest records the source URL and checksum, version, Git commit, working
tree status and build time.

## Connect through the gateway

1. [Start the gateway](../README.md#start-the-gateway). In **Admin → Base Images**
   upload the complete `.qcow2.zst` or `.qcow2` file. To configure a startup
   template instead, point `BASE_IMAGE` (`GATEWAY_IMAGE` with `make gateway`)
   at the absolute path of the **uncompressed** `.qcow2` file. The gateway
   process needs read access to that file.
2. Select the image in **Create DevBox**, enter and confirm a unique
   [DevBox password](../docs/gateway.md#create-and-connect-to-a-desktop), then
   create and start the VM. The gateway supplies a NoCloud disk with the user's
   Linux account, guest password hash, keyboard and DHCP configuration. Allow
   first boot to finish.
3. Download the RDP profile and open it in a Remote Desktop client while staying
   signed in to the dashboard. Use the DevBox password at the RDP prompt
   and the GNOME login screen. You can later change them independently. The smoke test
   stops at the greeter. For an interactive check, open
   Terminal from Activities and run the following commands.

```bash
whoami
grep PRETTY_NAME /etc/os-release
gnome-shell --version
echo "$XDG_SESSION_TYPE"
cloud-init status
gsettings get org.gnome.desktop.session idle-delay
```

For a new managed VM, expect `uint32 300`. Leave Terminal open and close
RDP. Reconnect with a new RDP file, press Shift and verify that the
[lock screen](../docs/gateway.md#automatic-guest-locking) hides Terminal
until you enter the Linux password.

To check resizing, change the client window size and compare **Settings →
Displays** with the gateway's [display metrics](../docs/runtime.md).
On Ubuntu, `gdctl show` also reports the current guest mode.
