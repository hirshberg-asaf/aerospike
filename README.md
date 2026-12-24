# Aerospike recommendation prototype (phase 1)

A Go prototype that stores one record per user (preferences plus the last 20 views)
and one per catalog item (tags) in Aerospike, and serves a profile read as one user
`Get` plus one tag `BatchGet`. The plan is in `docs/IMPLEMENTATION_PLAN.md`; the data
model and its limits are in `docs/model.md`; every plan assumption that turned out
wrong or different is in `docs/ai-use-log.md`.

Status: steps 1 to 7 and 9, and `recsvc demo`, are done and verified on the cluster (store,
service, synthetic data, tests, `recsvc check`, metrics, the 13-step demo). `verify` and
`inspect` are written and unit tested but need loaded users to run. `load` and `bench` are
not implemented yet.

## Layout

- `cmd/recsvc` the CLI: `check`, `demo`, `verify`, `inspect`, `version` (`load` and `bench` are stubs)
- `cmd/spike` the validation spike: a throwaway program that proved the map, rank,
  batch and record-exists behavior against the real cluster before the store layer was
  written. Its output is in `docs/spike-output.txt`, its conclusions in `docs/ai-use-log.md`.
- `internal/{config,model,store,service,synth,metrics}` the application packages

## Build and test (on a laptop, no database needed)

    make build lint test

`make dist` cross-compiles the Linux binaries into `dist/` (git-ignored). Copy them to the
client machine with `scp -J`, not through git. Configuration is environment variables
only: copy `config/example.env` to `.env`, fill in the seed hosts by hand, then
`set -a; source .env; set +a`.

## Rules

No hostnames, addresses, keys or credentials in code, logs, results or docs. Errors are
printed through `store.SafeError` or `store.OpError` only, because the client's own error
text contains node addresses.
