# Gateway configuration

`devbox-kvm serve` reads all gateway settings from environment variables through
[`internal/config/config.go`](../internal/config/config.go), following the
[DevBox-Gateway configuration design](https://github.com/define42/DevBox-Gateway/blob/main/internal/config/config.go).
First [initialize an administrator](gateway.md#accounts-and-security-keys) in
a fresh state directory. Choose the final DNS hostname before the gateway's
first startup. This local example uses the default `localhost` hostname.

```bash
VM_CGROUP_ROOT=/path/to/delegated-subtree \
./devbox-kvm serve
```

The gateway requires an initialized `accounts.db` under `DATA_ROOT_DIR`.
Browser sign-in uses WebAuthn. See the [gateway guide](gateway.md) for
account management, certificates, VM admission and storage.
Run as a non-root user and prepare the delegated `VM_CGROUP_ROOT` described
below before launching this command. Startup checks verify kernel confinement,
KVM access, and cgroup delegation before initializing gateway TLS or desktop
state; see [startup checks](packages.md#startup-checks).

Precedence is **explicit command-line flag → environment variable → default**.
Flags support explicit false and empty overrides.
Surrounding whitespace is trimmed from string environment values; an explicitly
empty value remains empty. Malformed integer, boolean, or duration environment
values fall back to their registered defaults. Parsed values still undergo the
gateway's normal startup validation and default handling. For example, zero
selects component defaults for CPU count, memory, quotas, session limits, and
several timeouts. For `VM_DISK_MAX_SIZE`, `VM_DISK_BUDGET` and `STORAGE_MIN_FREE`,
blank, zero, negative, fractional, malformed or overflowing values fail startup.
A valid explicit flag can override a malformed environment value.
Durations use Go syntax such as `30s`, `10m`, and `8h`.
Settings are read at startup; restart the gateway after changing them.

The native executable does **not** automatically load a `.env` file. Docker
Compose loads `.env` and passes the listed settings into the container. For
`docker run`, supply `--env NAME=value` or `--env-file /path/to/gateway.env`.
An env file for `docker run` should contain literal `NAME=value` assignments,
without shell expansion or quote characters around values.

## Storage and desktops

Defaults below are for the native executable. The Docker image changes
`DATA_ROOT_DIR` to `/var/lib/devbox-kvm` and `LISTEN_ADDR` to `0.0.0.0:8443`.
Docker Compose bind-mounts the complete gateway state tree there from the host
path selected by `GATEWAY_STORAGE_PATH`, which defaults to
`/srv/devbox-storage`.

| Environment variable | Default | Flag override | Purpose |
| --- | --- | --- | --- |
| `DATA_ROOT_DIR` | `.devbox-kvm-gateway` | `-state` | Private persistent state directory. |
| `BASE_IMAGE` | Empty | `-image` | Optional immutable standalone uncompressed QCOW2 default template. Omit to use administrator uploads. |
| `VM_NETWORK_POLICY` | `internet` | `-vm-network-policy` | Managed IPv4 TCP/UDP access: `internet` permits public destinations, while `allowlist` permits only explicit CIDRs. Visible host interface subnets, private and special ranges require an exception. DHCP/DNS remain available; see [networking](runtime.md#networking) for routed/NAT LAN limits. |
| `VM_NETWORK_ALLOW_CIDRS` | Empty | `-vm-network-allow-cidrs` | Up to 64 comma-separated canonical IPv4 CIDRs allowed in addition to the policy. No `/0` or IPv6. Applies to newly started workers; host alias access requires `127.0.0.1/32`. See [networking](runtime.md#networking). |
| `H264_QP` | `20` | `-h264-qp` | H.264 quantization parameter, minimum `0`, maximum `51` (inclusive). Lower values improve quality and increase traffic; higher values compress more and reduce quality. Applies when a managed VM starts. |
| `GATEWAY_RDP_BITMAP_ONLY` | `false` | `-rdp-bitmap-only` | Diagnostic opt-in that forces newly started managed VM workers to use bitmap RDP output instead of H.264. |
| `GATEWAY_VM_PROFILING` | `false` | `-vm-profiling` | Enable private Unix sockets for bounded administrator CPU profiles. Compose defaults to `true`; no public profiling port is opened. |
| `VM_KEYBOARD` | `us` | `-keyboard` | Keyboard layout provisioned in new guests. |
| `VM_VCPU_COUNT` | `2` | `-cpus` | vCPUs per desktop, from 1 to 64. |
| `VM_CPU_QUOTA_PERCENT` | `0` | `-vm-cpu-quota-percent` | Per-worker CPU budget from 1 to 6400 percent of one CPU. Zero leaves the parent policy in effect. |
| `VM_IO_MAX` | Empty | `-vm-io-max` | Per-worker block I/O limits on up to 16 devices. See [CPU and I/O limits](#worker-cpu-and-io-limits). |
| `VM_MEMORY_MIB` | `4096` | `-memory` | MiB per desktop, from 256 to 1048576. |
| `VM_MEMORY_BUDGET_MIB` | `0` | `-memory-budget` | Maximum MiB reserved for running desktops, including per-worker overhead; 0 selects automatic capacity. An explicit value can lower that budget. |
| `VM_MEMORY_OVERHEAD_MIB` | `512` | `-memory-overhead` | Host-memory allowance above guest RAM in each worker's reservation and hard cgroup limit, from 64 to 16384 MiB. |
| `VM_CGROUP_ROOT` | Empty | `-vm-cgroup-root` | Required clean absolute path to the private delegated cgroup v2 subtree used for VM workers. Empty prevents gateway startup; the packaged service supplies it automatically. |
| `VM_DISK_MAX_SIZE` | `500GB` | `-vm-disk-max-size` | Maximum virtual capacity of each template and managed VM disk. |
| `VM_DISK_BUDGET` | `auto` | `-vm-disk-budget` | Maximum combined virtual capacity of all managed VM disks across all users. `auto` adds no ceiling beyond the storage checks. |
| `STORAGE_MIN_FREE` | `auto` | `-storage-min-free` | Free space to leave on each storage filesystem. `auto` uses 5% of its total size, capped at 10 GiB. |
| `MAX_VDI_PER_USER` | `3` | `-max-vms-per-user` | Desktop quota per account. |
| `MAX_CONCURRENT_CREATIONS` | `2` | `-max-creations` | Gateway-wide simultaneous desktop provisioning limit, from `1` to `64`. Further requests wait within `VM_CREATE_TIMEOUT`. |
| `MAX_RUNNING_VMS` | `4` | `-max-running` | Global running desktop limit. |
| `IMAGE_UPLOAD_MAX_BYTES` | `21474836480` | `-image-upload-limit` | Byte limit for the uploaded file, decompressed QCOW2, and normalized output (20 GiB each by default, configurable up to 1 TiB). |
| `IMAGE_UPLOAD_TIMEOUT` | `30m` | `-image-upload-timeout` | Overall upload/import timeout, from `1m` to `24h`. |
| `VM_CREATE_TIMEOUT` | `30m` | `-vm-create-timeout` | Overall desktop provisioning timeout including queue wait, from `1m` to `24h`. |
| `VM_START_TIMEOUT` | `30s` | `-vm-start-timeout` | Time allowed for a managed VM to start its RDP console. |
| `VM_STOP_TIMEOUT` | `30s` | `-vm-stop-timeout` | Guest ACPI shutdown wait; a dashboard stop timeout leaves the guest running. Gateway exit also has separate forced-termination and host-cleanup waits. |

The gateway launches VM workers using its own executable. It always uses its
embedded plain, non-SMM OVMF CODE/VARS pair, extracted under
`DATA_ROOT_DIR/firmware` at startup. Each VM keeps its own
writable variables file at `vms/<vm-id>/vars.fd`. Standalone UEFI `boot` still
requires explicit firmware paths.

Guest graphics use the pure Go 2D virtio-gpu framebuffer and the bundled Go
software H.264 encoder. No host GPU settings or native graphics libraries are required.

`H264_QP` configures the bundled Go encoder. Zero is valid and selects the highest
supported quality; AVC420 still uses chroma subsampling, so it does not promise lossless RGB. QP controls compression, not a
guaranteed Mbps limit. Set `H264_QP=28` in Compose's `.env`, or run
`H264_QP=28 make docker`. Recreate/restart the gateway and start new VM processes
to apply the change; reconnecting RDP does not apply it.

`GATEWAY_RDP_BITMAP_ONLY=true` is a controlled compatibility diagnostic, not the
normal graphics default. It omits H.264 from newly started managed workers while
leaving gateway authentication, TLS, audio, and client-driven resizing unchanged.
`H264_QP` is still parsed and validated at gateway startup but is unused by those
bitmap-only workers.

To run the diagnostic, set the variable to `true`, recreate or restart the
gateway, and start the affected desktop so it receives a new worker process.
Restarting the gateway interrupts running VMs; reconnecting to an existing worker
is insufficient. Download a fresh RDP file, reproduce once, then download the
performance report and verify that `requestedEncoder` is `bitmap`. To roll back,
set the variable to `false`, recreate or restart the gateway, and start a new
worker for the desktop. The normal report value is `software`.

Every build uses the bundled Go codec with cgo disabled. No codec build selector
or native codec SDK is needed.

Display H.264 encoding uses four slices. The codec can use fewer for pictures
that are too small to split into four slices. The count is fixed in the display
implementation and is not reduced according to the guest CPU count or host CPU
budget. Actual encoding concurrency still depends on available CPU time.

[H.264 pacing](runtime.md#rdp-graphics-pacing) adapts automatically. Left-button
dragging or sustained screen motion can raise the 30 FPS ceiling to 60 FPS.
Frame processing time and client feedback can limit the delivered rate.
Bitmap fallback stays capped at 30 FPS.

Managed desktops enable virtio-snd playback over RDP automatically; there is no
separate gateway audio setting. Guests need the `virtio_snd` driver and an audio
stack, and clients must enable sound. See [audio requirements](runtime.md#audio).

`GATEWAY_VM_PROFILING` takes effect for newly started workers after a gateway
restart. Set it to `false` to disable the private profiling sockets in Compose.
See [administrator CPU profiling](performance.md#optional-administrator-cpu-profiling)
for access requirements and capture limits.

During gateway exit, VMs receive their ACPI shutdown request concurrently. After
`VM_STOP_TIMEOUT`, each remaining worker receives SIGTERM and then SIGKILL if
needed, with up to two seconds after each signal (or `VM_STOP_TIMEOUT` when it
is shorter). Final host cleanup gets a separate, fixed two-second wait, including
pending metadata writes. A timeout reports an error while the state lock remains
held until cleanup finishes. Keep the service manager's stop timeout longer than
these waits; the supplied Compose configuration allows 45 seconds with the
default 30-second guest timeout.

Gateway startup requires `VM_CGROUP_ROOT`. Its directory must be a
privately controlled, writable cgroup v2 domain subtree, reached without
symlinks and owned by the gateway's effective UID, with no resident processes.
Both `memory` and `pids` controllers must appear in `cgroup.controllers` and
`cgroup.subtree_control`; at gateway startup,
the root's recursive `cgroup.events` state must report `populated 0`. Children
created there must provide writable `cgroup.kill`. These cgroup features require
Linux 5.14 or newer with memory and pids support and clone-time cgroup attachment
available to the process. Managed workers additionally require an unprivileged
service account, Linux 6.12+ with Landlock ABI 6 enabled, and seccomp; see
[worker confinement](worker-sandbox.md).

For every launch, the gateway creates a child cgroup, sets and verifies
`memory.max` to guest RAM plus `VM_MEMORY_OVERHEAD_MIB`, disables swap with
`memory.swap.max=0`, enables group OOM handling with `memory.oom.group=1`, caps
host tasks (including threads) with `pids.max=512`, and attaches the worker at
clone time. The task ceiling is fixed and applies to the worker and descendants.
Cleanup checks the child's recursive
`populated` state, uses `cgroup.kill` when descendants remain, and releases the
reservation only after verifying `populated 0` and removing the child. A
cleanup failure blocks all later VM starts in that gateway process until the
operator recovers the subtree and restarts it. An empty or invalid
`VM_CGROUP_ROOT` fails gateway startup. A kernel or runtime policy may still deny
the clone-time `clone3` attachment after these checks pass, in which case that VM
start is refused.

### Worker CPU and I/O limits

The default configuration leaves CPU time and block I/O to the host. For a
shared host, budget for all `MAX_RUNNING_VMS` workers plus the gateway and
host services. The following example permits each worker to use 1.5 CPUs
on average, read at 100 MiB/s and write at 50 MiB/s on device `8:0`. It
also limits write operations to 500 per second on that device.

```dotenv
VM_CPU_QUOTA_PERCENT=150
VM_IO_MAX="8:0 rbps=104857600 wbps=52428800 wiops=500"
```

`cpu.max` applies a 100 ms period to the entire worker, including vCPU,
network and graphics threads. Guest topology still comes from
`VM_VCPU_COUNT`. A low quota can delay guest boot and RDP updates.

Replace `8:0` with the host block device actually handling worker I/O.
Identify candidates with `lsblk -o NAME,MAJ:MIN,TYPE,MOUNTPOINTS` and
verify the device in the worker's `io.stat` during representative disk
activity. Recheck after host storage changes. Specify one or more positive
integers in decimal per device. `rbps` and `wbps` measure bytes per second,
`riops` and `wiops` measure operations per second. Separate devices with a
comma, for example `8:0 rbps=104857600,259:0 wbps=52428800`. Unlisted devices
and directions inherit host policy. Verify throughput on the deployed
storage stack, especially for stacked devices, network storage and buffered
writes. See [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html#io).

With either limit enabled, the corresponding `cpu` or `io` controller must
also appear in `cgroup.controllers` and `cgroup.subtree_control` at startup.
The packaged service delegates the requested controllers. The supplied
Docker helper delegates available controllers. Update the installed units
and restart the delegation service with the gateway stopped after an upgrade.
Every VM launch writes and verifies the requested limits before cloning
the worker. Invalid settings prevent startup. Unavailable device controls
or a readback mismatch prevent the VM from starting. Restart the gateway
and start new workers to apply changes.

### Disk limits

`VM_DISK_MAX_SIZE`, `VM_DISK_BUDGET` and `STORAGE_MIN_FREE` accept a positive
integer in bytes, optionally followed by `B`, `KB`, `MB`, `GB`, `TB`, `KiB`,
`MiB`, `GiB` or `TiB` (case-insensitive). Decimal `500GB` is 500,000,000,000
bytes. Binary `500GiB` is 536,870,912,000 bytes. Only the budget and free-space
settings also accept `auto`.

For example, `VM_DISK_BUDGET=2TiB` and `STORAGE_MIN_FREE=20GiB` let the gateway
admit up to 2 TiB of VM disks if the filesystem can accommodate their growth
and leave 20 GiB free. Stopped desktops still count. See
[storage admission and recovery](storage-isolation.md) and
[image import limits](gateway.md#shared-base-images-and-administration).

All VM boot disks and configured base images must be standalone QCOW2. Disk
opens always use the QCOW2 decoder; raw data and invalid headers are rejected.
Each managed VM saves its virtual capacity in private metadata at creation.
The gateway and worker require that capacity on every start, including
guest-requested resets. A changed capacity is rejected even below
`VM_DISK_MAX_SIZE`. On upgrade, older records that lack the capacity field are
migrated using their original source template's trusted capacity, after the VM
disk passes full QCOW2 validation against it. The value is saved atomically;
subsequent starts no longer need the template. A missing source template,
invalid disk, or explicit zero, negative, or null capacity is rejected. Restore
the original template or trusted VM metadata if migration cannot find the source.
Cloud-init seed ISOs are attached separately as read-only raw media.

## Listener and TLS

RDP access is provided only by the authenticated gateway. Users sign in to the
UI and open its downloaded RDP file; standalone `boot -rdp <address>` listeners
are not supported. Managed VM workers inherit private Unix listeners from the
gateway and verify the gateway process identity. There is no per-VM RDP bind
address or unsafe override to configure.

| Environment variable | Default | Flag override | Purpose |
| --- | --- | --- | --- |
| `LISTEN_ADDR` | `127.0.0.1:8443` | `-listen` | Shared HTTPS/RDP TCP listener. |
| `PUBLIC_ADDRESS` | `localhost:8443` | Permanent DNS hostname and port for WebAuthn, TLS and RDP. Use `localhost` for local access. The database pins the hostname. |
| `CERT_FILE` | Empty | `-tls-cert` | Optional PEM certificate; supply together with `KEY_FILE`. |
| `KEY_FILE` | Empty | `-tls-key` | Matching private PEM key. |
| `ACME_ENABLE` | `false` | `-acme` | Obtain and renew a public certificate with TLS-ALPN-01 on public TCP 443. Excludes supplied PEM files. |
| `ACME_EMAIL` | Empty | `-acme-email` | ACME account contact email. |
| `ACME_CA` | `production` | `-acme-ca` | `production`/`prod`, `staging`, or custom ACME directory URL. |

Without supplied PEM files or ACME, the gateway generates a persistent
self-signed certificate. Enabling ACME accepts the selected CA's subscriber
agreement. See [certificates and ACME](gateway.md#gateway-certificates-and-acme).

## Authentication and sessions

Each user registers a discoverable passkey with user verification. Set both
hardware policy options together to restrict acceptable keys. Use the
manufacturer's device attestation roots and model identifiers as described
in [restricting authenticator models](gateway.md#restricting-authenticator-models).
Leave both empty for general WebAuthn support.

| Environment variable | Default | Flag override | Purpose |
| --- | --- | --- | --- |
| `FIDO_ATTESTATION_CA` | Empty | `-fido-attestation-ca` | PEM file containing trusted authenticator attestation roots. |
| `FIDO_ALLOWED_AAGUIDS` | Empty | `-fido-allowed-aaguids` | Comma-separated UUIDs of allowed authenticator models. |
| `SESSION_TTL` | `8h` | `-session-ttl` | Browser session lifetime, from `1m` to `24h`. |
| `MAX_SESSIONS` | `1024` | `-max-sessions` | Maximum browser sessions, from 1 to 10000. |

## Connection admission

| Environment variable | Default | Flag override | Purpose |
| --- | --- | --- | --- |
| `MAX_CONCURRENT_CONNECTIONS` | `128` | `-max-connections` | Maximum authenticated HTTPS/RDP connections, from 1 to 4096; excludes the pending pool. |
| `MAX_HANDSHAKES` | `64` | `-max-handshakes` | Maximum pending, unauthenticated connections, from 1 to 4096. |
| `MAX_CONNECTIONS_PER_IP` | `32` | `-max-connections-per-ip` | Maximum pending and authenticated connections combined per source, from 1 to 4096. |
| `MAX_HANDSHAKES_PER_IP` | `8` | `-max-handshakes-per-ip` | Maximum pending connections per source, from 1 to 4096. |
| `CONNECTION_RATE_LIMIT` | `128` | `-connection-rate-limit` | Global TCP admission rate per second, from 1 to 100000, with an equal-size burst. |
| `CONNECTION_RATE_LIMIT_PER_IP` | `8` | `-connection-rate-limit-per-ip` | TCP admission rate per source per second, from 1 to 100000, with an equal-size burst. |
| `HANDSHAKE_TIMEOUT` | `10s` | `-handshake-timeout` | Total time from TCP acceptance to application authentication, from `1s` to `1m`. |

Pending connections have separate capacity from authenticated connections. With
the defaults, the global ceiling is 64 pending plus 128 authenticated connections.
Completing TLS alone does not authenticate a connection: HTTPS must present a
valid browser session or complete login, and RDP must validate its credentials.
The pending timeout covers protocol negotiation, TLS, and application
authentication together; sending more bytes does not extend it. Zero selects the
default for these settings; it does not disable a limit.

Source limits use the actual TCP peer, not forwarded HTTP headers. IPv4-mapped
IPv6 addresses share their IPv4 bucket; IPv6 addresses share a bucket per /64.
Tune per-source limits for offices behind one NAT or IPv6 prefix, allowing for
browser parallel connections as well as RDP. A shared limit on unauthenticated
WebAuthn starts and RDP password checks also applies. See
[connection admission and edge protection](gateway.md#connection-admission-and-edge-protection)
for deployment requirements.

## Compose and existing deployments

The root [`compose.yaml`](../compose.yaml) passes every setting above to the
gateway and starts it with `serve`. [`.env.example`](../.env.example) includes
the deployment defaults. File paths in Compose are container paths. Add
corresponding mounts for supplied certificates, attestation roots and
external base images.
Compose also enables `GATEWAY_VM_PROFILING` by default. It passes
`VM_CGROUP_ROOT` into the container but does not delegate or mount a subtree.
Include `compose.cgroup.yaml` and complete the
[required container cgroup setup](docker.md#required-cgroup-v2-delegation-for-vm-starts)
before starting the gateway.

`GATEWAY_BIND`, `GATEWAY_HOST`, `GATEWAY_PORT`, `KVM_GID`, and
`GATEWAY_STORAGE_PATH` are Compose host-deployment controls.
`GATEWAY_STORAGE_PATH` defaults to `/srv/devbox-storage` and bind-mounts that
host directory as the container's entire `/var/lib/devbox-kvm` state tree, including
`accounts.db`, VM disks, catalog and import data, certificates, ACME state and metadata. It is
not read by the native executable and does not change the native
`DATA_ROOT_DIR` default. Keep `DATA_ROOT_DIR=/var/lib/devbox-kvm` with the shipped
Compose mount; an override requires updating the mount target as well.

Prepare the host path and monitor free blocks and inodes. The gateway checks
available space at admission. Compose leaves host filesystem quotas, recovery
reserves and backups to the operator. See [storage admission](storage-isolation.md).

`PUBLIC_ADDRESS` defaults to
`GATEWAY_HOST:GATEWAY_PORT` when it is unset. Keep the internal `LISTEN_ADDR`
port aligned with the Compose port mapping and the state directory aligned with
its bind mount.

The gateway firmware settings `UEFI_CODE` and `UEFI_VARS_TEMPLATE` are no
longer read; old assignments can be removed from `.env` and service environments.
Remove the corresponding `serve -uefi` and `-uefi-vars-template` flags from startup
commands, since those flags are no longer accepted. Firmware is bundled in the
executable; the Docker image no longer supplies `/usr/share/OVMF` files.

The gateway also no longer reads `VM_BINARY` or accepts `serve -vm-binary`;
remove these from existing configuration and startup commands.

Compose uses the runtime environment names listed above. Set them in `.env` or
export them in the shell. The native `make gateway` workflow retains its Make
helpers and aliases; see the [development setup](gateway.md#local-development-setup).
