# Local Docker development

Release artifacts are [DEB and RPM packages](packages.md). Container images are
not published. The Docker and Compose files in this repository remain available
for local development builds.

The locally built Docker image starts from `scratch` and includes the static
DevBox-Gateway-kvm executable with embedded OVMF firmware and CA certificates.
The application builds with `CGO_ENABLED=0`; H.264 encoding and QCOW2 image
imports run entirely in Go. Guest graphics use a 2D virtio-gpu framebuffer. The
runtime has no native graphics or codec libraries, shell, package manager, or
FFmpeg command-line tool.
At startup, the gateway extracts the embedded CODE/VARS pair under
`/var/lib/devbox-kvm/firmware`; each VM receives its own writable variables copy.
The host and container need no OVMF package.

It runs as UID/GID **10001**. The host needs native **x86-64 Linux**, Make, Docker with Compose,
and working `/dev/kvm` access. Gateway startup requires Linux 6.12+ with
Landlock ABI 6 enabled, seccomp, and the delegated memory and pids controllers
described below. See [worker confinement](worker-sandbox.md). If Linux itself
runs in a VM, nested virtualization must be enabled.

## Start the gateway with Compose

The Compose stack builds a single gateway container. No desktop image is needed
at startup. Compose bind-mounts one private host directory at `/var/lib/devbox-kvm`
for all gateway state. Create the source directory before starting Compose.

For a fresh deployment, use a new, empty, dedicated directory. On rootful Docker
without user-namespace remapping, create the default path with:

```bash
sudo install -d -m 0700 -o 10001 -g 10001 /srv/devbox-storage
```

That ownership command is only correct for rootful Docker without UID remapping.
For rootless Docker or a daemon using `userns-remap`, determine the host UID/GID
to which container UID/GID 10001 maps and use those mapped IDs instead. To use a
different empty directory, set its absolute path in `.env` before starting:

```dotenv
GATEWAY_STORAGE_PATH=/path/to/private/devbox-storage
```

Do not point this setting at unrelated or non-empty data. An old
`gateway-state` named volume is left untouched, but Compose no longer mounts or
migrates it automatically; selecting this host path starts with the state found
at that path.

Set `GATEWAY_HOST` to the permanent DNS hostname before the first start,
or leave `localhost` for local use. The hostname becomes the WebAuthn relying
party ID. Run these commands from the repository root on a host with **systemd
254 or newer**, **cgroup v2** and **rootful Docker using the systemd cgroup
driver without UID remapping**. Run `accounts init` once for a fresh database.
Keep the printed enrollment code private and use it within ten minutes.

```bash
sudo ./docker/setup-cgroup.sh
./docker/configure.sh
docker compose run --rm --build gateway accounts init -user administrator
docker compose -f compose.yaml -f compose.cgroup.yaml up --build -d gateway
docker compose -f compose.yaml -f compose.cgroup.yaml logs -f gateway
```

If initialization stops before you receive the code, follow the
[interrupted setup instructions](gateway.md#interrupted-first-setup)
using the selected host storage directory.

The first helper installs persistent host cgroup delegation; it does not restart
Docker. The second detects `/dev/kvm`'s group and writes `KVM_GID` to `.env`,
creating that file from `.env.example` when needed and preserving other settings.
The gateway continues to run as UID 10001. State already stored in the selected
host directory is preserved. For other host/runtime arrangements, provide the
[required cgroup v2 delegation](#required-cgroup-v2-delegation-for-vm-starts)
yourself; the supplied helper rejects unsupported configurations.

After completing the host setup, start or rebuild the gateway with software
rendering and encoding using:

```bash
make docker
```

This runs `docker/configure.sh` and starts the gateway with `compose.yaml`
and `compose.cgroup.yaml`.
The helper preserves `.env` settings, and host Go is not required. Both
`make docker` and its compatibility alias `make docker-purego` build the same
static Go application and bundled Go H.264 encoder.

When upgrading from a GPU-enabled deployment, remove `compose.virgl.yaml` and
`compose.nvidia.yaml` from saved `COMPOSE_FILE` settings. Remove old
`VM_GPU_3D`, render-node settings, GPU device mappings, and NVIDIA runtime
options. The application no longer supports native guest 3D or GPU driver access.

Save your work and stop desktops before recreating the gateway; start them again
afterward. H.264 output always uses the bundled Go software encoder.

Persist the Compose file selection in `.env` so subsequent commands, including
`make gateway-docker`, retain the delegation:

```dotenv
COMPOSE_FILE=compose.yaml:compose.cgroup.yaml
```

Explicit `-f` options override `COMPOSE_FILE`, so include the base and cgroup
files when using them. The base `compose.yaml` alone leaves `VM_CGROUP_ROOT`
empty and provides no delegated subtree, so gateway startup fails.

Before updating this checkout, stop desktops and the gateway and back up
the entire state directory. With [account schema version 2](gateway.md#account-database-compatibility),
run `make gateway-docker` after updating to rebuild the image and recreate
the container using the saved `COMPOSE_FILE`. For any other schema version,
keep the old directory intact, set `GATEWAY_STORAGE_PATH` to a new, empty
directory and follow the first-time setup above, including `accounts init`.

Old gateway firmware environment settings are ignored and may be removed;
remove obsolete firmware flags from startup commands. See the
[configuration migration notes](configuration.md#compose-and-existing-deployments).

`docker compose restart` reuses the existing binary.

Trust the [gateway certificate](#tls-and-acme) on your client and open
**https://localhost:8443** or the configured HTTPS address. Choose
**Register a security key**, [enroll the first administrator and a backup key](gateway.md#accounts-and-security-keys)
and select **Sign in with a passkey**. Invite users from **Security**.
Open **Admin → Base Images** and upload a compatible
`.qcow2` or `.qcow2.zst` desktop image. The gateway decompresses `.qcow2.zst`
files during upload. The built-in Go importer validates the disk and normalizes
any DEFLATE- or Zstd-compressed clusters. VM creation becomes available once
an administrator has uploaded a template.

Select **Create DevBox** and choose an uploaded image. Set a unique
[DevBox password](gateway.md#create-and-connect-to-a-desktop) for that VM.
Use it at the RDP prompt and the Linux login screen. After creation, the two
passwords change independently. See the
[sample desktop](../README.md#prepare-the-sample-desktop) and
[image requirements](gateway.md#shared-base-images-and-administration) for
compatible templates. The gateway is published only on host loopback by default.

Select **Performance** beside your desktop to view its host-process CPU/memory,
active encoder, sent frames, and encoding/transport timings. The panel refreshes
every five seconds while visible and is restricted to the desktop's owner.
It needs no extra ports, guest agent, or image changes; see the
[measurement definitions](gateway.md#view-vm-performance).

For a shareable JSON snapshot, use **Download diagnostics** on the dashboard or
open **https://localhost:8443/perf?download=1** after signing in as the desktop's
owner (use your configured address if different). Keep the RDP session connected
and reproduce the lag before downloading. See [performance diagnostics](performance.md)
for the report fields and limitations. The endpoint is private; share the downloaded
report, never your login cookie.

The report also includes virtio transfer/flush, framebuffer capture/conversion,
and RDP ACK-wait measurements. Compose defaults `GATEWAY_VM_PROFILING` to `true`,
enabling private, bounded worker CPU profiles without opening a port. The native
executable defaults it to `false`. Changing the setting requires a gateway
recreation and new worker starts; see
[administrator profiling](performance.md#optional-administrator-cpu-profiling).

Managed desktops also enable RDP sound playback automatically. The container
needs no host sound device or audio passthrough. Guests need `virtio_snd` and a
working audio stack, and clients must enable sound; see
[audio requirements](runtime.md#audio).

The gateway manages its own certificate: by default it generates and persists a
self-signed identity for the hostname in `PUBLIC_ADDRESS` (by default,
`GATEWAY_HOST`). It can instead load a supplied PEM pair or obtain and renew an
ACME certificate. See [TLS and ACME](#tls-and-acme) below.
The gateway refreshes an expired generated certificate at startup. Keep
the WebAuthn hostname stable. To restrict sign-in to approved hardware,
mount the attestation root certificates read-only and set both
[authenticator policy variables](configuration.md#authentication-and-sessions).

Account records, key registrations, RDP password verifiers and VM ownership
are stored in `accounts.db` beneath the selected host storage root. If a
user loses all keys or an administrator misses an enrollment window, follow
the [account recovery procedure](gateway.md#key-management-and-recovery).
Verify the user's identity independently. From a trusted operator console,
replace `administrator` with the affected username.

```bash
docker compose exec gateway /usr/local/bin/devbox-kvm accounts recover -online -user administrator
```

Only that account's keys, codes and sessions are revoked. If the gateway is
already stopped, use `docker compose run --rm gateway accounts recover -user administrator`
and restart with `docker compose -f compose.yaml -f compose.cgroup.yaml up -d gateway`.

Give the one-time code directly to the verified user in private. They have
ten minutes to enroll. Keep the state directory intact.
Uploaded QCOW2 templates and their metadata are under `images/`. Each VM's
independent QCOW2 disk is `vms/<id>/disk.img`, alongside its other per-VM state.
The root also holds the generated gateway TLS identity and `acme/` state. The
catalog and desktop state survive container rebuilds and restarts. Removing a
template, including the last one, does not remove existing desktops. Only one
gateway may use this directory at a time. Back it up with the gateway stopped.

`GATEWAY_BIND`, `GATEWAY_HOST`, and `GATEWAY_PORT` default to `127.0.0.1`,
`localhost`, and `8443`. The public hostname and port also appear in downloaded
RDP files. For remote access, configure ACME or TLS trusted by your clients
and set a reachable public hostname and bind address before first startup.

All gateway settings are passed through environment variables from `.env` or
the shell. [H.264 pacing](runtime.md#rdp-graphics-pacing) automatically raises
the 30 FPS ceiling to 60 FPS during left-button dragging or sustained screen
motion when processing time and client feedback allow. Bitmap fallback stays
capped at 30 FPS. Display H.264 encoding uses four slices, with fewer only for
pictures too small for the codec to split into four. `H264_QP` controls H.264
compression quality with a default of `20` and an inclusive range of `0`–`51`. Lower values improve
quality and increase traffic; higher values compress more and reduce quality.
This is not a guaranteed Mbps cap. Set `VM_VCPU_COUNT`, `VM_MEMORY_MIB`,
`VM_MEMORY_OVERHEAD_MIB`, `VM_CGROUP_ROOT`, and `MAX_RUNNING_VMS` to change the
defaults of 2 vCPUs, 4096 MiB per guest, 512 MiB of worker overhead, fail-closed
cgroup configuration, and 4 running desktops. Allow enough
host memory for guest RAM plus the overhead described below. See the
[configuration reference](configuration.md) for the supported environment names
and defaults. The native executable does not load `.env`; Compose passes these
values into its environment.

```bash
docker compose stop         # Stop the gateway and retain its container and data
docker compose start        # Start the existing gateway again
docker compose down         # Remove the container and network, keeping the host bind
```

Data remains in the host directory selected by `GATEWAY_STORAGE_PATH`.
The Compose gateway receives 45 seconds to finish shutdown. Shut down desktops
from their graphical sessions or the dashboard first when guest application
state matters.

This stack is separate from the native `make gateway` workflow.
Stop whichever gateway currently uses port 8443 before starting the other, or
choose a different `GATEWAY_PORT` for Compose.

## TLS and ACME

The gateway supports three certificate modes for both HTTPS and RDP:

| Mode | Configuration | Persistence |
| --- | --- | --- |
| Automatic self-signed | Default; empty `CERT_FILE`/`KEY_FILE`, `ACME_ENABLE=false` | `gateway.crt` and `gateway.key` under `GATEWAY_STORAGE_PATH` |
| Supplied certificate | `CERT_FILE` and `KEY_FILE` together | Read from the supplied PEM paths |
| ACME | `ACME_ENABLE=true`, optionally `ACME_EMAIL` and `ACME_CA` | Account, certificates, and renewal state under `GATEWAY_STORAGE_PATH/acme` |

To enable ACME in Compose, set these values in `.env`:

```dotenv
GATEWAY_HOST=desktops.example.com
GATEWAY_BIND=0.0.0.0
GATEWAY_PORT=443
ACME_ENABLE=true
ACME_EMAIL=admin@example.com
ACME_CA=production
```

Point the public hostname's DNS records to this host and allow public TCP **443**
to reach the gateway. The container still listens on port 8443 internally;
Compose maps host 443 to that listener. ACME uses **TLS-ALPN-01** on the same
listener as HTTPS and RDP. It does not need port 80. A TLS-terminating HTTP proxy
cannot forward this challenge or the native RDP connection.

`production` (or `prod`) uses Let's Encrypt. `staging` uses its test CA, whose
certificates clients do not trust; a custom ACME directory URL is also accepted.
Enabling ACME accepts the selected CA's subscriber agreement. The gateway serves
its self-signed fallback while initial issuance is pending or retrying, then
switches to the issued certificate automatically. It renews certificates while
running and reuses cached certificates after a restart. The managed public
hostname is the only name eligible for issuance.

For supplied certificates, mount your certificate and key read-only and set
`CERT_FILE` and `KEY_FILE`, as shown in the standalone example below. Do not
combine supplied certificates with `ACME_ENABLE=true`. Supplied identities are
never modified. Keep the gateway storage directory when rebuilding or
restarting.


## Build and inspect

From the repository root:

```bash
docker build --platform linux/amd64 -t devbox-gateway-kvm:local .
docker run --rm devbox-gateway-kvm:local serve -help
```

The default command starts `serve`, using environment configuration. It requires
authentication settings and valid cgroup delegation; the command above explicitly
requests help without starting a server. The image sets `DATA_ROOT_DIR=/var/lib/devbox-kvm` and
`LISTEN_ADDR=0.0.0.0:8443`. The entrypoint is `devbox-kvm`, so commands such as
`serve`, `boot`, and `probe` follow the image name directly. Check KVM
access using the same device and supplementary group used by the gateway:

```bash
docker run --rm \
  --device /dev/kvm:/dev/kvm \
  --group-add "$(stat -c '%g' /dev/kvm)" \
  devbox-gateway-kvm:local probe
```

## Run the gateway

The gateway creates an empty image catalog in its persistent state directory.
After startup, an administrator uploads QCOW2 templates through the web UI.

The standalone example below uses the same host-delegated subtree and runtime
settings as the Compose overlay. Complete the
[required cgroup v2 delegation](#required-cgroup-v2-delegation-for-vm-starts)
on the supported rootful Docker/systemd host before starting it. Without valid
delegation, the gateway exits during startup checks.

The example uses a TLS certificate trusted by the clients. Replace the
hostname and host paths before the first start.
Use regular PEM files, not symlinks. The private key must be owned by UID 10001
and have no group or other permissions (for example, mode `0600`). The certificate
must be readable by UID 10001, and its directories must allow traversal. A
directory owned by UID 10001 with mode `0700` satisfies these requirements.
If your existing certificate manager uses symlinks, copy the resolved certificate
and key into this mounted directory.

From the repository root, prepare delegation and a fresh, empty gateway state
directory for this rootful, non-remapped example:

```bash
sudo ./docker/setup-cgroup.sh
sudo install -d -m 0700 -o 10001 -g 10001 /srv/devbox-storage

docker run --rm \
  --mount type=bind,source=/srv/devbox-storage,target=/var/lib/devbox-kvm \
  devbox-gateway-kvm:local accounts init -user administrator

docker run -d --name devbox-gateway-kvm \
  --restart unless-stopped \
  --stop-timeout 45 \
  --cap-drop ALL \
  --security-opt no-new-privileges:true \
  --security-opt seccomp=./docker/seccomp-vm.json \
  --cgroupns host --cgroup-parent devbox.slice \
  --mount type=bind,source=/sys/fs/cgroup/devbox.slice/devbox-vm-cgroup.service/workers,target=/run/devbox-vms \
  --env VM_CGROUP_ROOT=/run/devbox-vms \
  --device /dev/kvm:/dev/kvm \
  --group-add "$(stat -c '%g' /dev/kvm)" \
  --publish 8443:8443 \
  --mount type=bind,source=/srv/devbox-storage,target=/var/lib/devbox-kvm \
  --mount type=bind,source=/etc/devbox-gateway-kvm/tls,target=/etc/devbox-kvm/tls,readonly \
  --env PUBLIC_ADDRESS=desktops.example.com:8443 \
  --env CERT_FILE=/etc/devbox-kvm/tls/fullchain.pem \
  --env KEY_FILE=/etc/devbox-kvm/tls/key.pem \
  devbox-gateway-kvm:local
```

For rootless Docker or user-namespace remapping, use the mapped host UID/GID for
container UID/GID 10001 instead of copying the ownership command unchanged.

Open **https://desktops.example.com:8443** and use the printed code for
[administrator enrollment](gateway.md#accounts-and-security-keys). Upload
your first template under **Admin → Base Images**. HTTPS and RDP share TCP port 8443, so
both clients must reach this published port using the configured hostname. A
normal HTTP reverse proxy cannot carry the RDP connection. Browser and RDP
connections must preserve the same client source address.

Compose exposes the separate pre-authentication pool, per-source connection caps,
and TCP admission rates through the [connection admission settings](configuration.md#connection-admission).
For Internet access, also enforce source-preserving layer-4 SYN/new-connection
limits on the published port for both IPv4 and IPv6. Ensure the policy covers
Docker's port-forwarding path; the gateway does not install host firewall rules.
See [edge protection](gateway.md#connection-admission-and-edge-protection) and the
[opt-in nftables deployment guide](edge-rate-limiting.md) for a pre-DNAT example.

The host storage directory holds extracted firmware under `firmware/`,
`vms/<id>/disk.img`, per-VM firmware variables, seeds,
uploaded templates under `images/`, metadata, and generated gateway TLS/ACME
state. It must be private and owned by the host identity mapped to container UID
10001 (`0700` for directories, normally `0600` for files). Only one gateway may
use it at a time. Back it up with the gateway stopped.

For an optional preconfigured default image, mount an immutable standalone
supported uncompressed QCOW2 file read-only and set its container path in
`BASE_IMAGE`. Such a template is protected from removal through the UI. By default,
the Compose stack starts with an empty catalog and uses administrator uploads.

`VM_DISK_MAX_SIZE` defaults to `500GB` per template and managed VM disk.
Decimal `500GB` is exactly 500,000,000,000 bytes; binary `500GiB` is
536,870,912,000 bytes. The gateway never resizes disks to meet this limit.

An oversized upload is rejected before publication, an oversized configured
`BASE_IMAGE` prevents startup, and capacity is checked again during desktop
creation and start. Lowering the limit preserves existing catalog entries and
VMs so they remain visible and removable, but an oversized template cannot be
used to create a desktop and an oversized stopped VM cannot start. See
[shared base images and administration](gateway.md#shared-base-images-and-administration)
for accepted units and the separate QCOW2 import-format ceiling.

The gateway checks the filesystem backing the bind mount for VM growth and
image staging. By default it leaves 5% free, up to 10 GiB. Set
`STORAGE_MIN_FREE` in `.env` to change this floor and `VM_DISK_BUDGET` to cap
total VM virtual capacity across all users. Configure filesystem quotas on
the host and monitor free blocks and inodes. See
[storage admission and recovery](storage-isolation.md).

Managed guest networking uses `user-isolated`; it needs neither a TUN device nor
`NET_ADMIN`. The container does not need `--privileged` or a Docker socket.

## Required cgroup v2 delegation for VM starts

The message “The host cannot enforce this desktop's memory and process limits”
means that VM worker resource isolation is unavailable. Creating an ordinary
directory or setting `VM_CGROUP_ROOT` alone does not configure it. Gateway startup
checks require valid delegation; the base Compose file alone cannot start the
management dashboard. Include the cgroup overlay after preparing the host.

For the supported rootful Docker/systemd setup, run:

```bash
sudo ./docker/setup-cgroup.sh
./docker/configure.sh
docker compose -f compose.yaml -f compose.cgroup.yaml up --build -d gateway
```

Managed workers require Linux 6.12+ with Landlock ABI 6 enabled and seccomp; see
[worker confinement](worker-sandbox.md). For [worker CPU and I/O limits](configuration.md#worker-cpu-and-io-limits),
stop the gateway, rerun `sudo ./docker/setup-cgroup.sh` and restart
`devbox-vm-cgroup.service` before setting `VM_CPU_QUOTA_PERCENT` or `VM_IO_MAX`.
The delegation helper alone requires Linux 5.14 or newer with cgroup v2 memory and pids support,
systemd 254 or newer, Docker's `systemd` cgroup driver, and no rootless mode or UID
remapping. It installs and enables `devbox-vm-cgroup.service` under `devbox.slice`,
plus a Docker ordering drop-in so delegation is prepared before Docker on future
boots. Docker is not restarted. Rerunning the installer leaves an already-active
service and its workers running.

The service creates and delegates this host subtree to UID 10001:

```text
/sys/fs/cgroup/devbox.slice/devbox-vm-cgroup.service/workers
```

`compose.cgroup.yaml` mounts only that subtree writable at `/run/devbox-vms`,
sets `VM_CGROUP_ROOT=/run/devbox-vms`, and places the gateway's Docker scope in
`devbox.slice`. It uses the host cgroup namespace so clone-time attachment can
reach the worker subtree. The included seccomp profile retains Docker's default
syscall policy with `clone3` permitted for worker attachment. No privileged mode,
`CAP_SYS_ADMIN`, or writable mount of the complete host cgroup hierarchy is
required. Keep the overlay on every Compose invocation, or save
`COMPOSE_FILE=compose.yaml:compose.cgroup.yaml` in `.env` and append any GPU or
other required overlays.

Check delegation with:

```bash
systemctl status devbox-vm-cgroup.service
sudo cat /sys/fs/cgroup/devbox.slice/devbox-vm-cgroup.service/workers/cgroup.subtree_control
sudo cat /sys/fs/cgroup/devbox.slice/devbox-vm-cgroup.service/workers/cgroup.events
```

The service stays `active (running)` to preserve its delegated subtree. Subtree
control must include both `memory` and `pids`, and events must report
`populated 0` while all desktops are stopped. The gateway
checks that the subtree has no live descendants at startup and validates the
delegation again before every launch. It fails closed if the subtree is missing,
incorrectly delegated, or still contains workers from an earlier run.

For other deployment arrangements, provide a dedicated cgroup v2 domain subtree
with ownership by the container's effective host UID, no group or other write
permission, no live descendants at gateway startup, and both `memory` and `pids`
enabled in `cgroup.controllers` and `cgroup.subtree_control`. Children must support writable
`cgroup.kill`. Mount only that delegated subtree writable at a private, clean
absolute container path, and set `VM_CGROUP_ROOT` to that path. The runtime must
permit `clone3` with cgroup attachment, including write access to the common
ancestor's `cgroup.procs` under the kernel's delegation rules. See the kernel's
[cgroup v2 documentation](https://docs.kernel.org/admin-guide/cgroup-v2.html).

Each worker receives `memory.max` equal to `VM_MEMORY_MIB` plus
`VM_MEMORY_OVERHEAD_MIB` (default 512 MiB, accepted range 64 to 16384 MiB),
`memory.swap.max=0`, `memory.oom.group=1`, and `pids.max=512`. The fixed task
ceiling counts host processes and threads across the worker and its descendants.
It joins that cgroup during clone,
before it can run outside the limit. With the supplied overlay, workers are
outside the Docker container's own cgroup, so a Docker container memory limit
does **not** cap their aggregate usage. Configure `MemoryMax` on `devbox.slice`
for an enforced limit covering both gateway and workers. Allow room for every
running guest and its overhead, the gateway's 1 GiB admission headroom, and other
runtime usage. Use `VM_MEMORY_BUDGET_MIB` and `MAX_RUNNING_VMS` for additional
admission limits; see [memory limits](gateway.md#serve-options).

On worker exit, cleanup checks `cgroup.events`, writes `cgroup.kill` if residual
descendants remain, waits for recursive `populated 0`, and then removes the
launch cgroup. The reservation is not released until that succeeds. If cleanup
cannot be verified, management remains available but every later VM start is
blocked. Inspect and recover the dedicated subtree, then restart the gateway.

## Diagnostic image

The optional Debian-based `diagnostics` image includes a shell and FFmpeg for
independent decoding and troubleshooting:

```bash
docker build --platform linux/amd64 --target diagnostics \
  -t devbox-gateway-kvm:diagnostics .
```

FFmpeg is a diagnostic tool, not the gateway's encoder. The default image has no
`/bin/sh` for `docker exec`.

## Logs and shutdown

```bash
docker logs -f devbox-gateway-kvm
docker stop --time 45 devbox-gateway-kvm
docker start devbox-gateway-kvm
```

Shut down desktops through their graphical session or the dashboard first when
guest application state matters. A dashboard stop timeout leaves the guest
running. Gateway shutdown instead requests ACPI power-off for all VMs in
parallel, waits `VM_STOP_TIMEOUT` (30 seconds by default), then sends SIGTERM and
SIGKILL to remaining workers if necessary. Each forced-termination wait is at
most two seconds (or `VM_STOP_TIMEOUT` if shorter). Final host cleanup, including
metadata persistence, has a separate fixed two-second wait. If it times out,
shutdown reports an error and retains the state lock until cleanup completes.
Keep Docker's stop timeout longer than the guest wait plus these cleanup waits;
increase `stop_grace_period` or `--stop-timeout` when increasing `VM_STOP_TIMEOUT`.
Saved desktops remain in the host storage directory and load as stopped after
restart. Removing the container, including with `docker compose down -v`, does
not delete this bind-mounted data; only an explicit host-side operation can
remove it.
