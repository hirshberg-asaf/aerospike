# Phase 2: progress

## Task 1: mixed open-loop run (done, run on the cluster)
`recsvc bench --op mixed` (fixed rates, latency from the scheduled start, 95% rate rule). Results in
`docs/mixed-output.txt` and `docs/ai-use-log.md`:

- the customer's peak (10,000 reads with tags / 15,000 `add_view` / 1,000 `set_pref` per second): all rates reached, 0 errors,
  read p99 1.80 ms, writes p99 0.91 ms;
- 1.5 x: all rates reached, 0 errors, read p99 3.13 ms (the profile read is two calls: `tags_batch` p99 2.76 ms and
  `user_get` p99 0.78 ms), writes p99 1.2 ms.

Limits: single 60 s runs, 100,000 active users, no repetition, no 10M-user data set.

## The three 1.5 x runs in one table
`docs/mixed-1.5x-runs.md`: read p99 3.13 / 3.48 / 3.33 ms, a stall interval in each run, 99 dropped slots in run C. Dropped slots now set
`open_loop.saturated` and print a WARNING (the pass/fail rule is unchanged). No GC or scheduler statistics (decided).

## The 10M-user session (run on the cluster; the 1.5 x mixed run is missing)
Commands in `docs/runbook.md` section 8; results in `docs/10m-session-output.txt` and the log: load 2 min 12 s, 0 errors, 2,259.6 bytes per
user, 22.95 GB per node; the six single operations 4% to 13% slower at p99 than at 1M, 0 errors; the peak mix (read 10,000, `add_view` 15,000,
`set_pref` 1,000, creates and deletes 50 per second): all at 100%, read p99 1.76 ms (the same as at 1M), writes under 1.1 ms. The 1.5 x run at
10M: it HAD completed (`results/mixed-20261225T091848Z.json`) and was run once more. **At 10M users the 1.5 x read p99 is 2.67 and 2.91 ms,
under 3 ms by 12% and 3%** (3.1 to 3.5 ms at 1M); `docs/mixed-1.5x-runs.md` has both tables. `stats` shows 10,000,000 users objects: nothing left behind.
Tombstones were not removed in the 21.6 hours before the load (the load's truncate cleared them); check again tomorrow after 09:20Z.

## Suggested next experiments (not run)
0. DONE (third 1.5 x run, `docs/mixed-1.5x-rerun-output.txt`): without the create and delete streams the read p99 is 3.33 ms,
   close to the 3.48 ms WITH them; so the new streams are not the cause. The read p99 at 1.5 x is 3.1 to 3.5 ms in three runs.
   Still open: run `recsvc stats` tomorrow to see whether the 637,458 tombstones have gone; and what the stalls at 1.5 x are
   (one stall of about 6 ms with 99 dropped slots in the third run; all three 1.5 x runs have one).
1. Repeat the 1.5 x run two or three times to see the spread of the read p99 around 3 ms.
2. Find the knee: `--scale 1.25`, `1.75`, `2.0`; the 95% rule and the dropped slots show where the system gives up.
3. Isolate the interference of the writes with the reads: `--op read --rate 10000` and `--op read --rate 15000` alone, with the
   same data, against the read stream of the mixed runs.
4. Server-side view for the timestamps in the result files (the tool collects no server metrics).

## Task 2: create_user and delete_user, and the full mixed run (done, run on the cluster)
`bench --op create_user`, `bench --op delete_user` (closed loop or `--rate`), and `--create-rate` / `--delete-rate` in
the mixed run (off by default). The rate assumption (about 100,000 per day each, bursts of 50 per second) is in
`docs/workload-assumptions.md`; the commands are in `docs/runbook.md` section 7. Results (`docs/create-delete-mixed-output.txt`, log):
- closed loop at concurrency 8: `create_user` 18.0K/s (p99 0.83 ms), `delete_user` 19.2K/s (p99 0.84 ms), 0 errors, clean cleanup;
- mixed 1 x with 50/s creates and deletes: all five streams at 100%, read p99 1.76 ms (unchanged), 0 errors;
- mixed 1.5 x with 75/s each: all five at 100%, 0 errors, **read p99 3.48 ms** (3.13 ms in the earlier 1.5 x run without them),
  every interval over 3 ms; why it is worse is not determined (experiment 0 below);
- tombstones are exactly one per durable delete, 48 bytes each, 637,458 now (30.6 MB per node); their removal was not checked.
