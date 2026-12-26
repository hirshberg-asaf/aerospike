# recsvc: ready-to-run Linux build

`recsvc-linux-amd64` is the command-line tool of the Aerospike recommendation prototype, already built. **You do not need Go, a compiler
or any library to run it.**

| | |
|---|---|
| platform | Linux, x86-64 (a static executable: no shared libraries needed) |
| version | `./recsvc-linux-amd64 version` prints `777dd5d`, the commit it was built from |
| build | Go 1.26, `CGO_ENABLED=0`, `-trimpath` (no build-machine paths inside); the same file that was tested on the cluster |
| checksum | `sha256sum -c SHA256SUMS` must print `recsvc-linux-amd64: OK` (the sum is in `SHA256SUMS`) |
| tested against | a 2-node Aerospike Enterprise 8.2 cluster (build 8.2.1.0), AP mode, replication factor 2 |

The source of this exact build is the repository at commit `777dd5d`; later commits only changed documentation and scripts.

## Run it

```
chmod +x recsvc-linux-amd64
export AS_SEEDS=<host1>:3000,<host2>:3000      # your cluster's seed nodes (the only required setting)
export AS_NAMESPACE=<namespace>                # default: ecom03
./recsvc-linux-amd64 check                     # connects, prints node count, build, namespace mode (must be AP with RF 2)
./recsvc-linux-amd64 demo                      # 13-step functional scenario with PASS/FAIL; cleans up after itself
```

Settings are environment variables only (never command-line arguments, never printed): `AS_SEEDS` (required), `AS_NAMESPACE`,
`AS_USERS_SET`, `AS_ITEMS_SET`, `AS_AUTH_USER` and `AS_AUTH_PASSWORD` (only if security is on), `AS_DURABLE_DELETE` (default true),
`AS_READ_TOTAL_TIMEOUT_MS` (100), `AS_WRITE_TOTAL_TIMEOUT_MS` (200), `AS_CONN_QUEUE_SIZE` (256), `AS_MIN_CONNS_PER_NODE` (64),
`AS_COMMIT_LEVEL` (all). `config/example.env` in the repository lists them with placeholders. The tool never prints addresses or
credentials; its errors show the Aerospike result code only.

## Subcommands

| command | what it does |
|---|---|
| `check` | connection, node count, server build, namespace present, durable delete accepted, AP mode with RF 2 (fails otherwise) |
| `demo` | the functional scenario; uses a reserved ID range and deletes what it created |
| `load --users N --items M` | bulk-loads synthetic users and items (10% of the users active, with views). **`--truncate --yes` first EMPTIES the users and items sets** |
| `bench --op read\|add_view\|set_pref\|create_user\|delete_user ...` | closed-loop benchmark of one operation; writes `results/<op>-<time>.json` |
| `bench --op mixed ...` | open-loop (fixed-rate) mix: read 10,000/s, `add_view` 15,000/s, `set_pref` 1,000/s, `--scale` multiplies, `--create-rate` and `--delete-rate` add streams; fails if a stream gets under 95% of its rate or more than 1% of calls fail |
| `verify --users N` | samples users and checks the invariants (at most 20 views, none older than 7 days, prefs intact) |
| `inspect --user ID` | prints one record as stored |
| `stats` | per-node object count, tombstones and bytes per record of the two sets |

The exact command sequences, with the expected output, are in `docs/runbook.md`; `scripts/stepped-load.sh` runs a 10-minute stepped load.

## Things to know before running
- `load --truncate --yes`, `bench` (it writes through `add_view`, `set_pref`, and with `create_user` and `delete_user` creates and deletes users) and `demo` change data in the namespace you point them at. Do not aim them at a production namespace.
- `bench` with create or delete streams cleans up after itself, but a run killed with Ctrl-C leaves its created users behind; `stats` shows an object count above the number of users you loaded when that has happened.
- Durable deletes leave a tombstone of 48 bytes per deleted record.
- A closed-loop benchmark reports lower latency than a fixed-rate one under overload; for latency claims use the open-loop `mixed` mode.
