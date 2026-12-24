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

## Synthetic data sizes (measured on the cluster; reconciliation pending)

`internal/synth` generates preferences with a target of about 1.5 KB. Measured after loads of 10,000
users and 2,000 items (`data_used_bytes` per node divided by `objects`; each of the two nodes holds a
copy of every record, RF 2, and the server's `objects` counter counts every stored copy):

| Record | bytes per record |
|---|---|
| inactive user (no views) | 1,481.6 |
| active user, 12.44 views on average | 1,645.0 |
| one view entry | 13.1 |
| active user with 20 views (derived) | about 1,744 |
| catalog item (10 tags) | 176.0 |

A view is two small integers, so views add little: even 20 of them add only about 260 bytes. The plan's
targets (inactive 1.5 to 1.6 KB, active about 2 KB; the customer states about 2.5 KB per user) cannot both be
met by changing the preferences alone, and no change has been made yet. Benchmarks touch only active users, so
the active size sets the bytes per read and per write. The JSON length of the generated prefs on the
development machine (1,547 bytes) is a different quantity and must not be compared with these figures.
`data_used_bytes` includes tombstones (48 bytes each); the calibration loads had none.
