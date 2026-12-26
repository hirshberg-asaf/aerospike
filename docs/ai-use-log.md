# AI use log: corrections to the plan

Each entry: what the plan said, what the docs/source say, how it was verified.
Source for client facts: `github.com/aerospike/aerospike-client-go/v8@v8.10.0`
(module source and `go.mod`, fetched from the Go module proxy), plus Go package docs.

## 1. Client constructor name
- **Plan:** implied `NewClientWithPolicyAndHosts`.
- **Actual:** `NewClientWithPolicyAndHost(policy *ClientPolicy, hosts ...*Host)` (singular "Host", variadic). `as.NewHosts("host:port", ...)` parses the seed list.
- **Verified:** `client.go` in the v8.10.0 module source; the code compiles against it.

## 2. No `ErrKeyExists` sentinel
- **Plan (section 15):** map "key exists" with `errors.Is` or the result code.
- **Actual:** the client has `as.ErrKeyNotFound` but no matching sentinel for key-exists. Use the result code `KEY_EXISTS_ERROR` (via `*as.AerospikeError.ResultCode` / `Matches`). `ErrKeyNotFound` works with `errors.Is`.
- **Verified:** `grep ErrKey error.go` in the module source; `types.KEY_EXISTS_ERROR` exists in `types/result_code.go`.

## 3. Client error text contains node addresses (affects the "no addresses" rule)
- **Plan:** only `config.Redacted()` is mentioned as address-safe.
- **Actual:** `(*AerospikeError).Error()` formats `... Node: %s ...`, so printing or logging a client error leaks a node address.
- **Action:** `store.SafeError` prints only the result code. Never print a raw client error in `check`, logs or result files.
- **Verified:** `Error()` implementation in `error.go`.

## 4. Minimum Go version and module facts
- **Plan:** "confirm the current major version and its minimum Go version".
- **Actual:** latest is v8.10.0, `go 1.23.0` in its `go.mod`. v8.3.0 to v8.4.1 and v8.8.0 are retracted (do not pin those). Repo uses `go 1.23.0`.
- **Verified:** Go proxy `@latest` and the module `go.mod`.

## 5. Policy field names (confirmed, plan wording was a guess)
- `ClientPolicy.ConnectionQueueSize`, `ClientPolicy.MinConnectionsPerNode` exist (default queue 100).
- Timeouts are `BasePolicy.TotalTimeout` (embedded in `WritePolicy`); `WritePolicy.CommitLevel`, `.RecordExistsAction`, `.DurableDelete` exist.
- "Never expire" is `as.TTLDontExpire` (MaxUint32), passed as the expiration in `NewWritePolicy(generation, expiration)`.
- `Truncate(policy *InfoPolicy, namespace, set string, beforeLastUpdate *time.Time)` is the truncate call.

## Environment note (not a plan correction)
Inside the sandbox, Go's TLS verification against the module proxy fails (`x509: OSStatus -26276`); module downloads were run outside the sandbox. No effect on the deliverable.

## Step 3 source check: map, rank, batch and record-exists API (API shape only)

Checked against `cdt_map.go`, `client.go`, `record_exists_action.go`, `batch_policy.go`
and `types/result_code.go` of v8.10.0. **Source gives shape, not server behavior; every
behavior question below is left to `cmd/spike` and marked "unverified until spike".**
Each finding is marked `confirmed` or `wrong name or signature`.

| # | Item | Mark | Finding |
|---|---|---|---|
| 6 | Map policy and order constants | confirmed | `as.NewMapPolicyWithFlags(as.MapOrder.KEY_VALUE_ORDERED, as.MapWriteFlagsDefault)`. Order constants: `MapOrder.UNORDERED / KEY_ORDERED / KEY_VALUE_ORDERED`. `NewMapPolicy(order, MapWriteMode.X)` is for servers < 4.3 only. The policy's order applies when the map is created ("dictates the type of map to create when it does not exist"). |
| 7 | `MapPutOp` | confirmed | `MapPutOp(policy *MapPolicy, bin string, key, value any, ctx ...*CDTContext)`. Doc: returns the map size. |
| 8 | `MapPutItemsOp` | confirmed | takes `map[interface{}]interface{}`, not `map[int64]int64`; the loader must convert. |
| 9 | `MapRemoveByValueRangeOp` | confirmed | `(bin, valueBegin, valueEnd any, returnType, ctx...)`. Doc comment: begin inclusive, end exclusive; "If valueBegin is nil, the range is less than valueEnd. If valueEnd is nil, the range is greater than equal to valueBegin." So "older than cutoff" is `(bin, nil, cutoffMs, ...)`. Whether a nil bound is accepted by the server: unverified until spike. |
| 10 | `MapRemoveByRankRangeOp` | confirmed (signature note) | `(bin string, rank int, returnType, ctx...)` has **no count**: "removes map items starting at specified rank to the last ranked item". The count form is a separate function, `MapRemoveByRankRangeCountOp(bin, rank, count, returnType)`. So "keep ranks -20..-1" can be written either as `RemoveByRankRangeOp(bin, -20, NONE\|INVERTED)` or `RemoveByRankRangeCountOp(bin, -20, 20, NONE\|INVERTED)`. Behavior when \|rank\| > map size: unverified until spike. |
| 11 | `MapReturnType` | confirmed | `NONE`=0, `COUNT`=5, `INVERTED`=0x10000 (a flag, combine with `\|`). Doc: with INVERTED "the keys outside of the specified key range will be removed and returned". |
| 12 | `MapGetByRankRangeOp` | confirmed (signature note) | `(bin, rank, returnType)` is rank to last; `MapGetByRankRangeCountOp(bin, rank, count, returnType)` limits the count. |
| 13 | `MapSizeOp` | confirmed | `MapSizeOp(bin, ctx...)`, a read op. |
| 14 | `Operate` with mixed ops | confirmed | `Operate(*WritePolicy, *Key, ...*Operation) (*Record, Error)`. Doc: "Single operation returns value directly. `OpResults` ([]any) is only returned when multiple operations target the same bin." Order and content of `OpResults` entries for ops with `NONE`: unverified until spike. The method carries a "TODO: remove in next major release" comment but is not marked deprecated. |
| 15 | `BatchGet` | confirmed | `BatchGet(*BatchPolicy, []*Key, ...string) ([]*Record, Error)`. Doc: positional order, "If a key is not found, the positional record will be nil". Needs a `BatchPolicy` (added to `store.Policies.Batch`, same total timeout as reads). Behavior with a mix of present and missing keys: unverified until spike. |
| 16 | `UPDATE_ONLY` / `CREATE_ONLY` | confirmed | constants are package-level `as.UPDATE_ONLY`, `as.CREATE_ONLY` on `WritePolicy.RecordExistsAction`. Source docs: `UPDATE_ONLY` "Fail if record does not exist", `CREATE_ONLY` "Fail if record exists". `KEY_EXISTS_ERROR` is documented for create-only on an existing record. |
| 17 | Result code for `UPDATE_ONLY` on a missing record | unverified | the source does not state it. `KEY_NOT_FOUND_ERROR` is documented as "retrieving, touching or replacing a record that doesn't exist". Expected but not assumed: spike prints the observed code. |
| 18 | No-fail flag on remove ops | confirmed (answers section 15) | `MapWriteFlagsNoFail` exists but only as a flag of `MapPolicy` for put operations. None of the remove ops takes a flag or policy, so there is no no-fail style flag for remove-by-rank. |

Neither of the two "signature note" items is a wrong name; none of the names in the
step 3 brief turned out to be wrong. The one real consequence for the plan: the plan's
trim idea works without a count (`RemoveByRankRangeOp` from -20 inverted), but only the
spike can tell whether it errors on short maps.

## Step 3 spike results (observed on the real cluster, server build 8.2.1.0)

Raw output: `docs/spike-output.txt` (24 PASS, 0 FAIL, 5 INFO, 24 reserved records created
and deleted, no leftovers). This resolves rows 9, 10, 14, 15 and 17 of the source-check
table above, which were marked "unverified until spike". Conclusions per operation:

| Operation | Observed | Conclusion for the store layer |
|---|---|---|
| Ordered map via `MapPutOp` with `KEY_VALUE_ORDERED` | keys inserted 30,10,20 read back by index as 10,20,30; record was created by the first op | works; use one `MapPolicy` for every put |
| Remove by value range, nil lower bound | `(nil, 300)` removed 100 and 200 and kept 300; returned `COUNT` was correct | nil lower bound accepted; end bound is exclusive (300 kept). The inclusive begin bound was not exercised at an exact value |
| Remove by value range, nil upper bound | `(250, nil)` removed 300 and 400 | nil upper bound accepted |
| Trim to 20, rank range from -20, `NONE\|INVERTED` (s1) | empty map, 5, 20 and 25 entries: no error, kept exactly the highest `min(n,20)` values | **chosen**: one op, no size check needed |
| Trim with count variant (s1b) | same results as s1 | works, not needed |
| Trim with size check plus remove (s2) | correct, but 2 round trips at 25 entries | rejected, no fallback needed |
| Trim on a record that has no `views` bin | no error. Whether it created an empty bin was not inspected | harmless; `AddView` always puts first |
| Plan's three ops in one `Operate` | 20 existing + 1 new: 20 left, lowest dropped. Cutoff removed the 5 old entries (16 left). An event older than the cutoff was put and removed again (no error, absent). Same item twice: still 20 entries, value updated | the plan's `AddView` design works as specified, atomically on the record |
| `UPDATE_ONLY` on a missing record | `Operate` and `Put` both return `KEY_NOT_FOUND_ERROR` (code 2), `errors.Is(err, as.ErrKeyNotFound)` is true, no record created | map to `ErrUserNotFound` by result code |
| `CREATE_ONLY` on an existing record | `KEY_EXISTS_ERROR` (code 5), existing data unchanged | map to `ErrUserExists` by result code |
| `Put` of only `prefs` | `views` unchanged (7 entries before and after), `prefs` replaced as a whole (old keys gone) | confirmed; never use `REPLACE` |
| Record TTL with `TTLDontExpire` | the server returns expiration 4294967295 (the "never expire" value), and the writes were accepted | no server TTL change needed for the writes made so far; `nsup`-related namespace settings were not inspected |

### Things the plan did not say (surprises that affect the code)

1. **An ordered map comes back from `Get` as `[]aerospike.MapPair`**, not `map[any]any`.
   `GetUser` must decode `[]MapPair` (and may also accept `map[any]any`). Values and keys
   are Go `int`. An emptied map is still returned as an empty `[]MapPair`, not a missing bin.
2. **`Operate` result shape.** Several ops on one bin return `as.OpResults` with one entry per
   op, in order, including a `nil` entry for an op whose return type is `NONE`:
   `{21, 0, nil}` for put (map size), remove-old (`COUNT`), trim (`NONE`). `AddView` does not
   need the results, so use `NONE` for both removes and ignore the record.
3. **`BatchGet` returns tags as `[]interface{}`**, not `[]string`. `GetTags` must convert.
   A missing item is a nil record at its position and the batch itself has no error.
4. **The rank-range trim does not fail on out-of-range negative ranks** (maps with 0, 5 and
   20 entries), so the plan's worry about "range larger than the map" did not materialize.
5. **Not covered by the spike** (do not read it as proven): equal timestamps on different
   items (rank ties), concurrent `AddView`/`SetPreferences` on one user (step 7), and any
   latency figure. The spike also ran single-threaded and does not tell whether the 3 ms
   target holds.

### Decision for step 4
`AddView` = one `Operate`, `UPDATE_ONLY`: `MapPutOp(mp, "views", item, ts)`,
`MapRemoveByValueRangeOp("views", nil, cutoffMs, NONE)`,
`MapRemoveByRankRangeOp("views", -20, NONE|INVERTED)`.

## Step 4 store layer: implementation notes

- **(confirmed in source)** `Get` on a missing key returns an `*AerospikeError` with `KEY_NOT_FOUND_ERROR`; `Delete` returns `(existed bool, err)`. The store maps by result code only (`store.ResultCode`), never by message.
- **(observed on cluster, spike)** The views bin is decoded from `[]aerospike.MapPair`; an emptied map is an empty list; tags come back as `[]interface{}`; the prefs bin comes back as `map[any]any`. `store.DecodeViewMap`, `DecodePrefs` and `DecodeTags` handle exactly these shapes and are pure functions with unit tests.
- **(design, found while implementing)** A raw client error prints a node address, and the store returns client errors to callers. Fix: every error leaving `store` is an `*OpError` whose `Error()` text is built with `SafeError` (operation name plus result code only). `Unwrap` still exposes the original for `errors.As` / `ResultCode`. A caller that prints a store error with `%v` can therefore not leak an address.
- **(design choice, not a plan item)** Tie-break at the read side: equal timestamps are ordered by ascending item ID. The server's choice among equal-timestamp entries at the trim boundary is not known and is deliberately not asserted anywhere; an integration test only logs what the server keeps.
- **(design choice)** Read-side age boundary: a view exactly `MaxViewAge` old is kept (`ts >= now - 7d`), matching the server's exclusive end bound on the value-range remove that the spike observed.

## Step 7: bug found by the unit tests (client error types)

- **What I assumed (wrong):** every error the client returns is an `*as.AerospikeError`, so `errors.As(err, &ae)` is enough to read the result code (that is what `store.ResultCode` and `SafeError` did in steps 2 to 4).
- **What the source says (confirmed in source, v8.10.0, `error.go`):** the client has a second concrete type, `constAerospikeError`, behind the sentinels `as.ErrTimeout`, `as.ErrKeyNotFound`, `as.ErrConnectionPoolExhausted` and others. It embeds `AerospikeError` by value, so `errors.As` to `*as.AerospikeError` does not match it, and its code is only reachable through `errors.Is(err, &as.AerospikeError{ResultCode: c})`.
- **How it showed up:** the new `TestSafeError...` and `TestResultCodeCoversSentinelAndRegularErrors` unit tests failed (`SafeError(as.ErrKeyNotFound)` printed "non-aerospike error"). It was not visible on the cluster because the commands in the spike returned regular `*AerospikeError` values.
- **Why it matters:** a timeout reported as a sentinel would have been classified as "other" by the benchmark's error classification.
- **Fix:** `ResultCode` falls back to scanning the result-code range with `errors.Is`; `SafeError` prints the code for both types. Not yet seen on the cluster which paths return sentinels versus regular errors; the integration tests do not force a timeout.

## Step 7: test design notes

- **(design)** "Prefs equal the last written value" in the concurrency test uses ONE sequential `SetPreferences` writer while 16 goroutines add views, because with several concurrent prefs writers "last" is not defined from the client side.
- **(design)** The race test `AddView` vs `DeleteUser` reports a surviving record as `FINDING:` and fails the test rather than logging quietly.
- **(design)** The equal-timestamp test only logs which items the server kept (read straight from the bin) and what `GetUser` returns after the client tie-break. Nothing is asserted about the server's choice.

## `check` addition: namespace mode (setting names now verified on the cluster)

- **Status: observed on cluster.** The names `replication-factor`, `strong-consistency` and `storage-engine`, read with the info command `get-config:context=namespace;id=<ns>`, all exist and returned values on both nodes: `replication-factor=2`, `strong-consistency=false`, `storage-engine=device` (source: get-config; the `namespace/<ns>` fallback was not needed). `check` reported "AP (strong-consistency off) with replication factor 2: OK".
- **What was not done:** the names were still not read from the official docs. Aerospike's docs host was blocked from the development environment, so the verification is the info output of the cluster itself, not the documentation.
- **Safety kept:** `check` prints a value only if it is a short plain word (`^[A-Za-z0-9_-]{1,32}$`); the three values above passed that filter.

## Step 7 integration results (observed on cluster, server build 8.2.1.0)

Raw output: `docs/integration-output.txt`. All 11 integration tests passed, none skipped.
(An earlier run on the bastion showed all tests as SKIP because `AS_SEEDS` was unset there;
it touched nothing and is not evidence of anything.)

| Test | Result |
|---|---|
| 25 views added | exactly 20 remain, the newest 20; the server itself holds 20 entries (trim happens on write); prefs untouched |
| same item twice | one entry, latest timestamp |
| view older than 7 days | not stored by `AddView`; and an old entry inserted behind the store's back is filtered by `GetUser` |
| `AddView` / `SetPreferences` on a missing user | `ErrUserNotFound`, no record created |
| `AddView` after `DeleteUser` | `ErrUserNotFound`, no record created |
| `CreateUser` twice | `ErrUserExists`, existing prefs unchanged |
| 16 goroutines x 50 `AddView` (every 7th with an 8-day-old timestamp) + 200 sequential `SetPreferences` + a reader, one record | no errors, prefs equal the last written value, at most 20 views, none older than 7 days on the server, 1000 operations in 164 ms |
| `AddView` racing `DeleteUser`, 20 rounds, 4 adders each | 0 resurrected records |
| 25 items with one identical timestamp | **the server kept items 105..124, i.e. dropped the 5 lowest item IDs (100..104)** |
| `GetTags` with a missing item | empty non-nil slice for it, no error |

### What these results do and do not show

1. **Ties at the trim boundary (observed once, not asserted):** with equal timestamps the server kept the 20 highest item IDs. This is consistent with the map being key-ordered within equal values, but it is one observation of one run, and it is the inverse of the client's read-side tie-break (ascending item ID). It does not matter for correctness today: the server trims to 20 on write, so the client's tie-break only orders entries that were already kept.
2. **The delete race is weaker evidence than "0 resurrected" suggests.** The test does not count how many `AddView` calls actually landed after the delete (and got `ErrUserNotFound`) versus finished before it. The 20 rounds took about 5 ms each, so some rounds may have ended before the delete ran. The result is consistent with `UPDATE_ONLY` preventing resurrection, but the test does not prove the race window was hit. A counter of rounds in which at least one `AddView` saw `ErrUserNotFound` would make it meaningful.
3. **The 164 ms figure is a smoke number, not a benchmark:** one process, one record, 17 goroutines, no latency percentiles, no warm-up. It says no timeouts or errors occurred at that concurrency on a hot record, nothing more.

## Equal timestamps at the trim boundary: observed once on cluster, not asserted

- **Observation (observed once on cluster, not asserted):** 25 items added with one identical timestamp (items 100 to 124): the server kept the 20 highest item IDs (105..124) and dropped 100 to 104. `GetUser` then returned the same 20, in ascending item-ID order from the client tie-break.
- **Not a rule:** one run, one record, no assertion in any test. The test only logs it. Nothing in the code relies on it.

## Delete race test strengthened

- **Why:** the first version could not show that an `AddView` ever landed after the delete (each round took about 5 ms and the writers stopped at the first `ErrUserNotFound`).
- **Now:** 4 writers are started and confirmed to be writing before `DeleteUser`, and keep running for a 10 ms grace period after it returns. Per round the test logs how many `AddView` calls returned `ErrUserNotFound` and how many of those started before `DeleteUser` returned. A round with zero such calls fails the test; a surviving record fails it as a `FINDING`. Not yet run on the cluster.

## Step 9 metrics: design notes

- **(design)** The recorder keeps ONE HdrHistogram per operation (1 us to 10 s, 3 significant digits) and records the latency of every call, successful or not, plus atomic counters per class (`ok`, `timeout`, `not_found`, `other`). Timeouts therefore appear in the tail percentiles instead of vanishing; a consumer who wants successful-only latency would need a separate histogram, which is not built.
- **(design)** Classification goes by sentinel errors and result codes (`errors.Is(err, ErrUserNotFound)`, `store.ResultCode`), never by text. It relies on the sentinel fix from step 7: `as.ErrTimeout` and `as.ErrNetTimeout` are the client's sentinel type and are classified as `timeout` (unit-tested). `ErrUserExists` counts as `other`.
- **(dependency)** `github.com/HdrHistogram/hdrhistogram-go v1.4.0` re-added to `go.mod` (the earlier `go mod tidy` had dropped it because nothing imported it).
- **(test)** `go test -race ./internal/metrics` passes on the development machine (8 goroutines recording and snapshotting concurrently). Not run on the cluster: the recorder has no cluster dependency; the decorators are first exercised against the real store by `recsvc demo`.

## Step 8 (batch 1): demo, verify, inspect

None of the three has been run on the cluster yet; their logic is covered by unit tests only (the demo scenario runs on the in-memory fake). Entries become "observed on cluster" after the first run.

- **(plan clarification, found while designing `verify`)** The plan says `verify` checks "none older than 7 days". That cannot hold for the STORED data: retention is enforced on write (trim) and on read (filter), never by TTL, so a user who has not been written to for a while still holds entries older than 7 days (the loader writes views up to 7 days minus 1 hour old, so some become expired an hour later). `verify` therefore splits the check: **hard invariants** are what the server stores at most 20 entries, the prefs keep the generated structure, and `GetUser` returns at most 20 views, none older than 7 days, newest first; **stored entries older than 7 days** are reported as INFO (count of users and oldest age), not as a violation.
- **(design)** `verify` reads the raw record through a new `store.Aerospike.Inspect` (not part of the `ProfileStore` interface) because `GetUser` filters and caps on the client and would hide a server-side violation such as 21 stored views.
- **(design)** "Prefs unchanged in structure" is `synth.ValidatePrefsStructure`: exactly the 14 generated top-level fields with the right types and sizes. It accepts the shapes the client returns (nested maps as `map[any]any`). Unit-tested against the generator, a round-tripped shape, and seven corrupted variants.
- **(design)** The demo scenario is a function over interfaces (`runScenario`), so the same 13 steps run against the in-memory fake in a unit test and against the cluster with `recsvc demo`. The demo prints the metrics table of its own calls, which is the first use of the timing decorators against the real store.
- **(reserved IDs)** The demo uses users `base+30000..` and items `base+40000..`; it deletes only those IDs (after an `Exists` check, to avoid creating tombstones for records that are not there) before and after the run.

## Race test and demo run on the cluster (observed on cluster, commit ae7e37f)

Raw output: `docs/race-and-demo-output.txt`. (A first attempt used stale binaries from before step 8: the demo printed "not implemented yet" and the race test printed the old one-line log. Nothing was concluded from it. The binaries were then verified by sha256 and `recsvc version` before the real run.)

- **`AddView` vs `DeleteUser` (observed on cluster):** 20 rounds, 4 writers confirmed writing before the delete and running 10 ms after it. In every round, 162 to 409 calls returned `ErrUserNotFound` after the delete; in total 5282, of which **111 started before `DeleteUser` returned** (3 to 10 per round) and were therefore genuinely in flight at the moment of the delete. **0 resurrected records.** The earlier weakness (the window might never have been hit) is closed.
- **How strong that is:** the 111 in-flight calls are the meaningful number; the other 5171 are later attempts by writers still looping. It covers one client, one record at a time, no network partition and no node failure, and a durable delete with RF 2 in AP mode. It does not show that a deleted user cannot reappear after a partition heals; the plan's requirement "once a user is deleted, their data must never reappear" is only exercised for late writes by the application, not for cluster-level failures.
- **`recsvc demo` (observed on cluster):** 13 of 13 steps PASS, 35 reserved records deleted at the end, none before. The per-operation counts in the latency table match the scenario exactly (for example 40 `add_view` calls with 2 `not_found`, 7 `create_user` with 1 `other` = the intended `ErrUserExists`, 4 `profile_total` with 1 `not_found` for the deleted user), so the timing decorators record what they should.
- **Latency numbers from the demo are not a benchmark:** 1 to 40 calls per operation, one at a time, cold connections. The p99 of 30 samples is the maximum. They only show round trips of roughly 0.3 to 0.7 ms at p50 from the client machine.

## Steps 10 and 11 (loader, bench runner): design notes and what is NOT verified yet

Everything below is covered by unit tests on the in-memory fake (including `-race`); none of it has been run on the cluster yet. Each item marked UNVERIFIED becomes "observed on cluster" after the first load or bench run.

- **UNVERIFIED: one `Operate` with a bin put plus map puts.** The loader writes an active user as `PutOp(prefs)` plus one `MapPutOp` per view in a single `Operate` that CREATES the record (default record-exists action). The spike proved map-only operations on an existing record and a Put-only create, not this combination. The first 10,000-user load is the test; a failure shows up as errors on every active user.
- **UNVERIFIED: the set statistics info command.** The load prints per-node object counts read with `sets/<ns>/<set>` (fallback: `sets`), parsing `key=value` fields separated by `:` and entries by `;`, and keeps only the numeric fields `objects`, `tombstones`, `data_used_bytes`, `memory_data_bytes`, `device_data_bytes`. The command and the field names are from memory, not from the docs (the docs host was not reachable). If a name is wrong the load prints "objects not found in the info output" instead of failing.
- **UNVERIFIED: what the server's `objects` counter counts.** It may count unique records or every stored copy (replication factor 2). The load does not assume either: it prints per-node values, their sum, and says whether the sum equals the records written, equals them times the replication factor, or matches neither (a loud mismatch message, not a failure).
- **(design, per your instructions)** `load --truncate` prints the namespace and both set names before doing anything, and refuses unless `--yes` is also given; it refuses before connecting. `--yes` without `--truncate` is an error. Truncate is asynchronous on the server; the client docs state that records written after the call get a later last-update time and are not removed, so no pause is added.
- **(design)** The loader keeps going after individual write errors, counts them by class (`timeout`, `not_found`, `other`), keeps up to 5 distinct sanitized error samples (through `SafeError`, never raw text) and aborts after more than 1000 errors, so a dead cluster does not produce a million errors. A load with any error exits non-zero.
- **(design)** Re-running the loader WITHOUT `--truncate` overwrites prefs and merges views into the existing views map; it is not a clean reload. The result file says so in its notes.
- **(design, per your instructions)** `add_view` and `set_pref` target only active users `0..active-1` (a unit test checks that no other user changes). `read` also targets `0..active-1`, as the plan says. `--active-users` defaults to `users/10`, which matches the loader default `--active-fraction 0.1`; if the load used another fraction, pass `--active-users` explicitly.
- **(design)** `set_pref` writes documents from a fixed pool of 32 generated prefs, so the benchmark measures the database, not the generator.
- **(design, per your instructions)** `bench` exits non-zero when more than 1% of the calls of the primary operation fail (errors = timeouts, not-found and other; exactly 1% passes), or when nothing was recorded. The result JSON carries the same verdict (`verdict.error_rate`, `error_rate_threshold`, `error_rate_exceeded`, `passed`, `reason`), and the file is written before the exit status is decided.
- **(design, per your instructions)** Operations live in `internal/bench/ops.go` as a registry (`Register`, `Lookup`, `Names`): an `Op` has a name, the recorder name that defines its throughput (`Primary`), a `Run` function and an environment check. `runner.go` and `result.go` never name an operation. A unit test registers a new operation and runs it without touching either file, which is the extension path for `create_user`, `delete_user` and a mixed workload.
- **(design)** Warmup is dropped by resetting the cumulative recorder when the warmup ends; the interval series (printed to stderr and stored in the JSON) covers warmup and measurement and marks each interval's phase. A run lasts warmup + duration; only the duration is measured.
- **(design)** Client saturation is process CPU time (`getrusage`, user + system) during the measured window divided by wall time times the number of cores. It does not know about cgroup CPU limits. The JSON adds a note when it exceeds 70%.
- **(design)** Every call's latency is recorded, successful or not, and the closed-loop caveat (coordinated omission) is a fixed note in every result file.

## Steps 10 and 11 on the cluster (observed on cluster, binary 96cf752, 10,000 users / 2,000 items)

Raw output: `docs/load-and-bench-output.txt`. The three UNVERIFIED items of the previous entry are resolved:

1. **Put + map puts in ONE `Operate` that creates the record: works (observed on cluster).** 1,000 active users were loaded with 12,363 views in total and 0 errors; `inspect --user 0` shows `generation=1`, never-expire TTL, 14 prefs fields and 16 stored views in newest-first order; `verify` finds 0 violations in 1,000 sampled users.
2. **The set statistics command works (observed on cluster):** `sets/<ns>/<set>` returned `objects`, `tombstones` and `data_used_bytes` on both nodes. Not seen (never printed): `memory_data_bytes`, `device_data_bytes`; they are only kept in the result JSON if the server sent them.
3. **The server's `objects` counter counts every stored copy (observed on cluster).** Each of the two nodes reports `objects` equal to the records written (10,000 users, 2,000 items), so the sum over nodes is twice the records written (RF 2, 2 nodes: each node holds a copy of everything). Anyone comparing the "object count" with the number of records must divide the per-set sum by the replication factor.

Further observations (observed on cluster unless marked):

- **Size, first datapoint:** `data_used_bytes` per node / `objects` = 14,980,032 / 10,000 = **1,498 bytes per user record** (10% of them active, with views) and 353,344 / 2,000 = **176.7 bytes per item record**. This is an average over active and inactive users and may include the 42 / 39 tombstones the sets still held; the split into inactive and active users is NOT known yet (calibration needs two small loads with `--active-fraction 0` and `1`). The customer's requirement is about 2.5 KB per user.
- **Tombstones (observed):** the users set reports 42 and 39 tombstones and the items set 28 on each node, after a truncate and a load. Their origin (durable deletes of earlier tests and demos) was not examined, and whether truncate removes tombstones was not examined either.
- **Throughput is set by the concurrency here, not by a server limit:** with 16 closed-loop workers throughput is about 16 / mean latency (read with tags 16/733 us = 21.8K/s against 20.5K measured; read without tags 84K against 74.9K; add_view 44.7K against 41.7K; set_pref 42.4K against 39.3K, using p50 as an optimistic stand-in for the mean). These numbers are not capacity figures; a higher concurrency would be needed to find a limit.
- **Where the read latency goes (observed):** the tag batch has p50 506 us against 193 us for the user get, so it is about 70% of the p50 of the whole profile read (733 us, close to the sum of the two steps). This is the "main design risk" of the plan, now measured; at this tiny working set it costs about 2.6 times the user read.
- **The working set is tiny:** reads, `add_view` and `set_pref` hit only the 1,000 active users and 2,000 items, so the data is certainly cached. All latencies here are best-case figures, not comparable with 10M users of which 1M are active daily. No error, timeout or not-found occurred in any run (about 2.65 million calls).
- **Client CPU per call (observed):** read with tags 211 us (64.8 s CPU / 307,466 calls), read without tags 57 us, `add_view` 30 us, `set_pref` 34 us. The reads used 54% of 8 cores. **The client machine reports 8 cores, the plan says 4 vCPU.** The result JSON stores `num_cpu` so this is visible.
- **Reads got slower after the first interval (observed, cause NOT determined):** with tags 24.3K ops/s in the first interval against 19.9K afterwards (-18%, p99 1.24 ms to 1.44 ms); without tags 82.5K, then 75.1K, then 72.8K (-12%); the write operations stayed flat. Candidates (none tested): client CPU throttling or a boost that ends, garbage collection, a server-side effect. A longer run, and the dashboards at the start and end timestamps of the result files, are the way to find out.
- **Defect in my runner, found from this output and fixed:** the interval ticker started with the run, so the first interval labelled `measure` (5.0 s) also contained the 3 s warmup; the throughput difference above is therefore between "3 s warmup + 2 s measured" and clean 5 s intervals. The runner now closes the warmup interval exactly when the warmup ends and restarts the ticker, so no interval mixes the two phases (unit test added). The measured totals, percentiles and verdicts were NOT affected: the warmup was already dropped from them by the recorder reset. The four result files already written still carry the old labelling.
- **Test flaw fixed:** the registry unit test left its probe operation registered, so it failed when run more than once per process (`-count=3`); it now cleans up.

## Size calibration loads (observed on cluster, binary 2a1078a)

Raw output: `docs/calibration-output.txt`. Two loads of 10,000 users / 2,000 items with `--active-fraction 0` and `1`; `data_used_bytes` per node divided by `objects` (both nodes report identical figures; tombstones were 0 in both).

| Record | bytes per record (observed) | plan target | how |
|---|---|---|---|
| inactive user (prefs only) | **1,481.6** (14,815,808 / 10,000) | about 1.5 to 1.6 KB | slightly under |
| active user, 12.44 views on average | **1,645.0** (16,449,648 / 10,000) | about 2 KB | 355 B under |
| one view entry in the map | **13.1** ((16,449,648 - 14,815,808) / 124,435 views) | not in the plan | derived |
| active user with the maximum 20 views | about **1,744** (1,481.6 + 20 x 13.1) | about 2 KB | derived, not measured |
| catalog item (10 tags) | **176.0** (352,000 / 2,000) | not in the plan | observed |
| tombstone | **48** (the earlier 28 items-set tombstones explain exactly 1,344 B of `data_used_bytes`) | | inferred from that arithmetic |

- **The plan's two size targets are inconsistent with Model A (found from these numbers).** A view is an integer item ID mapped to an integer timestamp and costs about 13 bytes, so even 20 views add only about 260 bytes. The plan's targets (inactive 1.5 to 1.6 KB, active about 2 KB) imply about 450 bytes of views, about 36 bytes per view; the customer's 2.5 KB per user (views + preferences) implies much more per view still. No amount of retuning the PREFERENCES alone can meet both targets: with the prefs tuned to 1.55 KB an active user stays near 1.7 KB.
- **This matters for what the benchmarks mean:** `read`, `add_view` and `set_pref` only touch active users, so the active-user size is the one that determines bytes per read and per write; the inactive size determines the total data volume at 10M users.
- **Earlier datapoint explained:** the first 10,000-user load (1,000 active) gave 1,498 B per record on average; the same arithmetic predicts it to within 0.01%, so that figure was not contaminated by anything unexplained. `data_used_bytes` does include tombstones (48 B each).
- **Bug found in the loader/bench result files:** the default result name has one-second resolution, so these two runs (started in the same second) wrote the same file name and the second run overwrote the first run's JSON. Fixed with `NextFreePath`: a default name that already exists gets `-2`, `-3` ... before `.json`; an explicit `--out` is still written as given. Unit-tested. The first calibration run's JSON is lost; its figures above come from the console output.
- **Decision pending (the user's):** how to reconcile the two targets with the data model (retune the prefs only, enlarge all prefs, give active users richer prefs, or leave synth as is and record the gap). No synth change has been made.

## Record sizes: the user's decision and its implementation

- **Decision (the user's, in answer to the size question):** one preferences shape grown so that a steady-state user (20 views) is about 2.5 KB, the customer's stated figure; inactive users then about 2.25 KB. The plan's targets (inactive 1.5 to 1.6 KB, active about 2 KB) are superseded by this decision.
- **How the size was chosen (design, no cluster run yet):** the packed size of a document is computed locally with the client's `Value.EstimateSize()` (confirmed in source: `Value` has `EstimateSize() (int, Error)`). Calibration against the server: the previous generator packed to 1,416.84 bytes on average and the server stored 1,481.58 bytes per record, so the record overhead is 64.7 bytes. Aiming at 2,245 stored bytes gave 32 brand affinities, 48 category weights and 4 recent searches, which pack to 2,180 bytes. **Predicted, not measured:** inactive 2,244.7, active as loaded 2,408, 20 views 2,507.
- **Surprise found while preparing this:** the previous generator was NOT constant in size. Categorical values of different lengths (for example "low" and "medium") made the packed size vary from 1,401 to 1,434 bytes between users, so a `set_pref` run would have changed record sizes by a few tens of bytes each way, contradicting the requirement that benchmark writes must not change the record size. Fix: within each categorical field all values now have the same length and every other field is fixed-width, so ALL documents pack to exactly 2,180 bytes (unit test over 20,000 users).
- **Pool for `set_pref`:** `synth.PrefsPool` (same generator, IDs far above the loaded ones); a unit test checks size, structure and distinctness against a loaded document.
- **Bug in my demo found by the tests:** the demo's SetPreferences step hard-coded "20 brand affinities"; it now compares the whole brand list.
- **Compatibility break (known):** data loaded with the previous generator has 14 top-level prefs fields and fails `verify`'s structure check (15 fields now). Reload with `--truncate --yes`; `docs/runbook.md` says so.
- **New command `recsvc stats`** prints the per-node set statistics with `bytes/record` (`data_used_bytes / objects`); `recsvc load` prints the same and stores it in its result file. It reads only. Its figure includes tombstones (48 bytes each, inferred earlier).
- **Not done, by the user's instruction:** the 1,000,000-user load.

## Record-size calibration of the new shape (observed on cluster, binary 1aebb04)

Raw output: `docs/size-calibration-output.txt`; the table in `docs/model.md` has predicted against measured. Summary: inactive **2,240.0** bytes (predicted 2,244.7), active as loaded **2,408.3** (2,408.1), 20 views **2,496.0** (2,507.3), item **176.0**. Within 0.5% everywhere; no change to the generator.

- **`set_pref` does not change record sizes (observed on cluster):** `data_used_bytes` was 24,959,968 before and after 574,892 `set_pref` writes (identical to the byte). `verify` passed on 2,000 users (structure intact, 0 violations).
- **Record sizes are multiples of 16 bytes (inference, not looked up):** 2,240 = 140 x 16, 2,496 = 156 x 16, 176 = 11 x 16. That points to 16-byte rounding on the device; the earlier "fixed overhead 64.7 bytes" estimate was partly that rounding (it is 60 bytes for these documents). The per-view cost is about 13 bytes (12.8 at 20 views, 13.5 as loaded).
- **Benchmarks with the larger records and 10x more active users (observed on cluster):** `add_view` 41.3K ok/s, p50 362 us, p99 770 us; `set_pref` 38.3K ok/s, p50 390 us, p99 814 us; 0 errors; client CPU 15% and 17%. Against the earlier 1.5 KB records and 1,000 active users (41.7K and 39.3K ok/s, p99 758 and 809 us) throughput is 1% and 2.5% lower and p99 within 2%. TWO things changed at once (record size 1.5 to 2.5 KB and the active set 1,000 to 10,000 users), so the small difference cannot be attributed to either.
- **Runner interval series, second defect found from this output:** with the labelling fixed (`[warmup 3.0s]`, then measure at 8.0 and 13.0 s), the series still ended at 13.0 s of an 18 s run: the final tick and the end of the run coincide and the end wins, so the last 5 s of the measured window were missing (in the earlier runs the last 3 s). Totals, percentiles and verdicts were not affected (they come from the recorder, not the series). Fixed: the run now emits a final, possibly shorter, interval, and every interval records `length_sec`. A first attempt skipped intervals under 50 ms and the unit test caught it (about 40 ms of calls were dropped); the threshold is now 1 ms. The test now also checks that the measure intervals add up to the recorded total and cover the measured window.
- **Naming fix confirmed on the cluster:** the two back-to-back loads wrote `load-...Z.json` and `load-...Z-2.json`.

## The 1,000,000-user / 200,000-item load (observed on cluster, binary e3776c6)

Raw output: `docs/load-1m-output.txt`. 1,000,000 users (100,000 active) and 200,000 items loaded in 12.9 s (77.5K users/s, 93K writes/s), **0 errors**, 1,247,479 views written (12.47 per active user, in line with the 12.44 of the small loads). Server: 1,000,000 and 200,000 objects on EACH node (sum over nodes = 2 x records written, as before), tombstones 0. `verify` on 2,000 sampled users: 0 missing, 0 violations.

- **Bytes per record at this scale (observed):** users 2,258.8 on average (`data_used_bytes` 2,258,789,536 per node), items 176.0. The prediction from the small loads was 2,256.8 (+0.09%). **Per node the two sets hold 2.294 GB**, as predicted (2.29 GB).
- **Active users are bigger here (derived):** the 900,000 inactive users are exactly 2,240 bytes each, so the 100,000 active users average (2,258,789,536 - 2,016,000,000) / 100,000 = **2,427.9 bytes**, against 2,408.3 with 2,000 items. That is 15.1 bytes per view against 13.1: item IDs from 65,536 up are 5 bytes instead of 3 in the integer encoding (the average item-ID width is 4.34 bytes with 200,000 items against 2.81 with 2,000, which explains about 1.5 of the 2 extra bytes; the rest is probably the 16-byte rounding; inference, not measured). This confirms the earlier prediction that a view would cost 1 to 2 bytes more.
- **Consequence for the steady-state figure (derived, not measured):** a user with 20 views is about 2,240 + 20 x 15.1 = **2,541 bytes (about 2.54 KB)** with a 200,000-item catalog, against the 2,496 measured with 2,000 items; the customer's 2M-item catalog is also in the 5-byte range, so expect about the same, 2.53 to 2.55 KB.
- **Not yet measured at this scale:** every benchmark (all earlier ones used 1,000 or 10,000 active users).

## Final-code checks on the cluster (observed on cluster, commit e3776c6)

Raw output: `docs/final-checks-output.txt`. The 11 integration tests and the 13-step demo pass with the new preferences shape (15 fields) and with 1,000,000 users loaded (they only touch reserved IDs).

- **Delete race, second run (observed on cluster):** 20 rounds, every round had calls landing after the delete (175 to 473), 5,214 in total, of which **85 started before `DeleteUser` returned** (1 to 6 per round; the first run had 111), **0 resurrected records**. Same conclusion as before, same limits (one client, no partition, no node failure).
- **Equal timestamps at the trim boundary, now observed twice (not asserted):** both runs kept items 105 to 124 and dropped 100 to 104, i.e. the 20 highest item IDs. Still two observations of one scenario on one record, not a rule, and no code relies on it.
- **Demo on the new shape (observed on cluster):** the SetPreferences step now compares the whole brand list and the 15-field structure check; it passes. The latency table is again a functional run of 1 to 40 calls per operation, not a benchmark.
- **What this does not prove:** test binaries do not print a version, so that the integration binary on the client is the one built at this commit rests on the copy step; `recsvc version` was checked for the main binary.

## Benchmarks at the 1,000,000-user scale (observed on cluster, binary e3776c6)

Raw output: `docs/bench-1m-output.txt`. 100,000 active users, 200,000 items, concurrency 16, 5 s warmup + 30 s measured, closed loop, one operation at a time. All four runs: **0 errors, 0 timeouts**, verdict PASS; `verify` on 5,000 of the 1,000,000 users: 0 missing, 0 violations.

| Run | ok/s | p50 | p90 | p99 | p99.9 | max | client CPU |
|---|---|---|---|---|---|---|---|
| read, with tags (`profile_total`) | 15,830 | 982 us | 1,303 | **1,610** | 1,887 | 4,895 | 44% of 8 cores |
|  of which `tags_batch` | | 716 | 990 | 1,272 | 1,527 | 4,663 | |
|  of which `user_get` | | 239 | 410 | 604 | 825 | 4,095 | |
| read, no tags | 62,698 | 229 | 412 | **580** | 806 | 6,147 | 56% |
| `add_view` | 42,023 | 355 | 533 | **758** | 971 | 8,839 | 16% |
| `set_pref` | 38,318 | 391 | 583 | **812** | 1,021 | 2,527 | 17% |

- **Reads got slower with the larger data set; writes did not (observed).** Against the 1,000-active-user runs (same concurrency): read with tags 15.8K against 20.5K ok/s (-23%), p50 982 against 733 us (+34%), p99 1,610 against 1,419 us (+13%); read without tags 62.7K against 74.9K (-16%), p50 229 against 190 us (+20%), p99 580 against 508 us. `add_view` (42.0K against 41.7K, p99 758 against 758 us) and `set_pref` (38.3K against 39.3K, p99 812 against 809 us) are unchanged. Within the tag read, `tags_batch` p50 went 506 to 716 us (+41%) and `user_get` p50 193 to 239 us (+24%). THREE things changed at once (active users 1,000 to 100,000; items 2,000 to 200,000; record size 1.5 to 2.4 KB), so none can be blamed on its own. A cheap way to separate the working-set effect: run `read --active-users 1000` on this same 1,000,000-user data.
- **Reads decline over time (observed, cause NOT determined):** with tags 17.5K ops/s in the warmup, then a plateau of 15.7K to 15.9K; without tags a steady slide from 72.9K (warmup) to 61.4K (last interval, -16%), p99 500 to 590 us. Writes do not do this (they rise slightly after the warmup). The same pattern appeared at the 1,000-user scale. Untested candidates: CPU throttling of the client (a burstable instance running out of credits), a server-side effect. Check: run `read` for 120 s while watching the steal-time column of `vmstat 1` on the client, and the server dashboards at the start and end timestamps of the result file.
- **Interval series now complete (observed):** six 5-second measure intervals for the 30 s window, after the warmup interval (the fix of commit 742264f works on the cluster).
- **Little's law again:** 16 / p50 = 16.3K and 69.9K reads/s against 15.8K and 62.7K measured; the throughputs follow the concurrency, they are not capacity limits.
- **Client CPU per call:** read with tags 225 us, without tags 71 us, `add_view` 30 us, `set_pref` 36 us. At 62.7K reads/s the client was 56% busy of 8 cores.
- **Tombstones (observed):** after the reads the users set shows 34 tombstones and the items set 32 on each node, after 0 at the end of the load; `data_used_bytes` rose by 1,632 and 1,536 bytes, which is exactly 34 and 32 times 48. That fits the 48 bytes per tombstone found earlier; they come from the durable deletes of the integration tests and the demo run in between (that origin is inferred, not looked up).
- **Record growth under the write runs (derived):** `data_used_bytes` grew by 9,682,448 per node over the two write runs, +96.8 bytes per active user, so the mean active record went from 2,427.9 to about 2,524.7 bytes, which corresponds to about 18.9 views per active user (at 15.1 bytes per view). It is below the 20-view figure of about 2,541 because the `add_view` run made about 14.7 events per active user on average, so some users were still short of 20 views. The `stats` call was NOT repeated between the two write runs, so unlike the 10,000-user calibration this run does not isolate "`set_pref` does not change the record size"; that was shown there (identical `data_used_bytes` before and after 574,892 writes).
- **Harmless counting detail:** in the no-tags read `profile_total` shows count 1,880,937 and ok 1,880,936 with 0 errors in every class. A call that straddles the reset at the end of the warmup is the likely cause (the histogram and the counters are reset at slightly different moments); the error rate and the verdict are not affected. Inference, not verified.
- **What these runs do NOT show:** the customer's peak is a MIX (10K reads/s, 15K view writes/s, about 1K preference updates/s at the same time, p99 under 3 ms), at 10M users with 1M active daily. Each run here is one operation, closed loop, on 100K active users. The p99 of each single operation is well below 3 ms (read with tags 1.6 ms), which is consistent with the target but does not demonstrate it at peak.

## Review of the 15 result files (copied back from the client machine)

All files are in `results/` with `results/README.md` (which binary wrote which file, the scale, and the known defects). Reviewed programmatically and by reading:

- **No address-like string in any file** (IPv4, host:port, host names, user names were searched for). The effective policies are numbers and flags only; the configuration is the redacted line.
- **All 10 bench files PASS with 0 errors** and agree with the console output seen before (calls, ok/s, percentiles, CPU).
- **Internal consistency (observed):** percentiles are ordered in every operation of every file; the step counts of each read differ by at most the concurrency (16 calls in flight at the window edges); in the files with complete interval series the time-weighted interval rate equals the total throughput to within 1 call per second; `ok + errors = calls` everywhere except the one call already described.
- **Plan section 11 is satisfied:** each result has run info (op, concurrency, duration, warmup, start and end UTC, git commit, Go version, GOMAXPROCS), dataset flags, the effective client policies, the redacted configuration, throughput with errors by class, latency per recorded name (p50, p90, p99, p99.9, max), client CPU, the interval series, and no addresses.
- **Effective client defaults seen in the files (observed, not tuned in phase 1):** read replica policy `SEQUENCE`, AP read mode `ONE`, 2 retries for reads and 0 for writes, `limit_conns_to_queue` true, 256 connections queue, 64 minimum connections per node, read and batch total timeout 100 ms, write total timeout 200 ms, TTL never expire.
- **Defect found: `commit_level` was written as the bare number `0`** (the client prints the numeric constant; 0 is `COMMIT_ALL`). Fixed: `commit_level` is now `COMMIT_ALL` or `COMMIT_MASTER`, with a unit test. The existing files keep `0` (raw data is not edited) and `results/README.md` says so.
- **The older files' interval series are flawed (documented earlier):** 96cf752 and 1aebb04; only totals, percentiles and verdicts are reliable there. The four reference runs of e3776c6 are complete.
- **`results/test`** (an empty file from a copy test) is not part of the results and was not committed.

## Phase 2, task 1: open-loop (fixed-rate) mixed run: design and what is NOT verified

Nothing in this entry has run on the cluster yet. It is covered by unit tests (also with `-race`, repeated 6 times for the timing-sensitive ones) on the in-memory fake and by one measurement of the load generator itself on the development machine (below).

**What was added.** `bench --op mixed` (three simultaneous streams: read with tags 10,000/s, `add_view` 15,000/s, `set_pref` 1,000/s, each on active users only; `--read-rate`, `--add-view-rate`, `--set-pref-rate`, `--scale`), `bench --op <read|add_view|set_pref> --rate N` (one stream at a fixed rate), `--max-inflight`, `--late-after`. The closed-loop mode and its flags are unchanged. New code: `internal/bench/openloop.go`, `openresult.go`, `hostcpu.go`; `mixed` is a registry entry with `Streams` instead of a `Run` function (a stream is a registered plain operation), so a further mixed workload is another `Register` call.

**Definitions (design decisions, mine):**
- **Schedule.** Slot `i` of a stream with rate `R` is due at `start + i/R`, deterministic and evenly spaced (not Poisson). One dispatcher goroutine per stream; every request runs in its own goroutine, so a slow request never delays the following ones. A late dispatcher issues every slot that is due, each carrying its lateness.
- **Latency is measured from the SCHEDULED start** (`latency_from_scheduled_start_us`), so queueing counts. The service time from the actual start (`service_time_us`) and the issue delay (`issue_delay_us`, actual minus scheduled start: the generator's own lateness) are reported next to it, so a reader can tell the system's latency from the generator's.
- **Window by schedule.** A request belongs to the measured window if its SCHEDULED time is inside it, wherever it completes. The run stops issuing at the end of the window and waits up to 10 s for requests still in flight (`still_in_flight_after_drain`; any left fails the run).
- **Late slot:** issued more than `--late-after` (default 1 ms) after its schedule. **Dropped slot:** not issued because `--max-inflight` requests were already in flight (default AS_CONN_QUEUE_SIZE, 256, over all streams); a dropped slot counts as not served and lowers the achieved rate. Both are counted per stream and in total, and printed every interval.
- **Achieved rate** = successful completions of the window's slots / window length. **The run fails if any stream is below 95% of its target** (`verdict.rate_checks`, `verdict.rate_threshold`) **or more than 1% of all calls fail**; the reason names the stream and, if applicable, the dropped slots. Exactly 95% passes (unit-tested).
- **Result format:** every existing field is unchanged. Added, all optional or additive: `run.mode` (`open_loop`, absent in closed-loop results), `run.nproc` (the value `nproc` prints: `runtime.NumCPU()`; next to the existing `gomaxprocs` and `num_cpu`), `open_loop` (per-stream targets, achieved, issued, dropped, late, errors by class, the three latency distributions, per-stream intervals), `host_cpu`, `verdict.rate_checks` and `verdict.rate_threshold`. `latency_us` keeps its meaning (the decorators' per-step service times). In an open-loop result `run.concurrency` is 0 and the top-level `intervals` add up all streams (total completions per second, the worst stream's p99).
- **`host_cpu`** (cheap, from `/proc`, Linux only, absent on macOS or when unreadable): user, system, idle, iowait, irq, softirq and **steal** percentages of total CPU time over the measured window, context switches and interrupts per second, the load average at the end, the cgroup CPU quota (`/sys/fs/cgroup/cpu.max`) and the CPU model, each kept only if it has a plain format. It is also written by closed-loop runs. It is the instrument for the open question of the reads that slow down over time (CPU steal or throttling would show here) and for the "8 cores or 4 vCPU?" question (`nproc` against `cgroup_cpu_max`).

**Measured on the development machine (a 14-core laptop; NOT the client machine):** with fake requests that only sleep (0.7, 0.35 and 0.4 ms) at the peak rates and at 1.5 x, the generator reached 100.0% of every target with 0 dropped slots; the issue delay was 5 to 9 us at p50, 13 to 22 us at p99 and 125 to 241 us at p99.9, with a maximum of 1.2 to 1.7 ms, and 1 to 14 slots out of about 300,000 per stream were late by more than 1 ms; the latency from the scheduled start exceeded the service time by about 15 to 20 us at p99. So at these rates the generator itself adds about 20 us at p99. **This does not carry over to the client machine:** there the requests burn CPU (about 225 us of client CPU per read with tags, 30 us per `add_view`, 36 us per `set_pref`, measured earlier, so about 2.8 cores at the peak and about 4.2 cores at 1.5 x), the machine has 8 cores, and a busy machine delays the dispatchers. The `issue_delay_us` and `late_slots` of the real run say how much.

**Not verified / limits:**
- The result of a real run on the cluster, including whether the peak mix meets 95% of every rate and what the p99 values are.
- The tool does not judge a latency target (p99 < 3 ms); it judges the rate and the error rate. Compare `open_loop.streams[].latency_from_scheduled_start_us.p99_us` with 3,000 yourself.
- Arrivals are evenly spaced, which is gentler than bursty real traffic; and the in-flight cap is global, not per stream.
- `host_cpu` is the machine's view (the hypervisor's steal appears only if the guest kernel reports it).
- `AddView` timestamps in the mixed run are `time.Now()` and the item IDs are uniform over the catalog, as in the closed-loop `add_view`.

## Mixed open-loop runs on the cluster (observed on cluster, binary b83a141)

Raw output: `docs/mixed-output.txt` (the two result files `results/mixed-20261224T105206Z.json` and `results/mixed-20261224T105334Z.json` are on the client machine and still to be copied back). 1,000,000 users, 100,000 active, 200,000 items, 10 s warmup + 60 s measured, rates held on a fixed schedule, latency measured from the scheduled start.

| | the peak: 10,000 / 15,000 / 1,000 per second | 1.5 x: 15,000 / 22,500 / 1,500 per second |
|---|---|---|
| achieved rate (all three streams) | **100.0%** of target | **100.0%** of target |
| dropped slots / errors / timeouts | 0 / 0 / 0 | 0 / 0 / 0 |
| late slots (issued > 1 ms after the schedule) | 0 of 1.56 M | 202 of 2.34 M (0.009%) |
| read (profile with tags) p50 / p99 / p99.9 / max, us | 1,053 / **1,799** / 2,233 / 4,391 | 1,362 / **3,129** / 4,855 / 15,183 |
| `add_view` p50 / p99 / p99.9 / max, us | 452 / 913 / 1,216 / 2,659 | 502 / 1,215 / 1,718 / 8,879 |
| `set_pref` p50 / p99 / p99.9 / max, us | 483 / 912 / 1,161 / 2,042 | 535 / 1,091 / 1,636 / 7,587 |
| issue delay p99 of the generator, us | 156 to 173 | 216 to 233 |
| client: process CPU / whole machine busy / idle / steal | 32% of 8 cores / about 33% / 66.8% / **0.0%** | 47% / about 48% / 52.3% / **0.0%** |

- **Against the 3 ms target (the question this run was built for):** at the peak the read stream's p99 is 1.80 ms (1.67 times under 3 ms) and its p99.9 2.23 ms; the writes' p99 is 0.91 ms. At 1.5 x the read stream's p99 is **3.13 ms, 4% over 3 ms**, with interval p99 values between 2.85 and 3.92 ms (about half of the 5-second intervals above 3 ms). All of it is service time (service p99 3.10 ms), not the generator (issue delay p99 0.22 ms). The writes stay near 1.2 ms. A read is TWO database calls in sequence: taken one call at a time, even at 1.5 x `user_get` p99 is 0.78 ms and `tags_batch` p99 2.76 ms, both under 3 ms; the whole profile read is 3.09 to 3.13 ms. Which of the two "p99 under 3 ms" means for the customer is a decision, not a measurement.
- **What grows with the load is the tag batch (observed):** from 1.0 x to 1.5 x p99 `user_get` +35% (579 to 780 us), `tags_batch` **+96%** (1,408 to 2,763 us), the whole read +74%, the writes +20 to 33%. Where the tag batch queues (server, network or client connection handling) is NOT determined; the server dashboards for the start and end timestamps in the result files are the next place to look.
- **The load generator is accurate enough (observed):** the achieved rate is 100.0% and the latency from the scheduled start exceeds the service time by about 30 to 50 us at p99 (3% or less). On this machine the issue delay p99 is 156 to 233 us, ten times the 13 to 22 us measured on the development laptop with fake requests, as expected for a busy 8-core machine.
- **One burst of lateness at 1.5 x (observed, cause NOT determined):** 186 of the 202 late slots fall in the single interval between 30 s and 35 s, which also has the highest read p99 of the run (3.92 ms); no errors, no drops. Steal is 0.0%, so it was not the hypervisor taking CPU; candidates not tested: a Go garbage collection or scheduling pause on the client, or a hiccup on the server or the network.
- **The client machine has 8 CPUs, not 4 (observed):** `nproc=8`, `GOMAXPROCS=8`, and no cgroup CPU quota was reported, so it is a plain 8-CPU machine; the plan's "4 vCPU" was wrong. The client is not the limit at either rate (busy 33% and 48%, 0.0% iowait, 0.0% steal).
- **Earlier open question, partly answered:** the read p99 does not decline during the 60 s at the peak (1,753 to 1,859 us in every interval), and steal was 0.0%. That does not support CPU steal as the explanation of the read slowdown seen in the closed-loop runs, but those ran at a higher request rate with the client busier (44 to 56%), so it is not conclusive.
- **Compared with the closed-loop reads at the same scale (observed):** the same read at 10,000/s inside the mixed run has p99 1.80 ms against 1.61 ms for the closed-loop read at 15.8K/s (+12%), `add_view` p99 913 against 758 us (+20%), `set_pref` 912 against 812 us (+12%). The mix costs every stream some latency. Small confounds: the records are bigger now (more views per user after the write runs) and the open-loop latency includes the issue delay.
- **Limits:** one run of 60 s per rate; the 1.5 x read p99 is within the spread of its own intervals of 3 ms, so it needs repeating before it is quoted as "over the target"; 100,000 active users and 200,000 items are not the customer's 1M and 2M, the working set is probably cached; arrivals are evenly spaced; the data set is 1M users, not 10M; no failure injection. The runs do not show where the real limit is: at 1.5 x nothing was dropped and the rates were reached.

## Phase 2, task 2: create_user, delete_user and the full mixed run (built; NOT run on the cluster)

Covered by unit tests on the in-memory fake (also with `-race`, the new ones repeated 4 to 5 times). Nothing was run on the cluster, as instructed.

**What was added.** Bench ops `create_user` and `delete_user` (closed loop with the same runner and the same result format, or open loop with `--rate`); `--create-rate` and `--delete-rate` in the mixed run (optional streams, default 0, so every existing run is reproduced exactly: `StreamSpec.Optional`); `--pool-users`; ID sources, setup and cleanup in `internal/bench/setup.go`.

**Design decisions (mine):**
- **ID ranges.** `create_user` uses `1<<40 + salt*10M + n`, the pool of `delete_user` `1<<41 + salt*10M + n`: above any loaded user, below the reserved range at `1<<62`. The salt is the run's start time in seconds modulo 100,000, so every run has its own slice (a run killed before its cleanup cannot collide with the next run; its leftovers stay in the cluster, they are not cleaned up by later runs).
- **Standard size.** Both use `synth.Prefs(id)`: the same generator, hence the same 2,240 bytes per user as the loaded ones, no views.
- **`delete_user` setup** creates the pool through the plain store (not the timing decorators) BEFORE the measured window, then the run deletes through the store's configured delete (`durable_delete` is in the result's effective policies). Setup runs with up to 64 workers.
- **Pool size.** Closed loop: `--pool-users`, default 200,000 (create_user stops there, delete_user creates that many; the cap bounds how much data a run can add). Open loop: sized from the schedule, rate x (warmup + duration) x 1.25 + 1,000, because the number of requests is known. `--pool-users` is limited to 5,000,000.
- **Pool used up.** In a closed loop the operation returns `ErrExhausted`, which is not counted as a failed call: the run ends early, the measured window is the time actually measured, the result carries `run.ended_early` and a note. If it happens during the warmup the run fails with an explicit message. In an open loop it counts as a failed call (and fails the run), because there the pool is sized to be sufficient.
- **Cleanup** runs after every run and also when the run fails after the setup (unit-tested): the users `create_user` created, and the pool users `delete_user` did not take. The deletes are durable, so every run leaves tombstones (48 bytes each) until the server expires them. The cleanup is reported in the result's `notes` (and prints `cleanup: ...`).
- **Result format:** unchanged except one additive optional field, `run.ended_early`. The create and delete streams appear in `open_loop.streams` like the other three.

**A bug in my runner found by the new tests (fixed):** with `--warmup 0s` the workers (closed loop) and the dispatchers (open loop) started BEFORE the recorder was reset for the measured window, so the first calls were recorded and then wiped: 16 of 400 deletes were missing from the counts in the unit test. With a warmup this is the intended behaviour (the warmup is dropped), but with no warmup it silently lost the first calls. Fixed: the workers wait at a gate until the measurement has begun.

**Not verified / limits:** the real cost of `create_user` and `delete_user` on the cluster (CreateOnly writes of 2.2 KB; durable deletes) and how they interact with the other streams; whether 300,000 to 400,000 extra users fit in the namespace (the free space has not been checked); the setup time for 400,000 users; the evenly spaced arrivals are not the customer's bursts; the leftover tombstones.

## create_user, delete_user and the full mixed runs on the cluster (observed on cluster, binary d1a7d77)

Raw output: `docs/create-delete-mixed-output.txt`; the six result files `create_user-20261224T112800Z`, `delete_user-20261224T112814Z`, `mixed-20261224T112915Z`, `mixed-20261224T113428Z` (and the two earlier `mixed-...` files of b83a141) are in `results/` and were reviewed: no address-like string, all verdicts PASS, the stream calls add up to the throughput, every stream has complete intervals, `commit_level` is now named (`COMMIT_ALL`), `nproc=8`, `host_cpu` present with steal 0.00% in all six, CPU model Intel Xeon Platinum 8488C, no cgroup quota.

**The new ops, closed loop (concurrency 8, 10 s measured; observed):**

| | ok/s | p50 | p90 | p99 | p99.9 | max | client CPU |
|---|---|---|---|---|---|---|---|
| `create_user` | 18,049 | 395 us | 604 | 828 | 1,004 | 1,312 | 14% |
| `delete_user` (durable) | 19,224 | 389 us | 621 | 843 | 1,028 | 3,631 | 7% |

Both run at about the cost of an `add_view` or `set_pref` (p50 around 0.4 ms) and 0 errors; at concurrency 8 these are about 360 and 380 times the burst of 50 per second, so a burst of 50 is far from a limit (the rates follow the concurrency, they are not capacity). Neither pool ran out (215,736 of 300,000 created including the warmup; 232,710 of 400,000 deleted). The setup of 400,000 users took 3.7 s (109,000 users per second with 64 workers). The cleanups worked: the users set is back at exactly 1,000,000 objects.

**Mixed run with 50 per second creates and deletes (observed):** all five streams reached 100.0% of target, 0 dropped, 0 late, 0 errors. The read stream p99 is 1,757 us (1,799 without the new streams), `add_view` 868 us (913), `set_pref` 883 us (912); `create_user` p99 1,005 us and `delete_user` 911 us. At this rate the two new streams do not measurably change the others (the differences are within the run-to-run spread seen before).

**Mixed 1.5 x (75 per second each, observed):** all five streams 100.0% of target, 0 dropped, 0 errors, 12 late slots of 2.35 M. The read stream p99 is **3,475 us** against 3,129 us in the earlier 1.5 x run WITHOUT creates and deletes (p50 unchanged at 1,360 us; p99.9 5,731 against 4,855 us); in this run EVERY one of the 12 measured 5-second intervals has a read p99 above 3 ms (3,077 to 5,191 us, median 3,351) against 7 of 12 before (median 3,075). The tag batch p99 is 3,109 us (2,763 before), `user_get` 752 us (780), the writes unchanged (`add_view` 1,200 us against 1,215, `set_pref` 1,083 against 1,091). So at 1.5 x the profile read is over the 3 ms target in both runs (3.13 and 3.48 ms) and the tag call alone is over it in the second. **Why the second run is worse is NOT determined.** Candidates, none tested: ordinary run-to-run variation (single 60 s runs); the 150 extra write operations per second (0.4% of the load; at 1 x they made no difference); the state of the server after 600,000 deletes and 600,000 creates a few minutes earlier (the namespace's background work on the devices, and 600,000 tombstones in the users set); more views per user than before. The cheapest discriminator: repeat the 1.5 x run WITHOUT `--create-rate` and `--delete-rate` now; if it also shows about 3.4 ms the cause is the state of the cluster, not the new streams.

**Tombstones are exactly one per durable delete (observed, verifies an earlier inference):** the users set had 34 tombstones; 215,736 (cleanup of `create_user`) + 232,710 (the `delete_user` run) + 167,290 (its cleanup) = 615,736 deletes gave 615,770; the two mixed runs added 8,875 + 12,813 = 21,688 deletes and the count rose to 637,458, to the unit. They were still all there when `stats` ran about 6 minutes after the first deletes. A tombstone takes 48 bytes in `data_used_bytes` (now confirmed with a count of 637,458: 30.6 MB per node). With the assumed 100,000 deletes a day that is 4.8 MB a day IF tombstones are never removed; **when or whether the server removes them was not checked** (the setting that governs it was not read). Run `recsvc stats` again tomorrow and see if the tombstone count has fallen.
- The raw `bytes/record` of `stats` was misleading with tombstones present (2,299.5 against the true 2,268.9 bytes per record, which is unchanged from before the runs). `stats` and `load` now print both figures.
- Closing the loop on the data: the create and delete runs left the records themselves as they were (net 2,268.9 bytes per user before and after) and `verify` passed on 5,000 users after everything.

**Limits:** single runs; the closed-loop figures are at concurrency 8 on the client and say nothing about capacity; the burst is modelled as an evenly spaced 50 per second for 60 s, not as a burst after quiet time; the runs happened while 600,000 tombstones and background work were present, which the earlier mixed runs did not have.

- **Process mistake, corrected:** the commit "Commit the six result files ..." (1595c6d) also DELETED `results/README.md`. The results folder copied back from the client machine had replaced the whole local folder (which also lost the README and the empty `results/test`), and I ran `git add results/README.md` without checking that the file existed, which staged its deletion. Found by the next step failing on the missing file; restored from the commit before and extended in the next commit. To avoid it, copy only the JSON files into the folder instead of replacing the folder.

## Third 1.5 x mixed run, without the create and delete streams (observed on cluster, binary d1a7d77)

Raw output: `docs/mixed-1.5x-rerun-output.txt` (the result file `mixed-20261224T114406Z.json` was not yet copied back). It answers the question left open by the previous entry: is the worse read p99 of the 1.5 x run with creates and deletes caused by those streams?

| 1.5 x run (all 100% of target, 0 errors) | read p99 (from the scheduled start) | median of the 12 interval p99 | intervals over 3 ms | `tags_batch` p99 | `user_get` p99 |
|---|---|---|---|---|---|
| A: 10:53, no create/delete | 3,129 us | 3,075 | 7 of 12 | 2,763 | 780 |
| B: 11:34, WITH 75/s create + delete | 3,475 us | 3,351 | 12 of 12 | 3,109 | 752 |
| C: 11:44, no create/delete (this run) | 3,331 us | 3,213 (3,191 without its stall interval) | 11 of 12 | 2,965 | 730 |

- **The create and delete streams are not what makes the read slower (observed, n = 1 each):** C, which has no such streams, is much closer to B (read p99 +4% from C to B) than to A (+6.5% from A to C), and the writes' p99 is the same in all three (`add_view` 1.19 to 1.22 ms, `set_pref` 1.07 to 1.09 ms). The difference between B and C is within what separate runs differ by.
- **The read p99 at 1.5 x is 3.1 to 3.5 ms in three runs (observed):** over the 3 ms target every time, by 4% to 16%; the tag batch alone is 2.8 to 3.1 ms. The whole profile read has no margin at 1.5 x (at 1 x it has 1.67 times: 1.76 to 1.80 ms). The small rise from A to C (+6.5%) could be the state of the cluster after 600,000 creates and deletes, or noise: not separable with one run each.
- **A stall, all streams at once, at 1.5 x only (observed, cause NOT determined):** in the interval from 20 s to 25 s of run time (11:44:26Z to 11:44:31Z) the read p99 is 12.4 ms, 99 slots were DROPPED (34 read, 62 `add_view`, 3 `set_pref`) because 256 requests were in flight at once, and 36 slots were late. 256 requests in flight at about 39,000 requests per second means about 6.6 ms in which almost nothing completed; the largest latency of the run is 21.4 ms. It is the third such event at 1.5 x (run A: a burst of 186 late slots at 30 to 35 s, p99 3.9 ms; run B: 4 late slots and a p99 of 5.2 ms at 20 to 25 s) and none occurred in either run at the peak. Steal is 0.0% and the client is 54% idle, so it is not CPU starvation of the machine. The generator was late for only 36 slots, which is little for a client-wide freeze of 20 ms; the slots hit add up to about 3.5 ms of schedule while one request waited 21 ms; read together this leans towards requests not completing (server or network) rather than the generator not running, but that is an inference, not a measurement. The tool cannot tell, because it records no Go garbage-collection or scheduler statistics.
- **The 95% rule did not fire:** the 99 dropped slots are 0.004% of the 2.34 million; the verdict PASSes. Dropped slots are in the result (`open_loop.streams[].dropped_slots`) but are not a failure criterion; a stricter rule (for example failing on any dropped slot) would have failed this run.
- **For the server dashboards:** the stall is at 11:44:26Z to 11:44:31Z (the run started 11:44:06Z, the measured window is 11:44:16Z to 11:45:16Z).

## Saturation flag, the 1.5 x table, the 10M session (by instruction)

- **`saturated`:** a run with any dropped slot now has `open_loop.saturated: true` (and `saturated: true` on each stream that dropped slots), the note `WARNING: SATURATED: ...` in its `notes`, and the same line on the console before the verdict. The pass/fail rule is unchanged: a unit test builds the same run with and without dropped slots and compares the verdicts. A run without dropped slots has `saturated: false` in the JSON. Closed-loop results have no `open_loop` section and no flag.
- **Not added, by decision:** Go garbage-collection and scheduler statistics. The cause of the stalls at 1.5 x stays undetermined; the dashboards of the server for the intervals in `docs/mixed-1.5x-runs.md` are the remaining source.
- **Single table:** `docs/mixed-1.5x-runs.md` (three runs A, B, C, with the data set, the UTC run and window times, the streams, the latencies, the late and dropped slots and the stall intervals). Run C's figures come from the console output because its result file was not yet copied back.
- **10M session:** `docs/runbook.md` section 8. The sizes there (about 23 GB per node, about 2,260 bytes per user on average) are arithmetic from the measured per-record sizes, not measurements; the cost per view grows a little with the item count (5-byte item IDs).

## The 10,000,000-user session (observed on cluster, binary 777dd5d, 2026-12-25)

Reconstructed output: `docs/10m-session-output.txt`. **The capture was out of order and the 1.5 x mixed run is missing** (see the end of this entry). The result files of the session were not yet in `results/`.

**Tombstones are NOT removed within about a day (observed):** 637,458 per node at the start of the session, the same number as 21.6 hours earlier. The server setting that governs their removal was not read. At the assumed 100,000 deletes a day that means 4.8 MB a day of tombstones accumulating unless the server removes them later.

**The load (observed):** 10,000,000 users and 2,000,000 items in 2 min 12 s, 90,758 writes/s, **0 errors**, 12,492,732 views (12.49 per active user). On each node 10,000,000 and 2,000,000 objects (the sum over the nodes is twice the records written, as before), no tombstones (the truncate removed the old ones). **Bytes per record: users 2,259.6 on average (predicted 2,260), items 176.0**; the 1,000,000 active users average 2,435.9 bytes (predicted 2,435), the others exactly 2,240. Per node 22.60 GB for the users plus 0.35 GB for the items, **22.95 GB** (predicted about 23.0). `verify`: 0 violations.

**Closed loop (concurrency 16) at 10M against 1M, same operations (observed):**

| | ok/s 10M (1M) | p50 us | p99 us | p99.9 us |
|---|---|---|---|---|
| read, with tags | 14,872 (15,830, -6%) | 1,048 (982, +7%) | 1,673 (1,610, +4%) | 1,999 (1,887) |
| read, no tags | 54,172 (62,698, -14%) | 269 (229, +17%) | 601 (580, +4%) | 820 (806) |
| `add_view` | 36,832 (42,023, -12%) | 407 (355, +15%) | 859 (758, +13%) | 1,165 (971) |
| `set_pref` | 34,930 (38,318, -9%) | 431 (391, +10%) | 882 (812, +9%) | 1,112 (1,021) |
| `create_user` (c8) | 17,681 (18,049) | 399 (395) | 879 (828) | 1,068 (1,004) |
| `delete_user` (c8) | 19,506 (19,224) | 380 (389) | 857 (843) | 1,042 (1,028) |

Ten times the data costs little: the p99 grows 4% to 13%, the throughput (which follows the concurrency) falls 6% to 14%; inside the tag read the tag batch hardly changes (p99 1,281 against 1,272) and the user get p50 rises 23% (294 against 239). 0 errors in all six. The read still slides over the run, as before (no-tags: 59,957 in the warmup, 55,454 in the first measured interval, 52,393 in the last, p99 536 to 624 us), and the tag read drops from 16,171 to a steady 14.8 to 15.0 thousand; `add_view` now RAMPS UP over the run (34,788 to 37,944). Causes not determined.

**Tombstones again exactly one per durable delete (observed):** 211,721 (cleanup of `create_user`) + 400,000 (`delete_user` run and its cleanup) = 611,721, the observed count. Net of tombstones the users average 2,261.2 bytes after the write runs (2,259.6 after the load): the records themselves grew by 16 bytes per active user (about 1.1 more views each).

**Mixed 1 x with 50/s creates and deletes at 10M (observed):** all five streams 100.0% of target, 0 dropped, 0 errors, 49 late slots. **The read stream p99 is 1,758 us, the same as at 1M (1,757)**; p50 1,005, p99.9 2,243; the tag batch p99 1,308 us and the user get 636 us. `add_view` p99 955 us (868 at 1M, +10%), `set_pref` 978 (883, +11%), `create_user` 1,037, `delete_user` 914. So at the customer's data set size the peak mix meets p99 < 3 ms with a margin of 1.7 times for the read, which is the whole profile (two calls), and under 1.1 ms for every write. Client 29% busy, 68.8% idle, steal 0.0%. 48 of the 49 late slots are `add_view` slots in the FIRST 5 seconds of the measured window and none later: a start-of-window effect or a coincidence, not determined.

**The 1.5 x mixed run is missing (NOT known whether it ran):** the capture shows its header and "setup: creating 7563 users for delete_user" and nothing after, and ends with a ^C. If it was interrupted, the process was killed without its cleanup: the 7,563 pool users (and any created users) would still be in the cluster. Check: `recsvc stats` must show exactly 10,000,000 users objects (more means leftover users); and whether a `mixed-20261225T0919...` file exists on the client.

**Limits:** single runs; the data may be largely cached (1M active users are about 2.4 GB, the 2M items 0.35 GB); evenly spaced arrivals; the 1.5 x result at 10M does not exist yet.

## 10M session, completed: the 1.5 x runs at 10,000,000 users (observed on cluster, binary 777dd5d)

Table: `docs/mixed-1.5x-runs.md` (second table); the second run's console output: `docs/10m-mixed-1.5x-rerun-output.txt`; its result file is not yet in `results/`. The nine other result files of 2026-12-25 and run C of 1M were copied back and reviewed: no address-like string, all PASS, `steal` 0.0% everywhere, and the load file agrees with the console (users_ok 10,000,000, 12,492,732 views, 2,259.585 bytes per record).

- **Resolution of the "missing" run:** the first 1.5 x run at 10M DID complete (`mixed-20261225T091848Z.json`, 09:18:49Z to 09:19:59Z); the capture of it was lost in a garbled `screen` display, and the `^C` that followed did not interrupt it. The user then ran it a second time (10:31:12Z). `stats` at the end shows exactly 10,000,000 users objects and 646,222 tombstones per node, and that count is exactly the number of durable deletes since the load (611,721 + 8,875 + 12,813 + 12,813): no users were left behind. The earlier worry about orphaned users from an interrupted run is therefore unfounded; a Ctrl-C handler for `bench` was offered and not decided.
- **At the customer's data size the 1.5 x read p99 is 2,671 us (R1) and 2,909 us (R2): under 3 ms both times, by 12% and 3%** (observed). At 1M users the three runs gave 3,129, 3,475 and 3,331 us. The whole profile read is two calls: `tags_batch` p99 2,231 and 2,495 us, `user_get` 830 and 847 us. The writes are 1.1 to 1.3 ms at p99. 0 errors, 0 dropped slots, 100.0% of every rate in both. The reason the larger data set is faster at the same rates is NOT determined (a possibility not tested: the same request rates spread over ten times as many users and items).
- **The two 10M runs are 9% apart** (2,671 against 2,909 us) and R2's interval p99 rises during the run (first six intervals median 2,845, last six 3,056), where R1 stays between 2,437 and 2,909. A margin of 3% is within what two runs differ by; the result is "at or just under the target", not "comfortably under".
- **Late slots cluster after the warmup (observed in the runs whose interval lines I saw, cause NOT determined):** the 10M peak run had 48 late `add_view` slots in the first 5 seconds of the measured window and none later; R2 had 31 of its 35 in the first 10 seconds. Not seen at 1M. It may be an effect of the tool's switch from warmup to measurement; the numbers are tiny (49, 280 and 35 of 1.6 to 2.3 million slots).
- **Retention INFO at last non-zero (observed):** `verify` found one of 5,000 sampled users holding a stored view of 168 h 12 min, 12 minutes past 7 days; expected (retention is enforced on write and read, and this user was not written to since the load an hour and a half earlier); `GetUser` filters it.
- **Size after all the write runs (observed):** users 2,265.05 bytes on average net of tombstones, the active users about 2,490 bytes (about 16 views each; 2,435.9 right after the load).
- **Tombstones, the question left open:** the load's truncate cleared them, so the day-long question of whether the server removes them cannot be read from this session; the first tombstones of today were created at 09:17:08Z. Run `recsvc stats` again tomorrow after 09:20Z: if 646,222 (or more) are still there, they were not removed within 24 hours.

## Delivering the binary: the identifier check and the decision (2026-12-26)

**Request:** commit the last binary so the recipient does not have to recompile, update the docs, and first check that no IP address, host name, machine id or personal identification is in the source. This reverses the earlier rule "do not commit binaries; `dist/` stays untracked", at the user's explicit request; `dist/` itself stays untracked (build output), the delivered copy lives in `release/`.

**The check (`scripts/check-identifiers.sh`, committed; reads the identity from `git config`, `$USER` and the host name at run time, so the script contains none of them; prints counts and file names, never the matched text):**

| Look for | Tracked source | The binary |
|---|---|---|
| e-mail addresses, home paths (`/Users`, `/home`), cloud host name fragments, AWS ids, UUIDs, MAC addresses, keys and tokens, IPv6 | none | none (an early ad hoc search for host-name fragments matched only names of standard-library functions and a time format string, not anything of ours) |
| the login name of the development machine, its host name, the e-mail local part and domain | none | none |
| public IPv4 addresses | none: the only IPv4-shaped values are the server version `8.2.1.0` and four FAKE private addresses used as inputs of unit tests that prove redaction (reported as WARN) | none: 12 distinct IPv4-shaped strings, all standard-library constants (OIDs, the loopback address) |
| host:port and credential-like text | placeholders (`host1.example:3000`, `seed-a:3000`) and one fake password in a config test (WARN) | none |
| **the git author name, which is also the GitHub handle in the module path `github.com/<handle>/aerospike`** | **93 lines: `go.mod` (1) and the import paths of 42 Go files (92)** | **440 occurrences** (the module path is in every symbol name and in the build info) |
| embedded build info | | `vcs.revision`, `vcs.time`, `vcs.modified=false`; built with `-trimpath`, so no build-machine paths |

- **Finding and decision:** the handle is the one personal identifier in the source and the binary. The user chose to commit **the tested binary as it is** (checksum `422c22a5953c7e8c...`, built from commit `777dd5d`, identical to the file run on the cluster; `git diff 777dd5d HEAD` is empty for `cmd`, `internal`, `go.mod`, `go.sum`, `Makefile`) rather than rename the module (`example.com/recsvc`: 1 line of `go.mod` and 92 import lines) and rebuild. The check therefore runs with `--accept-module-handle`, which reports the handle as WARN, "accepted by decision"; without that option it FAILs.
- **Not covered by the check, still true:** the git history carries two author identities (name and e-mail, 55 commits plus later ones): the commits of the development machine and one made on the client machine. Delivering the repository delivers the history; delivering only `release/` does not.
- **Cost of a binary in git:** 12.5 MB in the history for good; the earlier push over HTTPS failed with HTTP 400 at 5.7 MB until `http.postBuffer` was raised or SSH used.
- **Process bug found while writing the check script (fixed):** the first version reported a public IPv4 address that did not exist (the match output carried line-number prefixes, which broke the range test), listed the handle twice, and applied a case flag to the wrong command. Each run's output is checked against a direct `git grep` before it is believed.
