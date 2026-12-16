# Gateway edge rate limiting

Application limits take effect after TCP acceptance. Use source-preserving
filtering on every public path and arrange upstream protection with your
provider. The gateway and Compose leave the rules below to the host operator.
The package's optional firewall helper only opens a port.

## Generate a host policy

[render-edge.py](../deploy/render-edge.py) generates nftables rules for the
shared HTTPS and RDP port using [this template](../deploy/gateway-rate-limit.nft.in).
Run it with Python 3.9 or later. These example addresses are reserved for
documentation. Substitute the host's actual ingress interface, destination
addresses as seen before local NAT, and published port. Use the external
port even if Docker forwards it to a different container port.

```bash
python3 deploy/render-edge.py --interface eth0 --port 8443 \
  --ipv4 192.0.2.10 --ipv6 2001:db8::10 > gateway-edge.nft
```

Repeat each option as needed. The rules match every combination of supplied
interfaces, addresses and ports. Omit a family only when it has no published
address. Include TCP 443 when using ACME TLS-ALPN-01. The generator rejects
invalid settings and never installs a policy. Its optional `--check` runs
`nft --check` before printing the output.

The first prerouting chain runs at priority -300, before connection tracking.
It checks SYNs against a per-source rate and a shared rate. Each source
meter holds up to 32,768 entries and expires idle entries after one minute.
An over-limit source or failed insertion drops the SYN before it can consume
the shared budget. Retransmissions consume tokens.

The second chain runs at -150, after connection tracking and before
destination NAT. It caps tracked connections for each source and across all
configured listeners. Both stages group IPv6 clients by /64 and IPv4 clients
by address. The caps apply to new SYNs. Connection tracking can retain entries
after a client disconnects. Meter and connection counts restart on reload.
See the [nftables manual](https://netfilter.org/projects/nftables/manpage.html)
and [Netfilter hook ordering](https://wiki.nftables.org/wiki-nftables/index.php/Netfilter_hooks).

| Option | Default | Scope |
| --- | ---: | --- |
| `--source-rate` | 16 | SYNs per second per source, with twice that burst |
| `--global-rate` | 256 | Total SYNs per second, with twice that burst |
| `--source-connections` | 64 | Tracked connections per source |
| `--global-connections` | 384 | Total tracked connections |

Size these starting values alongside the [application limits](configuration.md).
Allow headroom for shared office addresses, browser connections and certificate
validation. Check for legitimate clients hitting both layers of limits.

Review the generated file, keep out-of-band access available and validate
on the deployment host before installation. Use nftables 1.0.9 or later with
connection tracking and connection limits available. Each load replaces only
the dedicated table in one transaction. Other rules still determine which
ports are open. Persist the reviewed policy through the host's firewall
configuration and check it after a reboot.

```bash
sudo nft --check --file gateway-edge.nft
sudo nft --file gateway-edge.nft
sudo nft list table inet devbox_kvm_gateway_edge
```

## Restrict outbound access

For the native package, [gateway-egress.nft](../deploy/gateway-egress.nft)
applies a separate outbound allowlist to the dedicated `devbox-kvm` user,
including the gateway itself. It preserves replies to tracked inbound
connections. **The empty sets block all outbound connections**, including
existing outbound flows, DNS and ACME renewal. Configure exact IPv4 and
port pairs in the TCP and UDP sets before installing. IPv6 outbound access
remains blocked. Use operator-managed PEM files if automatic renewal needs
destinations outside the policy.

Pair this with `VM_NETWORK_POLICY=allowlist` and narrow
[`VM_NETWORK_ALLOW_CIDRS`](runtime.md#networking). If guests need DNS,
choose a restricted resolver and allow it on both TCP and UDP port 53.
The user ID is shared, so destinations allowed for the gateway are also
reachable from worker processes at the firewall layer. Verify the policy
with test guests and check counters before enrolling users.

```bash
sudo nft --check --file deploy/gateway-egress.nft
sudo nft --file deploy/gateway-egress.nft
sudo nft list table inet devbox_kvm_gateway_egress
```

Container traffic uses different network paths. Enforce an equivalent policy
on the container network and its resolver, including forwarding and access
to host services. The host output rule for a package user cannot cover those paths.

## Verify the deployed path

From a separate client, verify HTTPS login, RDP authentication, and any enabled
ACME challenge path. Inspect the table's counters while generating a controlled
connection burst, and verify that an existing RDP session remains usable. Test
both IP families and every public address. Local loopback traffic does not test
the configured external interface. Do not assume an INPUT-only firewall covers
Docker's forwarded connections.

This example does not terminate TLS, proxy TCP, or rewrite source addresses. The
gateway deliberately keys its own limits from the socket peer, not forwarding
headers. A source-NATing load balancer or rootless container proxy can collapse
many clients into one peer; enforce source limits before that translation and
size the gateway's per-peer limits for the actual network path. A generic HTTP
reverse proxy also cannot carry the shared raw RDP protocol.

Distributed clients can still exhaust a finite new-connection budget, and
spoofed SYN traffic can consume the network bucket. These rules are resource
bounds, not a guarantee of new-client availability during a distributed attack.
Use upstream filtering, network allowlists or VPN access where appropriate, and
retain the gateway's application-level limits for completed but idle connections.
