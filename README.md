# Aerospike recommendation prototype (phase 1)

A Go prototype that stores one record per user (preferences plus the last 20 views)
and one per catalog item (tags) in Aerospike, and serves a profile read as one user
`Get` plus one tag `BatchGet`. The plan is in `docs/IMPLEMENTATION_PLAN.md`; the data
model and its limits are in `docs/model.md`; every plan assumption that turned out
wrong or different is in `docs/ai-use-log.md`.

Status: steps 1 to 7 and 9, and `recsvc demo`, are done and verified on the cluster (store,
service, synthetic data, tests, `recsvc check`, metrics, the 13-step demo). `load`, `bench`,
`verify`, `inspect` and `stats` have been run on the cluster with 10,000-user / 2,000-item data sets
(`docs/load-and-bench-output.txt`, `docs/size-calibration-output.txt`); the 1,000,000-user / 200,000-item load has been run and
verified (`docs/load-1m-output.txt`); the four benchmarks at that scale have been run too (`docs/bench-1m-output.txt`). The 10,000,000-user data set has been loaded and the single operations and the peak mix run on it (`docs/10m-session-output.txt`); the 1.5 x mixed run at that size is outstanding. Record sizes are calibrated: about
2.24 KB per inactive user and about 2.5 KB at 20 views.
`docs/runbook.md` has the run order.

## Layout

- `cmd/recsvc` the CLI: `check`, `demo`, `load`, `bench`, `verify`, `inspect`, `stats`, `version`
- `cmd/spike` the validation spike: a throwaway program that proved the map, rank,
  batch and record-exists behavior against the real cluster before the store layer was
  written. Its output is in `docs/spike-output.txt`, its conclusions in `docs/ai-use-log.md`.
- `internal/{config,model,store,service,synth,metrics,loader,bench}` the application packages

## Build and test (on a laptop, no database needed)

    make build lint test

**Ready-to-run build:** `release/recsvc-linux-amd64` is committed (static Linux x86-64, no Go needed; checksum in
`release/SHA256SUMS`, instructions in `release/README.md`). It is the build that was tested on the cluster (commit 777dd5d).
`make dist` cross-compiles fresh binaries into `dist/`, which stays git-ignored (build output); copy those to the
client machine with `scp -J`. Configuration is environment variables
only: copy `config/example.env` to `.env`, fill in the seed hosts by hand, then
`set -a; source .env; set +a`.

## Rules

No hostnames, addresses, keys or credentials in code, logs, results or docs. Errors are
printed through `store.SafeError` or `store.OpError` only, because the client's own error
text contains node addresses.

## Benchmark caveats (read before quoting a number)

- The default runner is **closed loop**: each worker has one outstanding call. When the system is
  overloaded a closed loop under-reports latency (coordinated omission). For a fixed request rate use the
  **open-loop** mode (`--op mixed` for the customer's peak mix, or `--rate N` for one operation): requests
  are issued on a schedule and every latency is measured from the scheduled start, so queueing is counted.
  See `docs/runbook.md` section 6. `create_user` and `delete_user` can be run on their own or as the `--create-rate` and
  `--delete-rate` streams of the mixed run (`docs/runbook.md` section 7, assumptions in `docs/workload-assumptions.md`).
- **Check the client before blaming the servers.** Every result file has a `client_saturation`
  section (process CPU time divided by wall time and cores). If it is high, the client may be the
  limit; a note is added above 70%.
- A run measures ONE operation at a time. It does not reproduce the customer's mixed peak
  (10K reads/s, 15K view writes/s, about 1K preference updates/s) and says nothing about the 3 ms
  p99 target at peak.
- Server-side metrics are not collected by the tool: use the monitoring dashboards and the start and
  end timestamps in the result file.
