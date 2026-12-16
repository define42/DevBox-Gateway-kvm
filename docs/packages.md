# Native DEB and RPM packages

[GitHub Releases](https://github.com/define42/DevBox-Gateway-kvm/releases) provide
Linux amd64 DEB and RPM packages plus `checksums.txt`. Each package contains the
static Go executable, embedded OVMF firmware and Go H.264 encoder, a systemd
service, and an environment configuration file. No host Go toolchain, Docker,
OVMF package, or native codec library is required. Container images and
standalone binary archives are no longer released.

## Host requirements

- An x86-64 Linux host with hardware virtualization and working `/dev/kvm`.
  Enable nested virtualization if the host is itself a VM.
- Linux 6.12+ with Landlock ABI 6 enabled and seccomp.
- systemd 254+ and cgroup v2 with memory and pids controllers. The packaged
  service creates a private delegated subtree for managed VM workers.
- A browser supporting WebAuthn and two verified passkeys for the administrator.
- Sufficient RAM and disk space for desktops.
  Each new desktop defaults to 2 vCPUs and 4 GiB RAM, plus 512 MiB of worker
  memory overhead.

The package installs its system dependencies and creates the `devbox-kvm`
service account. The systemd unit supplies KVM access through
`SupplementaryGroups=kvm`; `id devbox-kvm` need not list that group because
systemd adds it when starting the service. Supply a compatible [desktop image](../README.md#host-and-image-requirements).

## Install and configure

Download one `.deb` or `.rpm` and its release's `checksums.txt` into an empty
directory. Verify the downloaded package:

```bash
sha256sum --check --ignore-missing checksums.txt
```

Install the package for your distribution:

```bash
# Debian / Ubuntu
sudo apt install ./devbox-kvm_*.deb

# Fedora / RHEL-compatible
sudo dnf install ./devbox-kvm-*.rpm
```

Installation leaves the service disabled and stopped. Edit its configuration
before starting it:

```bash
sudoedit /etc/devbox-kvm/devbox-kvm.env
```

Choose a stable DNS hostname and port before first startup. The gateway
stores its WebAuthn relying party ID in the account database. Configure
`PUBLIC_ADDRESS` with the hostname users will enter in their browsers.
Use systemd `EnvironmentFile` syntax with literal `KEY=value` assignments.
Consult the [configuration reference](configuration.md#authentication-and-sessions)
for optional restrictions on authenticator models.

The default listener remains `127.0.0.1:8443`, with
`PUBLIC_ADDRESS=localhost:8443`. For direct public access on port 443 with
[ACME](gateway.md#gateway-certificates-and-acme), set your hostname and email:

```dotenv
LISTEN_ADDR=0.0.0.0:443
PUBLIC_ADDRESS=desktop.example.com:443
ACME_ENABLE=true
ACME_EMAIL=admin@example.com
```

Point the hostname at this host and allow public TCP 443 to reach it. You can
instead supply a trusted TLS certificate/key pair using `CERT_FILE` and
`KEY_FILE`, with both files readable by `devbox-kvm`. HTTPS and RDP share the
same raw TCP listener; an ordinary HTTP reverse proxy cannot carry both
protocols. Ports 80 and 3389 are not required.

On first installation, initialize the administrator as the owner of the
fresh state directory. Keep the one-time enrollment code private. Start
the service and enroll before the code expires in ten minutes.

```bash
sudo -u devbox-kvm devbox-kvm accounts init -data-dir /var/lib/devbox-kvm -user administrator
sudo systemctl enable --now devbox-kvm
sudo systemctl status devbox-kvm
sudo journalctl -u devbox-kvm -f
```

If initialization stops before you receive the code, follow the
[interrupted setup instructions](gateway.md#interrupted-first-setup).

Trust the configured certificate, open the HTTPS address and select
**Register a security key**. [Enroll the primary and backup administrator keys](gateway.md#accounts-and-security-keys)
and sign in with a passkey.

If a user loses all keys or an administrator misses an enrollment window,
follow the [account recovery procedure](gateway.md#key-management-and-recovery).
Verify the user's identity independently. Run the following command from a
trusted host console, replacing `administrator` with the affected username.

```bash
sudo -u devbox-kvm devbox-kvm accounts recover -online -data-dir /var/lib/devbox-kvm -user administrator
```

This revokes that account's previous keys, codes and sessions while keeping
other desktops running. Omit `-online` only when the gateway is stopped.

Give the one-time code privately to the verified user for enrollment within
ten minutes.

Upload a compatible `.qcow2` or `.qcow2.zst` desktop image under **Admin → Base Images**,
then follow the [desktop workflow](gateway.md#create-and-connect-to-a-desktop).
A new installation starts with an empty image catalog.

## Startup checks

Before `serve` initializes gateway TLS or desktop state, it checks that it is
running as a non-root user on Linux amd64, that the running kernel provides
Landlock ABI 6 or newer and seccomp, and that its service account can open
`/dev/kvm` read/write, use KVM API version 12, and create an empty KVM VM. It also
validates the configured private cgroup v2 delegation. The packaged launcher
supplies `VM_CGROUP_ROOT`; when running `serve` directly, you must supply it.
An empty value now prevents gateway startup.

These checks inspect the actual kernel and service permissions rather than
relying on the kernel version string. For example, a host reporting Landlock
ABI 4 cannot run managed desktops that require ABI 6. Install and boot a Linux
6.12+ kernel with Landlock enabled; updating the application alone does not
change the running kernel. Root execution is rejected because managed workers
must run without root privileges.

A failed check exits with status 78 and identifies the unmet requirement on
standard error, available for the packaged service through
`sudo journalctl -u devbox-kvm -b --no-pager`. The unit uses
`RestartPreventExitStatus=78` to prevent repeated restart attempts after a failed
check. Missing `/dev/kvm` is reported by this check rather than silently skipping
the service. Correct the host requirement, then start the service again.

These checks also run whenever `serve` is launched directly. They boot no guest
and do not reserve desktop RAM. An empty image catalog is allowed; available
memory and per-VM limits are still checked when each desktop starts.

## Host firewall

Automatic firewall changes default to **off**. Configure [edge protection](edge-rate-limiting.md)
for both protocols and every exposed address before allowing external traffic.
Existing firewall rules are left intact. With `FIREWALL_MANAGE=true`, the root
helper opens the TCP port configured in `LISTEN_ADDR` at service startup
in active firewalld and UFW installations. Loopback listeners need no inbound
rule. The helper never starts or enables a disabled firewall. If neither manager
is active, startup logs a warning and continues; configure any other host or
cloud firewall separately. Errors from an active firewall manager fail service
startup and appear in `journalctl -u devbox-kvm`.

For firewalld, rules apply to both runtime and permanent configuration in the
default and active zones. Set `FIREWALL_ZONE=public` in the environment file to
select one zone instead. UFW uses a dedicated application profile for the
configured port. Set `FIREWALL_MANAGE=false` to manage firewall rules yourself;
this leaves existing rules unchanged. To remove previously added rules before
opting out, run `sudo /usr/libexec/devbox-kvm/configure-firewall --remove`.

The helper records rules it adds, updates them when the listener port or selected
zones change, and removes its rules during uninstall when the firewall manager
can perform cleanup. Preexisting manual rules are preserved. If firewalld is
inactive, runtime rules may remain; the helper warns and retains their ownership
records. Start firewalld and run the helper with `--remove` before uninstalling
to finish runtime cleanup. Saved firewalld rules also require its offline cleanup
tool or a running daemon; unavailable managers leave records for later cleanup.
Other host or network policies can still block access. Restart the service after
changing the configuration to apply the listener and firewall settings.

## Service and upgrades

| Installed path | Purpose |
| --- | --- |
| `/usr/bin/devbox-kvm` | Static application executable. |
| `/etc/devbox-kvm/devbox-kvm.env` | Root-owned service configuration, mode 0600. |
| `/usr/lib/systemd/system/devbox-kvm.service` | Packaged systemd unit. |
| `/usr/libexec/devbox-kvm/start-service` | Service launcher that prepares private cgroup delegation. |
| `/usr/libexec/devbox-kvm/configure-firewall` | Root helper for the configured listener's firewall rules. |
| `/var/lib/devbox-kvm` | Private account database, certificates and desktop state, owned by `devbox-kvm`, mode 0700. |
| `/var/lib/devbox-kvm-firewall` | Root-only record of package-managed firewall rules, separate from desktop state. |

The packaged unit explicitly sets `RestrictSUIDSGID=false`: enabling that
systemd restriction blocks `openat2()`, which the gateway requires for secure
cgroup access. The gateway runs as `devbox-kvm`, with `NoNewPrivileges=true`
and only `CAP_NET_BIND_SERVICE` in its bounding and ambient capability sets,
allowing port 443 without running the gateway as root. Managed VM workers
[drop all capabilities](../internal/workersandbox/sandbox_linux.go) before running
guests. Upgrades preserve your environment configuration; select port 443
explicitly when moving an existing installation from port 8443.

The service supports [per-worker CPU and I/O controls](configuration.md#worker-cpu-and-io-limits)
through `VM_CPU_QUOTA_PERCENT` and `VM_IO_MAX`.
The service supplies `VM_CGROUP_ROOT` automatically; leave it out of the
configuration file. Keep the packaged state path unless you also update the
systemd filesystem permissions. See [state and shutdown](gateway.md#state-networking-and-shutdown)
for the image, disk, firmware, and credential files stored there.

**Planned offline upgrade.** Verify the new download, shut down
desktops, stop the service and back up the entire state directory including
`accounts.db` before replacing the package. The upgrade steps below assume
[account schema version 2](gateway.md#account-database-compatibility).
For any other version, preserve the entire old state directory and prepare
a fresh, empty `/var/lib/devbox-kvm` owned by `devbox-kvm` with mode 0700.
After installing the package, follow the [first-time setup](#install-and-configure)
to run `accounts init` before starting the service.

```bash
sudo systemctl stop devbox-kvm
# Back up /var/lib/devbox-kvm and /etc/devbox-kvm while stopped.
sudo apt install ./devbox-kvm_*.deb
# On RPM systems, use: sudo dnf install ./devbox-kvm-*.rpm
sudo systemctl start devbox-kvm
```

**Upgrades while running.** Once this release is installed, package updates
leave the active gateway and desktops running on the current executable.
Workers use the same executable as their parent even after package replacement.
An earlier package without this support requires a planned stop before
installation. If the gateway is already stopped, installation leaves it stopped.

The new version and any security fixes take effect on service restart. Schedule
a maintenance window, back up stopped desktops and restart promptly. Check
the running version and restart saved desktops from the dashboard. Configure
external package hooks such as automatic service restarters accordingly.
Package removal stops the service and retains its state and service account;
remove persistent data separately only when it is no longer needed.

## Release behavior

After CI passes for a push to `main`, the pushed head commit is published as a
GitHub release containing DEB and RPM packages and SHA-256 checksums. Versions
use the commit's UTC committer date/time and its first 12 SHA characters, for
example `v2026.10.11-195952-g012345abcdef`; month and day have no leading zeros.
A push containing several commits releases its head commit. Pull requests and
scheduled checks validate changes without publishing.

Retries reuse the same version and any unfinished draft, and preserve already
published releases. The workflow marks a release as GitHub's `latest` only if
its commit is still the current `main` head, so an older build finishing later
cannot replace the latest release.

To build packages locally, install the GoReleaser version pinned in CI and run
`make packages` from the repository root. Snapshot packages and their checksums
are written to `dist/`; this target does not publish a release. Docker and
Compose remain available for [local development builds](docker.md).
