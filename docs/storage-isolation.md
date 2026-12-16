# Storage admission and recovery

## Desktop creation and start

The gateway checks three limits before it creates or starts a desktop.

- **`VM_DISK_MAX_SIZE`** limits the virtual capacity of each template and
  managed VM disk to `500GB` by default.
- **`VM_DISK_BUDGET`** caps the sum of virtual disk capacities across all
  owners. The gateway counts queued and active creations, stopped desktops
  and running desktops. It uses saved capacities after a restart and counts
  a starting desktop only once. The default `auto` adds no ceiling.
- **`STORAGE_MIN_FREE`** sets the free-space floor. The default `auto` uses
  5% of total filesystem capacity, up to 10 GiB. Space available to the
  gateway above this floor on the `vms/` filesystem must cover future disk
  growth, VM setup, metadata and any active image import on that filesystem.

For example, with `VM_DISK_BUDGET=200GiB`, two stopped desktops of 100 GiB
each fill the budget even if their sparse disks occupy just 6 GiB each.
Either can start if the free-space check passes. A third cannot be created.

For each disk the gateway plans for its full virtual capacity plus 8 MiB
and 1/32 of that capacity for QCOW2 overhead. During creation it also allows
for a full copy of the template file and 4 MiB for setup. After creation,
only allocated bytes above the original template file length reduce the growth
estimate, since a clone can share blocks with its template. Older VMs without
this baseline receive no reduction.

## Image imports

Catalog templates consume actual filesystem space and are excluded from
`VM_DISK_BUDGET`. The gateway admits one import at a time. It subtracts the
free-space floor on the `images/` filesystem, any VM commitments on that same
filesystem and 4 MiB for staging overhead. The expanded QCOW2 and normalized
output can each use at most half the remainder. The usual
[`IMAGE_UPLOAD_MAX_BYTES` limit](gateway.md#shared-base-images-and-administration)
still applies to each file, including the upload itself.

During an import, desktop creation and start checks reserve only the space
the import may still need on the same filesystem. Allocated blocks reduce
the current file's reservation up to its limit. Sparse holes receive no
credit. Once the gateway finishes writing a file, its reservation ends and
the filesystem's free-space reading accounts for it. The 4 MiB staging
allowance stays reserved until the import finishes.

For Btrfs, both admission checks use the filesystem UUID from
[`BTRFS_IOC_FS_INFO`](https://btrfs.readthedocs.io/en/latest/btrfs-ioctl.html#btrfs-ioc-fs-info).
Separate subvolumes on the same filesystem share the reservation budget. If
either Btrfs UUID is unavailable, the gateway conservatively combines their
reservations. This can reduce the admitted capacity for independent pools.

## Recovery

- **HTTP 507** indicates a budget or capacity shortfall, a full filesystem or a
  host quota failure. If the VM budget is exceeded, remove unused stopped
  desktops or raise the budget after checking capacity. Stopping a VM alone
  releases no disk capacity. For a space shortage, check free blocks, inodes
  and quotas, wait for an active import to finish, remove unused templates or
  expand storage.
- **HTTP 503** with a storage check error means the gateway could not determine
  available capacity. Check the storage mounts, permissions and gateway logs.

If the inventory exceeds the VM budget or the filesystem has too little space
for growth, the gateway blocks new creations and starts. The inventory and
deletion controls remain available. Restart the gateway after changing
[storage settings](configuration.md#storage-and-desktops).

Admission does not preallocate blocks or enforce a runtime quota. Concurrent
writes, thin provisioning and filesystem overhead can still exhaust storage.
Monitor blocks and inodes, configure host quotas or dedicated volumes as needed,
and maintain a recovery reserve and tested backups.

## Storage location

Docker Compose uses `GATEWAY_STORAGE_PATH` to select the host state directory.
It bind-mounts this path (default `/srv/devbox-storage`) as
`/var/lib/devbox-kvm` in the gateway container.

The mount contains the entire gateway state tree. This includes `accounts.db`,
managed VM disks and firmware variables, QCOW2 catalog images, upload
and import staging, seeds, VM and gateway certificates and keys, ACME state,
metadata, temporary files, and the manager lock.

`GATEWAY_STORAGE_PATH` does not change native execution. The native
`DATA_ROOT_DIR` default is `.devbox-kvm-gateway`, and operators may
override it with `DATA_ROOT_DIR` or `-state`. Inside the Docker image,
`DATA_ROOT_DIR` defaults to `/var/lib/devbox-kvm`. Keep that value for the shipped
Compose mount. If you change it, update the mount target too so the gateway
continues to write to the persistent host directory.

No migration, deletion, filesystem creation, mount configuration, quota setup,
or other host provisioning is performed. The administrator must prepare the
fresh host path with sufficient capacity and private ownership and permissions
for the host identity mapped to container UID/GID 10001. See
[Docker setup](docker.md#start-the-gateway-with-compose) for preparation
and user-namespace considerations. No filesystem type is required by the product.
