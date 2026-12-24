# Acceptance criteria of phase 1 (docs/IMPLEMENTATION_PLAN.md section 14): state and evidence

| # | Criterion | State | Evidence |
|---|---|---|---|
| 1 | `make build`, `make lint`, `make test` pass locally | done | run before every commit; unit tests also pass with `-race` |
| 2 | Integration tests pass on the client machine, including the concurrency test and the "no record for a missing or deleted user" tests | **done** | `docs/final-checks-output.txt` (final code), `docs/integration-output.txt`, `docs/race-and-demo-output.txt` |
| 3 | `recsvc check` reports at least 2 nodes and the namespace, no addresses | done | 2 nodes, build 8.2.1.0, ecom03 on both, durable delete accepted, AP with RF 2 (run on the client machine, see the log) |
| 4 | `recsvc demo` passes every step with durable deletes enabled | **done** | 13 of 13 on the final code: `docs/final-checks-output.txt` |
| 5 | A 1M-user smoke load completes and prints a rate; the loaded counts match what the server reports | **done** | `docs/load-1m-output.txt`: 12.9 s, 0 errors, 1,000,000 and 200,000 objects on each node (sum = records x RF 2) |
| 6 | `bench --op read` (with and without `--tags`), `add_view` and `set_pref` each produce a result JSON with throughput, p50/p99/p99.9, error counts, per-step timings for `read`, and client CPU, with zero unexpected errors | **done** | `docs/bench-1m-output.txt` (1,000,000 users, 100,000 active): all four runs 0 errors, PASS; earlier scales in `docs/load-and-bench-output.txt` and `docs/size-calibration-output.txt`. The `results/*.json` files are still on the client machine and must be copied back and committed |
| 7 | `recsvc verify` passes after the `add_view` and `set_pref` runs | **done** | 5,000 of 1,000,000 users after the write runs: 0 missing, 0 violations (`docs/bench-1m-output.txt`) |
| 8 | README, `docs/model.md`, `docs/ai-use-log.md` with real entries; no address, key or credential anywhere | done | the log has an entry for every plan item that turned out different; the address scan is clean at every commit (only known fake test inputs and placeholders) |
| 9 | A `TagStore` cache decorator or a second `ProfileStore` needs no change to `loader`, `bench` or `result` code | done (by test) | the in-memory fake already runs the loader, bench, demo and service tests; `TestRegistryHasTheThreeOpsAndIsExtensible` adds an operation without touching the runner or the result format |

Remaining for phase 1: copy `results/*.json` back from the client machine and commit them (the plan lists them as a deliverable).

Caveat on the numbers: every benchmark is one operation at a time, closed loop; none reproduces the customer's mixed peak, and none was run on the 10M-user data set. Phase 1 does not claim the p99 < 3 ms target at peak.
