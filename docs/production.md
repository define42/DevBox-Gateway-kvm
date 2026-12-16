# Single-host production checklist

Keep access restricted during validation. Record the candidate commit, artifact
digest, host configuration, test results and operator responsible for rollback.
Set maximum acceptable downtime and data loss before scheduling the release.

## Validate the candidate

- [ ] Verify the [package checksum](packages.md#install-and-configure) or pinned
  container digest. Check CI and `govulncheck` for the same commit. Require an
  independent review of public access and tenant isolation before broad exposure.
- [ ] On a representative Linux host, run the following from the candidate
  checkout as an unprivileged user with KVM access. Supply a private, empty,
  delegated **test** subtree in `DEVBOX_KVM_TEST_CGROUP_ROOT`. Keep it separate
  from the live service. Confirm each named test reports `PASS`. Resolve missing
  prerequisites if a test skips, including the host OVMF fixtures used by the
  [worker tests](worker-sandbox.md#validation).

```sh
go test -race -v -tags=integration -count=1 ./internal/workersandbox \
  -run '^Test(WorkerConfinement|ConfinedKVMLifecycle)$'
go test -v -count=1 ./internal/gateway -run '^TestLinuxCgroupResidentAnon$'
```

- [ ] Set [CPU and I/O limits](configuration.md#worker-cpu-and-io-limits) for
  the actual host devices. Confirm worker `cpu.max`, `io.max`, `memory.max`
  and `pids.max` under load. Verify the gateway remains responsive with the
  intended number of desktops. Monitor [storage](storage-isolation.md), free
  inodes, failed catalog entries and host memory.

## Verify the network and monitoring

- [ ] Choose the permanent DNS name before enrollment. Require a trusted,
  hostname-valid certificate in both browser and RDP client. For
  [ACME](gateway.md#gateway-certificates-and-acme), verify issuance, expiry
  alerts and TLS-ALPN-01 reachability on TCP 443.
- [ ] Verify [edge filtering](edge-rate-limiting.md), connection caps and
  provider-side traffic protection on every exposed IPv4 and IPv6 path,
  including container forwarding. Preserve the client IP and pass both native
  RDP and HTTPS on the same TCP listener. Test shared office NAT and confirm
  browser and RDP present the same source address.
- [ ] Restrict [guest destinations](runtime.md#networking). Enforce egress
  independently at the [host or network boundary](edge-rate-limiting.md#restrict-outbound-access),
  including DNS. Verify
  permitted services work and restricted networks remain unavailable.
- [ ] Forward [audit records](audit.md) off host. Verify login, failure,
  recovery and disconnect records, plus delivery of service-down, storage
  and audit-loss alerts to the on-call operator.

## Rehearse a full restore

1. Record a known file and its checksum inside a test desktop. Record the
   owner's account and expected VM inventory. Start the outage timer, shut
   down every guest cleanly, stop the gateway and confirm workers have exited.
2. Back up the entire [state tree](gateway.md#state-networking-and-shutdown),
   external base images, external TLS files, configuration and release artifact.
   Preserve sparse files, hard links, ownership and permissions. Encrypt the backup,
   store it off host and verify checksums. Restart the original service and
   required desktops. Record downtime and the snapshot time.
3. Start the restore timer on an isolated replacement host. Restore into empty
   storage with matching service ownership. Preserve the original hostname
   using isolated DNS. Prevent public traffic, external ACME requests and
   production guest egress. Use a trusted certificate for that hostname in
   the isolated environment. Never share writable state between gateways.
4. Start the matching release. Confirm passkey sign-in, expected account and
   VM ownership, correct template inventory, desktop boot and the file checksum.
   Test [Windows RDP](windows-rdp-gateway-ci.md) with a fresh profile,
   keyboard input and same-resolution reconnect. Verify the full picture
   returns. Record elapsed time to a usable desktop and backup age, compare
   both with the agreed limits and secure the restored copy.

## Activate and verify

- [ ] Compatible [package upgrades](packages.md#service-and-upgrades) keep
  running workers and the current gateway build active. Older launchers
  require a planned stop before installation. Schedule guest shutdown and a
  gateway restart to activate the update. Restart saved desktops individually.
- [ ] Compare the running build reported by `/perf` with the intended release.
  Repeat browser, Windows RDP and alert checks. If acceptance fails, restrict
  access and use the rehearsed rollback with matching state and binary.
