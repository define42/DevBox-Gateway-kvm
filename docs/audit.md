# Gateway audit log

`serve` appends one JSON object per line to `DATA_ROOT_DIR/audit.jsonl` and
writes the same records to standard error. Use the service journal or the
container log collector to forward them to a restricted off-host destination.
The database keeps its own transactional account change records. The dashboard's
short-lived RDP diagnostics remain separate from this operator log.

## Events

Each record contains a UTC `time`, an `event` and an `outcome`. The optional
`peer` is the TCP source IP as seen by the gateway. An `actor` is an opaque
account ID when available, or `console` for live operator recovery. An RDP
failure can identify the account associated with a routing grant before the
password has been verified. Only a successful login establishes authentication.

| Event | Information |
| --- | --- |
| `webauthn.login`, `webauthn.verify`, `webauthn.add`, `webauthn.enroll` | Successful and failed assertions or registrations. The stage is `begin` or `finish`. Issuing a challenge alone produces no success record. Failures without a recognized operation use `webauthn`. |
| `session.logout` | Successful browser logout. |
| `rdp.login` | Success at authentication or failure during setup. The stage identifies where a failure occurred. |
| `rdp.session` | Session closed or failed. Match `attempt` against the login within the same gateway process. The counter resets on restart. The target is the VM ID when known. |
| `account.*` | Successful account, invitation, key removal, RDP password reset and live recovery operations. The target is an account ID, the validated invitation username or the VM ID for a password reset. Failed live recovery attempts omit the target. Offline recovery remains in the SQLite account history. |
| `admin.vm.*`, `admin.image.*` | Successful administrative power, deletion and image operations with the affected VM or image ID. |

The JSON records omit passwords, authentication codes, cookies, challenges,
credentials, routing tokens, raw errors and desktop traffic. Treat both log
destinations as sensitive because IP addresses, account identifiers and
activity times can identify users. Limit reader access and set a retention
period at the collector.

## Storage and delivery

The gateway requires a private regular audit file, owned by its service
account, with mode `0600` and one link. Startup stops if the active log cannot
be opened safely. The gateway rotates before exceeding 8 MiB and retains one
archive as `audit.jsonl.1`. A partial last line after an interruption moves to
the archive when the next record arrives. Let the gateway manage rotation.
Monitor free space, since the archive and active file together can occupy
16 MiB. Forward logs independently to retain older events and protect them
from changes by the state owner.

A background writer drains a 256-record queue. Graceful shutdown drains the
queue, emits pending summaries and syncs the file. A crash or output failure
can lose recent records. The service reports output failure and recovery in
its log and continues trying both destinations. An unavailable collector can
delay writes, so monitor the collector and local disk independently.

Every 30 seconds and at shutdown, the gateway emits a summary with a nonzero
`count` for each applicable category.

- `admission.rejected` counts connections rejected before dispatch.
- `webauthn.limited` and `rdp.limited` count checks denied by the authentication
  rate limits. These can overlap with login failure records.
- `audit.suppressed` counts failures above the global log allowance of eight
  individual failures per second. Successful operations have a separate path.
- `audit.dropped` counts records that could not enter a full queue.

## Check forwarding

For a packaged installation, inspect recent structured events locally with
an account authorized to read the service journal.

```sh
journalctl -u devbox-kvm --since '15 minutes ago' -o cat |
  jq -R 'fromjson? | select(.event and .outcome)'
```

Using a test account, sign in, connect to a desktop, disconnect and sign out.
Confirm both destinations received the login, session closure and logout.
During a planned test restart, confirm earlier records remain readable.
Set alerts for output failures, dropped records, unexpected recovery and
sustained increases in rejected or suppressed events. Verify alert delivery
with the on-call operator before opening public access.
