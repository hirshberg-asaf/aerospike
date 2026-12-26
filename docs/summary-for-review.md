# Aerospike recommendation prototype: summary of phase 2 (with the phase 1 context)

Written for a reader with no other context (for example another Claude instance asked to review it). Everything here is from the
repository's docs (`docs/ai-use-log.md` is the full log). No hostnames, addresses or credentials appear anywhere in the project; the
rules are in `CLAUDE.md`. All figures are observed on the real cluster unless marked "arithmetic" or "inferred".

## 1. The task and the setting
An interview-style exercise: prototype, benchmark and document an Aerospike design for a recommendation service. For a user ID the read
path must return the user's recent views (last 20 distinct items, newest first, none older than 7 days), the user's preferences, and the
tags of the viewed items.

Customer requirements: 10M user profiles (1M active daily), 2M catalog items with about 10 tags each; peak 10,000 profile reads/s,
15,000 view writes/s, about 1,000 preference updates/s; **database p99 < 3 ms at peak, measured at the client**; preferences are owned by a
separate service and must never be lost or overwritten by view writes; once a user is deleted the data must never reappear; tags may be up
to 1 hour stale; about 2.5 KB per user (views + preferences).

Environment: 2-node Aerospike Enterprise 8.2 (build 8.2.1.0), AP mode, replication factor 2, namespace `ecom03`, device storage. One Linux
client machine in the same AZ, reached through a bastion (nproc is **8**; the plan had said 4 vCPU; Intel Xeon Platinum 8488C; steal was
0.0% in every run). No Aerospike on the development laptop (macOS): everything that touches the database runs on the client machine from a
cross-compiled static Go binary, copied with `scp -J` (the delivered copy is committed in `release/`). Aerospike's documentation site was not reachable from the development sandbox, so
client API facts were checked against the Go client v8.10.0 source and, for server settings, against the cluster's own info output.

## 2. The design (Model A) and the code
- One record per user in set `users` (key int64): bin `prefs` (map, replaced as a whole) and bin `views` (ordered map, KEY_VALUE_ORDERED, item_id -> unix ms, at most 20 entries). One record per item in set `items`: bin `tags` (list of strings). Records never expire (no TTL).
- Operations: `CreateUser` = put prefs only, CREATE_ONLY. `AddView` = ONE `Operate`, UPDATE_ONLY: map put, remove values older than now-7d, trim to the newest 20 (rank-range remove with INVERTED); it can never recreate a deleted user and never touches prefs. `SetPreferences` = put prefs only, UPDATE_ONLY (never a replace action). `GetUser` = Get of both bins, then client-side age filter, sort, cap 20. `GetTags` = one BatchGet. `DeleteUser` = durable delete. Profile read = one Get + one BatchGet.
- Go repo: `cmd/recsvc` (subcommands check, demo, load, bench, verify, inspect, stats, version), `cmd/spike` (throwaway validation program, kept), `internal/{config,model,store,service,synth,metrics,loader,bench}`. `store` has the Aerospike implementation and an in-memory fake with the same semantics (all unit tests run against the fake, also with `-race`). Fresh builds go to `dist/` (untracked); one tested build, `release/recsvc-linux-amd64`, is committed for delivery (added at the end, at the user's request).
- Address safety by construction: the Go client's `Error()` text embeds the node address, so every error is rendered through `SafeError`/`OpError` (result code only). The client also has a second error type for its sentinels (`ErrTimeout` ...) that `errors.As` does not match; found by a unit test and fixed.
- Synthetic data: deterministic prefs where every document packs to exactly the same size, so `set_pref` never changes a record's size.

## 3. Phase 1 recap (what phase 2 builds on)
All 9 acceptance criteria are met (`docs/acceptance.md`): spike proved the map/rank/record-exists operations on the cluster; 11 integration tests and a 13-step demo pass (including a test that races `AddView` against `DeleteUser`: 20 rounds, 0 resurrected records, 85 to 111 calls genuinely in flight at the delete); `check` confirms AP + RF 2; load, verify, inspect, stats work.
- Record sizes (observed): inactive user **2,240 B**, a view entry about **13 B** (15 B with 200K+ items, 5-byte item IDs), user with 20 views about **2.5 KB** (the customer's figure, by a decision to grow the preferences to ~90% of it), item 176 B. The plan's original 1.5/2 KB targets could not both be met because a view costs so little.
- Closed-loop reference runs at 1M users (100K active), concurrency 16: read with tags 15,830/s (p99 1.61 ms; the tag batch p50 716 us vs user get 239 us), read without tags 62,698/s (p99 0.58 ms), `add_view` 42,023/s (p99 0.76 ms), `set_pref` 38,318/s (p99 0.81 ms); 0 errors. Throughput there follows the concurrency (about 16 / latency); these are not capacity limits.

## 4. What phase 2 added
1. **Open-loop (fixed-rate) runner** (`bench --op mixed`, or `--rate N` for one operation, `--scale`, `--max-inflight`, `--late-after`). Slot i of a stream with rate R is due at start + i/R; every request runs in its own goroutine, so a slow call never delays the next. **Latency is measured from the SCHEDULED start** (queueing counts; no coordinated omission); service time and the generator's own lateness are reported next to it. A slot is *late* if issued > 1 ms after its schedule, *dropped* if 256 requests were already in flight. The run fails if any stream achieves < 95% of its target or > 1% of calls fail. Dropped slots set `saturated: true` and print a WARNING but do not change pass/fail (by decision).
2. **Mixed op**: read with tags 10,000/s + `add_view` 15,000/s + `set_pref` 1,000/s (the peak), `--scale 1.5` for 1.5x; optional `--create-rate` and `--delete-rate`.
3. **`create_user` / `delete_user`** ops: fresh IDs in a range between the loaded users and the reserved test range; `delete_user` deletes users created beforehand in a setup phase outside the measured window, with the configured durable delete; everything is cleaned up after the run. Assumption supplied by the user (not from the customer): about 100,000 new users and 100,000 deletes per day on average, bursts up to 50 per second each (`docs/workload-assumptions.md`).
4. **Host CPU from /proc** in every result (user/system/idle/iowait/steal, context switches, load, CPU model, cgroup quota) plus `nproc`/`GOMAXPROCS`. Result format otherwise unchanged (additive fields only). Decided NOT to add Go GC or scheduler statistics.
5. **10M-user session**: full load (10M users, 1M active, 2M items), the single operations, the peak mix and the 1.5x mix at the customer's data size.

## 5. Results
**Mixed open-loop, 1M users (100K active, 200K items), 60 s measured, all streams reached 100.0% of target, 0 errors:**

| | read p99 (from scheduled start) | writes p99 | notes |
|---|---|---|---|
| peak (1x) | 1.80 ms; 1.76 ms with 50/s creates+deletes | 0.87 to 1.0 ms (create 1.0, delete 0.91) | no late slots |
| 1.5x run A (no create/delete) | 3.13 ms | 1.1 to 1.2 ms | 202 late slots; one burst of 186 late at 10:54:04Z |
| 1.5x run B (+75/s create+delete) | 3.48 ms | 1.1 to 1.2 ms | 12 late |
| 1.5x run C (no create/delete) | 3.33 ms | 1.1 to 1.2 ms | **99 dropped slots**, read interval p99 12.4 ms (a stall where 256 requests were in flight, about 6.6 ms with almost no completions) |

At 1M users the profile read at 1.5x is 3.1 to 3.5 ms (over 3 ms in 3 of 3 runs); the tag batch grows fastest with load (p99 +96% from 1x to 1.5x), the writes least. The create/delete streams are NOT the cause (run C, without them, is close to run B).

**At the customer's data size, 10M users (1M active, 2M items):** load 2 min 12 s, 90.8K writes/s, 0 errors; users average 2,259.6 B, **22.95 GB per node** (arithmetic prediction was 23.0). Single ops (c16): read with tags 14,872/s p99 1.67 ms; without tags 54,172/s p99 0.60 ms; `add_view` 36,832/s p99 0.86 ms; `set_pref` 34,930/s p99 0.88 ms (p99 only 4% to 13% above the 1M figures). `create_user` 17,681/s (p99 0.88 ms) and `delete_user` 19,506/s (p99 0.86 ms) at concurrency 8. Mixed peak with 50/s creates+deletes: all five streams 100%, **read p99 1.76 ms (1.7x under 3 ms)**, writes <= 1.04 ms. Mixed 1.5x: **read p99 2.67 ms and 2.91 ms in two runs: under 3 ms by 12% and 3%**, writes 1.1 to 1.3 ms, 0 dropped slots, no stalls. Why the 10M data set is faster at the same rates is not known (untested idea: the same rates spread over 10x more records).

**Durable deletes and tombstones:** exactly one tombstone per durable delete (verified to the unit at several counts), 48 bytes each in `data_used_bytes`. 637,458 tombstones were still there 21.6 hours after creation (the 10M load's truncate then cleared them, so the removal question is open). At 100K deletes/day that is 4.8 MB/day if never removed.

## 6. Defects found in my own tooling along the way (all fixed, all in the log)
Interval series labelled warmup time as measured; the last interval was dropped; with `--warmup 0` the first calls were wiped by the recorder reset (found by a unit test); two runs in the same second overwrote one result file; `commit_level` was written as the bare number 0; the demo hard-coded the old prefs size; stale binaries were once run by mistake (caught by the output); I once deleted `results/README.md` by running `git add` on a missing path (restored). A garbled terminal capture made a completed 10M run look lost; `stats` and the result file proved it had completed and nothing was left behind.

## 7. Caveats: how far these numbers go
- Every figure is from single 60 s (or 30 s) runs; the 1.5x read p99 at 10M differs by 9% between two runs, so "just under 3 ms" is not "comfortably under".
- Whether "p99 < 3 ms" applies to each database call or to the whole profile read (two sequential calls) is undecided. At 1.5x, 10M, the tag call alone is 2.2 to 2.5 ms and the user get 0.83 ms.
- The working set is probably largely cached (1M active users are about 2.4 GB). Arrivals are evenly spaced, not bursty. No failure injection, no network partition (so "deleted data never reappears" is only shown for late application writes, not for cluster failures). Server-side metrics are not collected by the tool (the user has Grafana dashboards that I have not seen).
- Not built: a tag cache variant, tags copied into view entries, Prometheus endpoint, hot-key distributions.

## 8. Open questions
1. In closed-loop runs the READ THROUGHPUT slides during the run (read without tags: -16% at 1M and -12.6% at 10M from the warmup to the last interval, p99 rising with it; read with tags -7% to -10%); the writes do not do this. Cause not determined (steal is 0.0%).
2. The stalls at 1.5x at 1M: cause not determined (steal 0.0%, client about half idle; the server dashboards for 10:54:04Z, 11:34:48Z and 11:44:26Z were never looked at).
3. Late slots cluster right after the warmup ends in the 10M runs (tiny: 0.002% to 0.012%); may be an artifact of the tool's switch from warmup to measurement.
4. Do tombstones get removed within 24 hours? (one `recsvc stats` check due the next day, after 09:20Z.)
5. Not decided: make `bench` clean up on Ctrl-C; whether dropped slots should fail a run.
6. Housekeeping: about 49 local commits are not pushed to origin; the result file of the second 10M 1.5x run is still on the client machine.

## 9. Where to look
`docs/ai-use-log.md` (every plan assumption that turned out wrong, with the evidence), `docs/mixed-1.5x-runs.md` (the 1M and 10M 1.5x tables), `docs/phase2.md`, `docs/acceptance.md`, `docs/model.md` (data model, sizes, view-size sensitivity), `docs/runbook.md` (exact commands), `docs/workload-assumptions.md`, `results/README.md` (what each JSON is), `docs/*-output.txt` (raw console output of the runs).
