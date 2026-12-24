# Phase 2: progress

## Task 1: mixed open-loop run (done, run on the cluster)
`recsvc bench --op mixed` (fixed rates, latency from the scheduled start, 95% rate rule). Results in
`docs/mixed-output.txt` and `docs/ai-use-log.md`:

- the customer's peak (10,000 reads with tags / 15,000 `add_view` / 1,000 `set_pref` per second): all rates reached, 0 errors,
  read p99 1.80 ms, writes p99 0.91 ms;
- 1.5 x: all rates reached, 0 errors, read p99 3.13 ms (the profile read is two calls: `tags_batch` p99 2.76 ms and
  `user_get` p99 0.78 ms), writes p99 1.2 ms.

Limits: single 60 s runs, 100,000 active users, no repetition, no 10M-user data set.

## Suggested next experiments (not run)
1. Repeat the 1.5 x run two or three times to see the spread of the read p99 around 3 ms.
2. Find the knee: `--scale 1.25`, `1.75`, `2.0`; the 95% rule and the dropped slots show where the system gives up.
3. Isolate the interference of the writes with the reads: `--op read --rate 10000` and `--op read --rate 15000` alone, with the
   same data, against the read stream of the mixed runs.
4. Server-side view for the timestamps in the result files (the tool collects no server metrics).

## Task 2: create_user and delete_user, and the full mixed run (built, NOT yet run on the cluster)
`bench --op create_user`, `bench --op delete_user` (closed loop or `--rate`), and `--create-rate` / `--delete-rate` in
the mixed run (off by default). The rate assumption (about 100,000 per day each, bursts of 50 per second) is in
`docs/workload-assumptions.md`; the commands are in `docs/runbook.md` section 7.
