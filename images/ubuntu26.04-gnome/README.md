# Ubuntu 26.04 LTS GNOME image

Build a standalone amd64 QCOW2 template for DevBox Gateway KVM. The gateway
presents the VM's display over RDP. GDM and GNOME run on the virtual GPU
using [Ubuntu's Wayland session](https://documentation.ubuntu.com/release-notes/26.04/summary-for-lts-users/#wayland-session).
XWayland supports X11 applications. There is no guest XRDP service or preset
desktop login.

## Build and verify

Use a Git checkout on x86-64 Linux with read/write access to `/dev/kvm`.
Allow 3 GiB of RAM for the temporary VM, 2 virtual CPUs and about 25 GiB of
free disk for the download, workspace and output. The host needs HTTPS access
to Canonical. The build VM needs access to the Ubuntu package archives through
QEMU user networking. No host disk mounts or privileged containers are needed.

On Ubuntu, install the build dependencies once.

```bash
sudo apt-get update
sudo apt-get install -y --no-install-recommends \
    bash coreutils curl git gpgv make openssl python3 qemu-system-x86 \
    qemu-utils ubuntu-keyring util-linux xorriso
```

Run the following as your regular user from the repository root.

```bash
make image-check IMAGE=ubuntu26.04-gnome
make image IMAGE=ubuntu26.04-gnome
make image-test IMAGE=ubuntu26.04-gnome
```

The version defaults to `0.0.0`. Set the same numeric `IMAGE_VERSION=1.2.3`
on the build and test commands to choose another output name. Rebuilding the
same version replaces that output. Ubuntu archive updates can change its contents.

| Command | What it does |
| --- | --- |
| `image-check` | Checks Bash syntax and the bundled OVMF firmware files without downloading an image or starting a VM. |
| `image` | Verifies the [Ubuntu cloud image](https://cloud-images.ubuntu.com/releases/resolute/release/) against Canonical's signed SHA-256 list. Boots a private copy under QEMU/KVM, applies package updates, installs the desktop and clears build-specific identity and provisioning data. |
| `image-test` | Checks the output digest and QCOW2, then boots a temporary overlay with fresh UEFI variables and NoCloud data. Checks the account, locked root, DHCP, machine ID, virtio drivers, desktop tools and active GNOME Wayland greeter. |

The source cache lives in `.cache/images/ubuntu26.04-gnome/`. The output is a
16 GiB virtual disk, stored sparsely and uncompressed so it also works directly
as `BASE_IMAGE`. The output directory is `dist/images/ubuntu26.04-gnome/`.

```text
ubuntu26.04-gnome-v0.0.0.qcow2
ubuntu26.04-gnome-v0.0.0.qcow2.sha256
ubuntu26.04-gnome-v0.0.0.qcow2.manifest.json
```

The manifest records the source URL and checksum, version, Git commit, working
tree status and build time. The [GitHub Actions workflow](../../.github/workflows/ubuntu26.04-gnome.yml)
checks recipe changes on pull requests. A manual run builds and boot-tests
the image and uploads these three files as a workflow artifact.

## Use the image

1. Start the [gateway](../../README.md#start-the-gateway). In **Admin → Base Images**
   upload the complete `.qcow2` file. For a native development gateway, you can
   also set `GATEWAY_IMAGE` to its absolute path with `make gateway`. The gateway
   process needs read access to that file.
2. Select the image in **Create DevBox**, create a VM and start it. The gateway
   prepares a NoCloud disk with the authenticated user's account, password hash,
   keyboard and DHCP configuration. Allow the first boot to finish.
3. Download the RDP profile and open it in a Remote Desktop client while staying
   signed in to the dashboard. Use your DevBox credentials at the GNOME login
   screen. The smoke test stops at the greeter, so use a fresh login for an
   interactive check. Open Terminal and run the commands below.

```bash
whoami
grep PRETTY_NAME /etc/os-release
gnome-shell --version
echo "$XDG_SESSION_TYPE"
gdctl show
```

Expect Ubuntu 26.04, GNOME and `wayland`. To verify resizing, change the RDP
window size and compare the active mode in `gdctl show` with the gateway's
[display metrics](../../docs/runtime.md).

## Guest software

The Ubuntu desktop includes Files, Ptyxis, Text Editor, GNOME Web, Mesa software
rendering and PipeWire audio. Development tools include Git, Vim, a C/C++ build
toolchain, Go, Docker, Buildx and Compose from the Ubuntu archives. Docker uses
the distribution's normal socket permissions. Use `sudo docker` from the
provisioned account. AppArmor stays enabled.

[build.sh](build.sh) handles downloads, disk preparation and output.
[run-vm.sh](run-vm.sh) boots the temporary build or test disk with the same
firmware files used by the gateway. [customize.sh](customize.sh) and
[smoke-test.sh](smoke-test.sh) run **inside the temporary guests only**.
