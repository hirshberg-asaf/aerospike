# Data model (Model A) and known limitations

## Records and bins

| Set | Key | Bin | Type |
|---|---|---|---|
| `users` | user ID (int64) | `prefs` | map (string keys), owned by a separate service |
| `users` | user ID (int64) | `views` | ordered map `item_id -> unix ms`, created `KEY_VALUE_ORDERED` by the first `AddView`; at most 20 entries |
| `items` | item ID (int64) | `tags` | list of strings (~10) |

No record TTL (written with "never expire"). The key digest is used; `SendKey` is not set.

## Operations

| Operation | Mechanism |
|---|---|
| `CreateUser` | `Put` of `prefs` only, `CREATE_ONLY` |
| `AddView` | one `Operate`, `UPDATE_ONLY`: map put, remove values older than the cutoff, trim to the newest 20 |
| `SetPreferences` | `Put` of `prefs` only, `UPDATE_ONLY` |
| `GetUser` | `Get` of `prefs`, `views`; client drops views older than 7 days, sorts newest first (ties: ascending item ID), keeps 20 |
| `GetTags` | one `BatchGet`; a missing item yields empty tags |
| `DeleteUser` | `Delete` with durable delete; deleting a missing user is not an error |

## Limitations (phase 1)

- Last write wins per item: an out-of-order event with an older timestamp overwrites a newer timestamp for the same item.
- Which entries the server keeps among equal timestamps at the trim boundary is not specified and not asserted. Observed once on the cluster: it kept the 20 highest item IDs. The integration test only logs it.
- Concurrency of `AddView` and `DeleteUser` on one user is checked by an integration test (20 rounds, no resurrected record); see `docs/ai-use-log.md` for how strong that evidence is.

## Synthetic data sizes (first datapoint; calibration not finished)

`internal/synth` generates preferences with a target of about 1.5 KB. Measured on the cluster after
a load of 10,000 users (1,000 of them active, with views) and 2,000 items:

| | per node | records | bytes per record |
|---|---|---|---|
| users set, `data_used_bytes` | 14,980,032 | 10,000 | **1,498** (average over active and inactive users) |
| items set, `data_used_bytes` | 353,344 | 2,000 | **176.7** |

Each of the two nodes holds a copy of every record (RF 2), and the server's `objects` counter counts
every stored copy. The figures may include the tombstones the sets still held. They are averages:
the plan's targets (a non-active user about 1.5 to 1.6 KB, an active user about 2 KB; the customer
states about 2.5 KB per user) need the split, which comes from two small loads with
`--active-fraction 0` and `--active-fraction 1` and the same arithmetic. Until then, treat the
active-user size as unknown. The JSON length of the generated prefs on the development machine
(1,547 bytes) is a different quantity and should not be compared with these figures.
