# Decoy traffic and tripwires (design, planned for v2)

> **Status: design proposal.** Nothing in this document is implemented. It
> describes a v2 property of the orchestrator + xzmercury pair. Names of
> events, fields and config keys are provisional.

## Why

Burn-on-read already makes a *read* of a package key a visible, destructive
event: the key is deleted, a burn marker with `mode` and `burned_at` is left,
and the legitimate recipient gets `410 KEY_BURNED_BY_OTHER`. A classical
long-lived key can be read silently and repeatedly by an agent that lives
inside the perimeter; here every read leaves a trace and costs exactly one
package.

Decoys turn this from a side effect into an active control:

1. **Tripwires** — keys and packages nobody legitimate will ever request.
   Any `retrieve` on them is an alarm by definition.
2. **Traffic masking** — an observer on the wire or in the process list
   cannot tell real exchanges from fake ones, nor measure real load.

The security claim is deliberately modest: *any read is noticeable and is
limited to one package.* It is detection plus a bounded blast radius, not
prevention.

## Components

| Component | Role |
|---|---|
| **Orchestrator** | Decides when to emit decoys (idle detection, cadence), runs decoy scenarios, owns the alarm policy. |
| **xzmercury** | Marks a binding as a decoy, keeps the decoy registry, raises `DECOY_TOUCHED` on retrieve. |
| **tdtpcli** | Produces decoy packages via the normal `FileEncryptor` path (see below), so they are structurally identical to real ones. |

### Decoy binding

`bind` gains an optional flag, set only by a trusted orchestrator identity:

```json
{ "package_uuid": "...", "pipeline_name": "...", "caller": "...", "decoy": true }
```

xzmercury stores the key exactly as for a real binding (same TTL, same
Redis key shape) and records the UUID in a separate set
`mercury:decoy:{uuid}` that is **never exposed in responses or in the
package header**. From the outside the two kinds must be indistinguishable.

On `retrieve` of a UUID found in the decoy set:

- the key is burned as usual (the attacker gets a value that decrypts to
  canary content, see below);
- the event `DECOY_TOUCHED` is published to `xzmercury:events` with
  `uuid`, `caller`, source address, `burned_at`, and which decoy class
  matched;
- the request state is `consumed_decoy` (terminal).

No legitimate component retrieves a decoy, so there is no false-positive
path other than orchestrator bugs, which the decoy registry makes testable.

## Decoy classes

| Class | What it is | What a touch means |
|---|---|---|
| **Idle decoy** | A generated package written where real packages go, bound at a random time. | Someone enumerates packages and tries keys. |
| **Shelf decoy** | A long-lived decoy file (bind re-armed before TTL) placed in directories an intruder would scan. | Directory scanning inside the perimeter. |
| **Wire decoy** | A fictitious bind/retrieve round trip with no file at all. | Traffic masking only; a *retrieve* of an unexpected UUID is still an alarm. |
| **Canary payload** | Ciphertext of a decoy package decrypts to plausible TDTP data containing unique marker values (addresses, ids). | Later *use* of the markers elsewhere identifies which decoy leaked and where. |

Canary markers are generated per decoy and stored in the decoy registry, so
a hit in any downstream system maps back to one UUID and one time.

## Traffic masking

Orchestrator emits fictitious requests so that real activity is a minority
of observable events.

- **Cadence:** one fictitious request every 3–5 s while the system is idle
  (uniform random jitter, not a fixed period). When real jobs run, the
  generator keeps the *total* rate within the same band so load is not
  measurable from outside. The 3–5 s figure is the initial value; make it
  configurable.
- **Idle detection:** no real bind in the last `idle_after` seconds
  (default 10 s) starts decoy emission; a real bind never waits for decoys.
- **Shape matching:** decoys copy size distribution, pipeline names from
  the ACL, caller identities from the service accounts, and header fields of
  real traffic. A decoy that differs in any field an observer can see is
  worse than no decoy.
- **Budget:** decoys count against a dedicated quota group, not against real
  groups, so masking cannot starve production and cannot be used for quota
  exhaustion.
- **Resource cap:** hard ceiling on decoys in flight and on Mercury Redis
  memory they may occupy (`maxmemory` is 256 MB in the hardening checklist).

Masking hides *rate and timing*. It does not hide the existence of the
service or the content of real packets, and a patient observer with
long-term access can still model the generator; treat it as raising cost,
not as secrecy.

## Alarm policy

| Event | Severity | Action |
|---|---|---|
| `DECOY_TOUCHED` | high | Page, record source, optionally revoke the caller identity / block source at the proxy. |
| `KEY_BURNED_BY_OTHER` on a real package | high | Treat the package as compromised; re-issue; correlate with caller and timing. |
| Retrieve outside the expected window (long after bind, or before the sender wrote the file) | medium | Alert. |
| Burn by an identity other than the bound recipient | high | Alert. Requires recipient binding (see below). |
| Orchestrator decoy generator stalled | medium | Alert: masking and tripwires are silently off. |

## False-positive control

- **Retry of own retrieve.** If the response is lost, the recipient's retry
  hits `410` on its own burn. Retrieve must be idempotent per
  `(request_id, recipient identity)`: the same identity repeating the same
  request within a short window gets a distinct code
  (`ALREADY_CONSUMED_BY_YOU`), never `KEY_BURNED_BY_OTHER`.
- **Dev failover.** The existing `mode` field distinguishes dev burns from
  prod burns; `DECOY_TOUCHED` in dev mode is logged, not paged.
- **Decoys must be testable.** A `tdtpcli decoy-selftest` (or orchestrator
  scenario) touches one decoy on purpose to verify the alarm path end to
  end. Tripwires that are never exercised silently rot.

## Known gaps (not addressed by decoys)

1. **Bind window.** The key reaches the *sender* in the bind response and is
   not burned. An agent inside the sender process reads it silently for the
   seconds until encryption finishes. Mitigations belong elsewhere:
   shortest possible time-to-encrypt, memory hygiene, mTLS, process
   isolation.
2. **Detection is not prevention.** If the attacker retrieves first and also
   holds the ciphertext, that one package is decrypted. The gain is that
   it is noticed and it is one package.
3. **Unauthenticated retrieve.** Today `retrieve` needs only the UUID, which
   is plaintext in the package header. Without recipient binding anyone who
   sees the header can burn the key and blind the real recipient. Decoys
   do not fix this; mTLS plus binding the retrieve to the recipient identity
   is a prerequisite for the alarm rows above to be trustworthy.
4. **Channel.** The key travels in the HTTP body. Terminate TLS 1.3 with a
   hybrid post-quantum group (`X25519MLKEM768`) in front of xzmercury, or
   recorded traffic may be decrypted later.
5. **Insider with orchestrator rights** can distinguish decoys by
   construction. The decoy registry must not be readable by pipeline
   identities; treat its access list like the key store.

## Proposed configuration (provisional)

```yaml
decoys:
  enabled: false
  idle_after: 10s
  interval_min: 3s
  interval_max: 5s          # uniform jitter between min and max
  max_in_flight: 200
  quota_group: decoys
  shelf:
    - path: /var/tdtp/outbox/archive
      count: 20
      rearm_before_ttl: 60s
  alarm:
    sink: xzmercury:events    # Redis Pub/Sub, plus optional webhook
```

## Open questions

- Should decoy bind be a separate endpoint (`/api/keys/decoy/bind`) with its
  own credentials instead of a flag on `bind`? A flag is simpler; a separate
  endpoint keeps pipeline identities from ever setting it.
- Where is the decoy registry kept: Mercury Redis (RAM, same trust zone as
  keys) or Pipeline Redis (persistent, but readable by more components)?
- How to keep decoy file names and sizes unlinkable to the generator's
  seed after a long observation period?
- Interaction with the existing request tracker states (`approved`,
  `consumed`, `rejected`) — add `consumed_decoy` or keep decoys out of the
  tracker entirely?
