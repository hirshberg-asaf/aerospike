# Implementation plan: Aerospike recommendation prototype (phase 1)

Audience: Claude Code / Agent. Read this whole document before writing any code.

## 0. Ground rules for the agent

1. **Verify, don't trust.** Every Aerospike API name, policy, flag and server behavior in this plan was written from memory. Check each one against the official docs (aerospike.com/docs and the Go client package docs) before relying on it. If the docs contradict this plan, follow the docs and add an entry to `docs/ai-use-log.md` (what the plan said, what the docs say, how you verified it). These entries are a required deliverable of the interview exercise.
2. **No secrets or addresses.** You will never be given real hostnames, IPs, keys or credentials. Code reads them from environment variables only. Never log, print, commit or write them into result files. Only `config/example.env` (with placeholders) is committed. `.env` is git-ignored.
3. **Keep it simple.** Standard library first. No web framework, no HTTP server, no config framework, no ORM, no caching layer, no Prometheus in this phase.
4. **Scope.** Implement only what is under "Now" in section 13. Do not build anything listed under "Later".
5. **Commit after each step** in section 9, with a clear message.

## 1. Context

A recommendation service gets a user ID and must return, in one fast read path:
- the user's recent views (last 20 distinct items, newest first, none older than 7 days),
- the user's current preferences,
- the tags of those viewed items.

Customer requirements (from discovery):

| Area | Requirement |
|---|---|
| Test dataset | 10M user profiles, 1M active daily, 2M catalog items with ~10 tags each |
| Peak load | 10K profile reads/s, 15K view writes/s, ~1K preference updates/s |
| Latency | database p99 < 3 ms at peak, measured at the client |
| Preferences | owned by a separate service; must never be lost or overwritten by view writes |
| Deletes | once a user is deleted, their data must never reappear |
| Tags | ~1% of items change per day; up to 1 hour of staleness is acceptable |
| Size | ~2.5 KB per user (views + preferences) |

Target environment: 2-node Aerospike Enterprise 8.2 cluster (AP mode, replication factor 2, namespace `ecom03`), one x86-64 client machine (4 vCPU). Client and servers are in the same AWS AZ. All measured runs happen on the client machine.

## 2. Decisions already made (do not revisit)

- **Language: Go.** Reasons: a single static binary that cross-compiles from a Mac to the x86-64 client without installing a runtime there, and enough client throughput that the client is unlikely to be the bottleneck on 4 vCPUs at ~10K ops/s. Go client: `github.com/aerospike/aerospike-client-go/v8` (confirm the current major version and its minimum Go version in the client's `go.mod`).
- **Model A** (one record per user, one record per item):
  - Namespace `ecom03`, set `users`, key = `int64` user ID.
  - Namespace `ecom03`, set `items`, key = `int64` item ID.
  - Do not set `SendKey` (the key digest is enough).
- **Tags are not copied into user records.** The read path is: one `Get` on the user record, then one `BatchGet` on the item records of the returned views.
- **Retention** is enforced on write (trim) and on read (filter), never with a record TTL on users.
- **Alternatives are for the later phase**: tag cache in the app, tags copied into view entries.

## 3. Data model specification

### 3.1 Records and bins

| Set | Key | Bin | Type | Notes |
|---|---|---|---|---|
| `users` | user ID (int64) | `prefs` | Map (string keys) | ~1.5 KB synthetic preferences. Written only by `SetPreferences` / `CreateUser`. |
| `users` | user ID (int64) | `views` | Ordered Map: `item_id (int) -> timestamp (unix ms, int)` | Created by the first `AddView` with `KEY_VALUE_ORDERED`. At most 20 entries after any write. |
| `items` | item ID (int64) | `tags` | List of strings (~10, e.g. `cat:audio`, `brand:sony`, `price:100-200`) | Catalog data. Never touched by user operations. |

The user record has no TTL (set it explicitly to "never expire"; see section 15).

### 3.2 Operations

| Operation | Aerospike mechanism | Behavior |
|---|---|---|
| `CreateUser(id, prefs)` | `Put` of bin `prefs` only, record-exists action `CREATE_ONLY` | Fails with `ErrUserExists` if present. |
| `AddView(id, item, ts)` | one `Operate` with record-exists action `UPDATE_ONLY` and these ops, in order: (1) map put `item -> ts` with a `KEY_VALUE_ORDERED` map policy, (2) remove by value range everything older than `now - 7d`, (3) trim to the newest 20 | Atomic on the record. Dedup is automatic (same key overwrites the timestamp). Fails with `ErrUserNotFound` if the user does not exist, so a late event can never recreate a deleted user. Never touches `prefs`. |
| `SetPreferences(id, prefs)` | `Put` of bin `prefs` only, record-exists action `UPDATE_ONLY` | Replaces the whole `prefs` map. Must not touch `views`. |
| `GetUser(id)` | `Get` of bins `prefs`, `views` | Client-side: drop views older than 7 days, sort by timestamp descending, keep 20. `ErrUserNotFound` if absent. |
| `GetTags(itemIDs)` | one `BatchGet` on `items` for bin `tags` | Missing items yield empty tags, not an error. |
| `PutItemTags(id, tags)` | `Put` of bin `tags` | Used by the loader and the demo (the catalog service's role). |
| `DeleteUser(id)` | `Delete` with `DurableDelete = true` (configurable) | Idempotent: deleting a missing user is not an error. |

Trim-to-20 idea to try first: a remove-by-rank-range with the `INVERTED` return-type flag that keeps only ranks -20..-1 (highest timestamps). **Edge cases must be tested** (section 9, step 3): empty map, fewer than 20 entries, exactly 20, more than 20, out-of-range negative rank. If the server errors on a range larger than the map, find a variant that works (check the docs for no-fail style flags, relative-rank operations) and as a last resort use a size check plus a conditional second operation, and record the cost in the log.

Known and accepted limitation for phase 1: an out-of-order event with an older timestamp overwrites a newer timestamp for the same item (last write wins). Document it in `docs/model.md`; do not solve it now.

## 4. Project structure

```
.
├── go.mod, go.sum
├── Makefile
├── README.md
├── .gitignore                  # .env, bin/, *.test
├── config/
│   └── example.env             # placeholders only
├── cmd/recsvc/
│   └── main.go                 # subcommand dispatch (stdlib flag)
├── internal/
│   ├── config/config.go        # env parsing + validation
│   ├── model/model.go          # constants (sets, bins, limits), types, errors
│   ├── store/
│   │   ├── store.go            # interfaces: ProfileStore, TagStore
│   │   ├── aerospike.go        # Aerospike implementation
│   │   ├── client.go           # client creation + policies
│   │   ├── memory.go           # in-memory fake for unit tests
│   │   └── aerospike_integration_test.go   # build tag: integration
│   ├── service/service.go      # ProfileService.GetProfile (user get + tag batch)
│   ├── synth/synth.go          # deterministic synthetic prefs, tags, views
│   ├── metrics/
│   │   ├── recorder.go         # HdrHistogram per op name, counters, snapshots
│   │   └── instrumented.go     # decorators that time store/service calls
│   ├── loader/loader.go        # parallel bulk load
│   └── bench/
│       ├── runner.go           # closed-loop single-op runner
│       ├── ops.go              # op registry (read, add_view, set_pref)
│       └── result.go           # result JSON structure + writer
├── docs/
│   ├── model.md                # bins, operations, limitations
│   ├── ai-use-log.md           # corrections log (required deliverable)
│   └── setup-log.md            # stub: server-side config changes, filled in later
└── results/                    # raw result JSON, committed (no addresses inside)
```

## 5. Components

**`config`**: reads environment variables only (see section 7). Validates. Provides a `Redacted()` string for logging that never contains seed addresses or credentials (log only "N seed hosts configured").

**`model`**: constants `SetUsers`, `SetItems`, `BinPrefs`, `BinViews`, `BinTags`, `MaxViews = 20`, `MaxViewAge = 7 * 24h`; types `Prefs` (`map[string]any`), `View{ItemID, TS, Tags}`, `UserRecord`, `Profile`; errors `ErrUserNotFound`, `ErrUserExists`.

**`store` interfaces** (no `context.Context`: the Aerospike Go client uses policy timeouts, do not fake cancellation):

```go
type ProfileStore interface {
    CreateUser(userID int64, prefs Prefs) error
    AddView(userID, itemID int64, ts time.Time) error
    SetPreferences(userID int64, prefs Prefs) error
    GetUser(userID int64) (*UserRecord, error)   // prefs + filtered, sorted, <=20 views
    DeleteUser(userID int64) error
}
type TagStore interface {
    PutItemTags(itemID int64, tags []string) error
    GetTags(itemIDs []int64) (map[int64][]string, error)
}
```

The Aerospike implementation takes a `Clock` (interface with `Now()`) so tests control time. All policy construction lives in `client.go`; nowhere else.

**`service`**: `ProfileService{users ProfileStore, tags TagStore}` with `GetProfile(userID int64, withTags bool) (*Profile, error)`. Step 1 `GetUser`; step 2 collect the view item IDs and call `GetTags` once; merge. With `withTags=false` it skips step 2 (used to separate the cost of the two steps).

**`synth`**: deterministic from IDs, no global RNG state.
- Prefs: a map with enough fields to serialize to roughly 1.5 KB (e.g. ~12 categorical string preferences, a list of ~20 brand affinities, ~30 category weights). The agent must estimate the size and then calibrate it against server stats after a load (section 12).
- Tags: ~10 short strings per item from a small vocabulary.
- Views for active users: 5 to 20 distinct random items with timestamps uniformly within the last 7 days.

**`metrics`**: see section 11.

**`loader`**: worker pool (default 64 workers). Users `0..N-1`; the first `active-fraction * N` users are "active" and get views. Items `0..M-1` get tags. Flags: `--users`, `--items`, `--active-fraction` (default 0.1), `--workers`, `--truncate` (truncate both sets first via the client's truncate call; verify the API). Writes active users with one `Operate` that puts `prefs` and map-puts all views with the ordered map policy (so the map is created `KEY_VALUE_ORDERED`). Prints progress every 5 s and a final rate. Writes `results/load-<utc-timestamp>.json` with counts, duration and rate.

**`bench`**: closed-loop, single-operation runner (section 11).

**`cmd/recsvc` subcommands**:

| Command | Purpose |
|---|---|
| `check` | Connect, print node count, namespace present, server build version, whether durable delete is accepted. No addresses printed. |
| `demo` | End-to-end functional scenario with PASS/FAIL per step (section 10). Uses a reserved ID range far above any loaded data and cleans up. |
| `load` | Bulk load as above. |
| `bench` | Run one operation type for a fixed duration. |
| `verify` | Sample N users and check invariants: at most 20 views, none older than 7 days, `prefs` present and unchanged in structure. Run it after `add_view` and `set_pref` benchmarks. |
| `inspect --user ID` | Print one record's bins for debugging. |

## 6. Data flow

```
GetProfile(user)
  1. Get(users, user) ──────────────► prefs + views map (<=20 entries)
  2. filter >7d, sort desc, take 20 (client side)
  3. BatchGet(items, [view item IDs]) ► tags per item   (skipped if withTags=false)
  4. merge ──► Profile{prefs, views[{item, ts, tags}]}

AddView(user, item, ts)       one Operate: put, expire >7d, trim to 20      (UPDATE_ONLY)
SetPreferences(user, prefs)   one Put on bin prefs only                      (UPDATE_ONLY)
CreateUser(user, prefs)       one Put on bin prefs                           (CREATE_ONLY)
DeleteUser(user)              durable delete of the whole record
PutItemTags(item, tags)       one Put on the item record
```

## 7. Configuration

Environment variables only (document in `config/example.env`; the user sources the file with `set -a; source .env; set +a`):

| Variable | Default | Meaning |
|---|---|---|
| `AS_SEEDS` | required | Comma-separated `host:port` list |
| `AS_NAMESPACE` | `ecom03` | The namespace provided on the cluster |
| `AS_USERS_SET`, `AS_ITEMS_SET` | `users`, `items` | |
| `AS_AUTH_USER`, `AS_AUTH_PASSWORD` | unset | Only if the cluster has security enabled. Never log. |
| `AS_DURABLE_DELETE` | `true` | Keep `true` (the cluster is Enterprise). Set `false` only to diagnose a problem, and say so in the result file. |
| `AS_READ_TOTAL_TIMEOUT_MS` | `100` | |
| `AS_WRITE_TOTAL_TIMEOUT_MS` | `200` | |
| `AS_CONN_QUEUE_SIZE` | `256` | Must be at least the benchmark concurrency |
| `AS_MIN_CONNS_PER_NODE` | `64` | Pre-warm connections; check the client policy field name |
| `AS_COMMIT_LEVEL` | `all` | `all` or `master`; keep `all` for phase 1 |

Leave replica/read-mode policies at client defaults in phase 1 and print the effective values in the result file so later changes are visible.

## 8. Dependencies

- Go (latest stable locally; the version required by the client's `go.mod` on the client machine if building there).
- `github.com/aerospike/aerospike-client-go/v8`
- `github.com/HdrHistogram/hdrhistogram-go`
- Standard library for everything else (`flag`, `log/slog`, `encoding/json`, `testing`).

Pin versions in `go.mod`.

## 9. Implementation steps (in this order)

1. **Scaffold.** `go mod init`, directories, `.gitignore`, `Makefile` (targets in section 12), `config`, `model`, `example.env`. Checkpoint: `go build ./...` passes.
2. **First deploy.** There is no local Aerospike server: everything that touches the database runs on the client machine against the real cluster. Implement the `check` subcommand and the Makefile targets `build-linux` and `build-integration-test`, then have the user copy the binary to the client machine and run `recsvc check` there. The agent cannot run this step; stop and ask the user for the redacted output. From here on, the agent writes code and unit tests locally, and the user runs the binary and the integration tests on the client machine.
3. **Spike on the risky operations.** A throwaway program (`cmd/spike`, deleted or moved to `docs/` afterwards) that the user cross-compiles and runs on the client machine (the agent has no database to run it against; it prints findings only, never addresses, and the user pastes the output back). It uses a reserved ID range, cleans up after itself, and proves, against the real cluster: ordered map creation via `MapPutOp`; remove-by-value-range with an open lower bound; the trim-to-20 operation for empty / 5 / 20 / 25 entries; `UPDATE_ONLY` on a missing record returns the expected error; `CREATE_ONLY` on an existing record returns the expected error; a `Put` of only `prefs` leaves `views` intact (never use `REPLACE` in user operations). Record every surprise in `docs/ai-use-log.md`. Checkpoint: written conclusions for each operation.
4. **Store layer.** `client.go` (policies), `aerospike.go`, `memory.go`. Map the client's error codes to `ErrUserNotFound` / `ErrUserExists`; do not match on error strings.
5. **Service layer** with `GetProfile`.
6. **Synthetic data.**
7. **Unit tests** against `memory.go` (section 10) and **integration tests** against the real server.
8. **`check`, `demo`, `inspect`, `verify` subcommands.**
9. **Metrics** (`recorder`, `instrumented`) and wire them in via decorators.
10. **Loader.**
11. **Bench runner** with ops `read`, `add_view`, `set_pref`; result JSON.
12. **README, `docs/model.md`, Makefile cross-compile target.** Final pass: acceptance criteria in section 14.

## 10. Testing and validation

**Unit tests** (no server, use `memory.go` and a fake clock): view filtering and sorting; the 7-day cutoff boundary; dedup keeps the latest timestamp; `GetProfile` with missing item records; `withTags=false` skips the batch call; error mapping.

**Integration tests** (build tag `integration`, configured from the same env vars; skip with a clear message if `AS_SEEDS` is unset). Use IDs in a reserved range and clean up after:
- create user, add 25 distinct views: exactly 20 remain, newest kept.
- same item viewed twice: one entry, latest timestamp.
- a view older than 7 days is removed, and `GetUser` never returns it.
- `AddView` and `SetPreferences` interleaved from many goroutines on the same user: no error, prefs equal the last written value, views are consistent (at most 20, no old entries).
- `AddView` for a user that does not exist returns `ErrUserNotFound` and creates no record.
- delete a user, then `AddView`: still no record.
- `GetTags` with a missing item.
- durable delete accepted by the cluster.

The integration tests run on the client machine as a pre-compiled test binary (`make build-integration-test` cross-compiles it with `go test -c -tags integration`), so Go does not need to be installed there. They share the cluster with later benchmark data, so they must use a reserved ID range far above any loaded IDs and delete everything they create.

**`recsvc demo`** replays the same story with printed PASS/FAIL lines and exits non-zero on any failure. It is the evidence artifact for the prototype deliverable.

## 11. Metrics and the benchmark runner

**Recorder.** One HdrHistogram per operation name (range 1 µs to 10 s, 3 significant digits), mutex-protected, plus atomic counters for ok and error counts. Errors are classified: `timeout`, `not_found` (expected in some tests), `other`. Provide `Snapshot(reset bool)` so interval statistics are possible. Per-worker sharded histograms are a later optimization.

**Decorators** in `instrumented.go` time every store call. Recorded names: `user_get`, `tags_batch`, `profile_total`, `add_view`, `set_pref`, `create_user`, `delete_user`. Timing `user_get` and `tags_batch` separately matters: the tag batch read is the main design risk.

**Runner.** Flags: `--op {read,add_view,set_pref}`, `--concurrency` (default 16), `--duration` (default 30s), `--warmup` (default 5s, not recorded), `--users` (total loaded), `--active-users` (reads and writes target IDs `0..active-1`), `--items`, `--tags` (true/false, applies to `read`), `--seed`, `--out`. Each worker loops: pick IDs with its own deterministic RNG, time the call, record the latency if past warmup. Closed loop (one outstanding request per worker). Every 5 s print interval ops/s and interval p99 to stderr.

Note in the README: a closed loop under-reports latency under overload (coordinated omission). An open-loop, fixed-rate mode is a later-phase item.

**Result JSON** (one file per run, `results/<op>-<utc-timestamp>.json`):
- run: op, concurrency, duration, warmup, start and end UTC timestamps (to correlate with the monitoring stack), git commit (injected at build time with `-ldflags`), Go version, `GOMAXPROCS`.
- dataset flags (users, active users, items), effective client policy values (timeouts, connection pool, commit level), a redacted config.
- throughput: total ok ops, errors by class, ops/s.
- latency per recorded name: count, p50, p90, p99, p99.9, max (microseconds).
- client saturation: process CPU time (user + sys, from `getrusage`) divided by wall time and core count. If this is high, the client may be the limit, and the README must say to check it before attributing limits to the servers.
- interval time series (ops/s and p99 per 5 s).
- Never any host addresses or credentials.

Server-side metrics are not collected by the tool in this phase: use the existing monitoring dashboards and the start/end timestamps in the result file.

## 12. Running it

**Makefile targets:** `build`, `build-linux` (cross-compile for linux/amd64 with `CGO_ENABLED=0`; the Go client does not need cgo, verify), `test` (unit tests only), `build-integration-test` (cross-compiles the integration test binary with `go test -c -tags integration`), `build-spike`, `lint` (`go vet`), `clean`.

**Laptop (Mac):** write code, run `make build`, `make lint` and `make test` (unit tests against the in-memory fake). There is no local Aerospike server, so nothing on the laptop touches a database. Run `make build-linux build-integration-test build-spike` to produce the files to copy to the client machine.

**Target (client machine, all measured runs):**
- Option A (preferred): `make build-linux` on the laptop, copy `bin/recsvc-linux-amd64` to the bastion and from the bastion to the client machine (the short host names only resolve on the bastion).
- Option B: `git pull` in the clone on the client machine and `make build`. This needs a Go version at least as new as the client library requires. If the distribution package is too old, use Option A.
- On the client machine: `cp config/example.env .env`, edit `.env` by hand (seed addresses are entered by the user only), `set -a; source .env; set +a`.
- Run the integration test binary first (`./integration.test -test.v`), then: `recsvc check`, then `recsvc demo`, then a small load (`--users 1000000 --items 200000`), then the three bench ops (30 s each, concurrency 16 first). Run long jobs inside `screen`.
- Copy `results/*.json` back through the bastion, commit from the laptop.
- To calibrate record sizes after a load, compare the namespace's data-used bytes and object count from the server tools (manual step, document the commands used). Adjust `synth` so a non-active user is about 1.5 to 1.6 KB and an active user about 2 KB.

## 13. Now versus later

| Implement now | Leave for the full benchmark phase |
|---|---|
| Store API: create, add view, set prefs, get user, delete, item tags | Benchmark modes for `create_user` and `delete_user` (API and demo exist now) |
| `GetProfile` with separate timing of user get and tag batch | Mixed workload with weighted operations |
| Loader (parallel, truncate, active fraction) | Full 10M load tuning and timing study |
| `demo`, `verify`, `check`, `inspect` | Open-loop fixed-rate mode, ramp and peak tests |
| Single-operation closed-loop bench: `read`, `add_view`, `set_pref` | Zipfian or hot-key distributions |
| HdrHistogram recorder, result JSON, interval output, client CPU | Tag cache variant (decorator over `TagStore`) |
| Unit and integration tests, Makefile, README, model doc, AI-use log | Alternative model (tags inside view entries) implementation |
| Cross-compile and deploy instructions | Namespace tuning scripts, server-side metric collection |
| | Result aggregation and charts, Prometheus endpoint, run orchestration |
| | Tag-update background load, aging simulation |

Interfaces (`ProfileStore`, `TagStore`) and the op registry in `bench/ops.go` (`name -> func(worker)`) are the extension points: a cache decorator, an alternative store or a mixed workload must be addable without changing the loader, the runner or the result format.

## 14. Acceptance criteria for phase 1

1. `make build`, `make lint` and `make test` pass locally.
2. Integration tests pass on the client machine against the cluster, including the concurrency test and the "no record created for a missing or deleted user" tests.
3. On the target: `recsvc check` reports at least 2 nodes and the namespace, with no addresses in the output.
4. On the target: `recsvc demo` passes every step with durable deletes enabled.
5. On the target: a 1M-user smoke load completes and prints a rate; the loaded counts match what the server reports.
6. On the target: `bench --op read` (with and without `--tags`), `--op add_view` and `--op set_pref` each produce a result JSON with throughput, p50/p99/p99.9, error counts, per-step timings for `read`, and client CPU, with zero unexpected errors.
7. `recsvc verify` passes after the `add_view` and `set_pref` runs.
8. The repo contains `README.md`, `docs/model.md` and `docs/ai-use-log.md` with real entries (each plan item that turned out wrong or different from the docs). No address, key or credential anywhere in the repo, results or logs.
9. Adding a `TagStore` cache decorator or a second `ProfileStore` implementation requires no change to `loader`, `bench` or `result` code (demonstrated by the in-memory fake already used in tests).

## 15. Things the agent must verify in the docs (likely but unconfirmed)

- Go client v8 module path, minimum Go version, and exact names for: map policy and order constants, `MapPutOp`, remove-by-value-range with nil bounds, remove-by-rank-range and the `INVERTED` return flag, record-exists actions, durable-delete policy field, batch read API and how missing records are returned, truncate API, connection pool and timeout policy fields.
- Behavior of rank operations with out-of-range negative indexes, and whether remove operations accept a no-fail style flag.
- Which error values the client returns for "key not found" and "key exists" (use `errors.Is` or the error's result code, never string matching).
- The exact durable-delete policy field, and that the cluster accepts it (`check` and the integration tests confirm it).
- TTL: a write with the default TTL uses the namespace `default-ttl`; set the user and item TTL explicitly to "never expire" using the client's constant, and check the namespace's TTL-related settings on the target.
- Default client read and write behavior in AP mode with replication factor 2 (replica selection, commit level). Print the effective values in the result file; do not tune them in phase 1.
- That `Put` with the default record-exists action updates only the listed bins (so it does not erase other bins); never use a replace action in user operations.
