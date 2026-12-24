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

## Record sizes: target, derivation and sensitivity

### Decision
The plan asked for a non-active user of about 1.5 to 1.6 KB and an active user of about 2 KB. Measured on the
cluster, a view costs only about 13 bytes, so those two numbers cannot both be reached by changing the
preferences (see `docs/ai-use-log.md`). **Decision (the user's):** one preferences shape, grown so that a
steady-state user, one with the maximum of 20 views, is about **2.5 KB, the customer's stated figure**. The
plan's 1.5 to 1.6 KB and 2 KB targets are superseded.

### Measured facts (observed on the cluster, `data_used_bytes` per node / `objects`)
| | bytes per record |
|---|---|
| inactive user, previous generator | 1,481.6 |
| active user, previous generator, 12.44 views on average | 1,645.0 |
| **one view entry** | **13.1** ((1,645.0 - 1,481.6) / 12.44) |
| catalog item (10 tags) | 176.0 |
| fixed record overhead (stored size minus the packed prefs document) | 64.7 (1,481.6 - 1,416.8) |

A record is therefore about `65 + packed prefs + 13.1 x views` bytes. The 13.1 bytes are an integer item ID
(3 bytes while IDs are below 65,536) plus an integer timestamp in milliseconds (9 bytes) plus map overhead.

### The new shape
Every generated preferences document is now the same size, by construction: 12 categorical preferences whose
values have equal length within a field, 32 brand affinities, 48 category weights and 4 recent searches, all of
fixed width. It packs to **2,180 bytes** for every user (unit-tested over 20,000 users). Predicted stored sizes
(arithmetic from the figures above, **not yet measured**):

| Record | predicted bytes |
|---|---|
| inactive user (no views) | 2,244.7 (about 2.25 KB) |
| active user as loaded (5 to 20 views, 12.44 on average) | 2,408 |
| steady-state user (20 views) | 2,507 (about 2.5 KB) |

`recsvc load` and `recsvc stats` print the measured `bytes/record` per node; the measured figures replace these
predictions in this file once the calibration loads have been run.

### The customer's 2.5 KB is about 90% preferences
20 views x 13.1 bytes = 262 bytes, which is 10.5% of 2.5 KB. The other 89.5% (about 2,237 bytes) is preferences
plus the fixed record overhead. This holds only for a view event of two small integers; see below.

### Sensitivity of the record size to the size of a view event
`record = P + 20 x v`, where P is preferences plus overhead and v is the bytes per view entry. Arithmetic, not
measurements; only v = 13.1 was measured.

| bytes per view v | views, 20 of them | record if P stays 2,245 | P that keeps the record at 2,500 | views' share of 2,500 |
|---|---|---|---|---|
| 13.1 (measured) | 262 | 2,507 | 2,238 | 10.5% |
| 25 | 500 | 2,745 | 2,000 | 20% |
| 36 (what the plan's 2 KB target implied) | 720 | 2,965 | 1,780 | 29% |
| 50 | 1,000 | 3,245 | 1,500 | 40% |
| 100 | 2,000 | 4,245 | 500 | 80% |

- A real view event probably carries more than two integers (an event type, a string item ID, a dwell time ...);
  that is not known. If it does, then either the preferences are smaller than 2.2 KB or the record is larger than
  2.5 KB: every extra byte per view adds 20 bytes to a full record.
- The record is rewritten as a whole on every `AddView`, so the bytes written per event scale with the record
  size, not with the view size, and the bytes read per profile read are about the record size.
- Integer widths grow with the values: item IDs from 65,536 up take 5 bytes instead of 3, so with the 200,000
  item catalog of the large load a view costs about 1 to 2 bytes more than the 13.1 measured with 2,000 items
  (inferred from the encoding, not measured).

### Predicted data volume (arithmetic from the predicted sizes, to be checked)
With RF 2 on 2 nodes each node holds a copy of everything. The 1,000,000-user load: 900,000 inactive x 2,245 +
100,000 active x 2,408 + 200,000 items x 176 = about 2.3 GB per node. The full 10M-user data set (9M inactive,
1M with 20 views, 2M items): about 23 GB per node.

### `set_pref` does not change the record size
Every document, loaded or written by `set_pref`, packs to the same size and has the same structure
(`synth.PrefsPool` uses the same generator; `TestPoolDocumentsMatchTheLoadedOnes` and
`TestEveryPrefsDocumentHasTheSameEncodedSize` check it, and `recsvc verify` checks the structure on the
server). Measuring `recsvc stats` before and after a `set_pref` run on the cluster is the end-to-end check.

`data_used_bytes` includes tombstones (48 bytes each); the calibration loads had none.
