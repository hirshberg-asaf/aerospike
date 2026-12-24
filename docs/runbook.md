# Runbook: load and benchmark on the client machine

All commands run on the client machine in the directory that holds the binary and `.env`.
Load the environment in every new shell first:

    set -a; source .env; set +a

Check that the binary is the one you expect before anything else:

    ./recsvc-linux-amd64 version        # prints the git commit it was built from
    sha256sum recsvc-linux-amd64 | cut -c1-16

## 1. Small load (10,000 users, 2,000 items)

    ./recsvc-linux-amd64 load --users 10000 --items 2000 --truncate --yes

`--truncate --yes` empties the `users` and `items` sets of the namespace before loading; leave both
out if the sets must not be touched (the server counts then include older records).
Active users are the first 10% (IDs 0..999). The load prints progress every 5 s, the final rate,
the server's object count per set and per node, and writes `results/load-<timestamp>.json`.

## 2. Check the data

    ./recsvc-linux-amd64 verify --users 10000 --sample 1000
    ./recsvc-linux-amd64 inspect --user 0 --tags

## 3. Smoke runs (15 s measured each, 3 s warmup, concurrency 16)

    COMMON="--users 10000 --active-users 1000 --items 2000 --concurrency 16 --duration 15s --warmup 3s"
    ./recsvc-linux-amd64 bench --op read $COMMON
    ./recsvc-linux-amd64 bench --op read --tags=false $COMMON
    ./recsvc-linux-amd64 bench --op add_view $COMMON
    ./recsvc-linux-amd64 bench --op set_pref $COMMON
    ./recsvc-linux-amd64 verify --users 10000 --sample 1000      # after the two write runs

Each bench prints `bench: PASS` and exits 0 only if at most 1% of its calls failed. Interval lines go
to stderr. If `client CPU utilization` is high, check the client before attributing limits to the servers.

## 3b. Record-size calibration (after any change of the synth shape; the old data has the old shape)

The preferences shape changed in the commit that introduced `recsvc stats`: records loaded before it fail
`verify`'s structure check. Reload with `--truncate --yes` first.

    ./recsvc-linux-amd64 load --users 10000 --items 2000 --active-fraction 0 --truncate --yes   # inactive users
    ./recsvc-linux-amd64 load --users 10000 --items 2000 --active-fraction 1 --truncate --yes   # active users, 5 to 20 views
    # steady state: every active user at 20 views, then check that set_pref does not change the size
    ./recsvc-linux-amd64 bench --op add_view --users 10000 --active-users 10000 --items 2000 --concurrency 16 --duration 15s --warmup 3s
    ./recsvc-linux-amd64 stats
    ./recsvc-linux-amd64 bench --op set_pref --users 10000 --active-users 10000 --items 2000 --concurrency 16 --duration 15s --warmup 3s
    ./recsvc-linux-amd64 stats
    ./recsvc-linux-amd64 verify --users 10000 --sample 2000

`bytes/record` is `data_used_bytes / objects` per node. Two loads in the same second now get different result
file names (`-2`, `-3`).

## 4. The 1,000,000-user load (done once: docs/load-1m-output.txt)

    ./recsvc-linux-amd64 load --users 1000000 --items 200000 --truncate --yes
    ./recsvc-linux-amd64 verify --users 1000000 --sample 2000
    ./recsvc-linux-amd64 stats

It takes about 13 s and about 2.3 GB per node.

## 5. Benchmarks at the 1,000,000-user scale (concurrency 16, 30 s measured)

Read runs first (on the freshly loaded data), then the write runs, then the checks.

    COMMON="--users 1000000 --active-users 100000 --items 200000 --concurrency 16 --duration 30s --warmup 5s"
    ./recsvc-linux-amd64 bench --op read $COMMON
    ./recsvc-linux-amd64 bench --op read --tags=false $COMMON
    ./recsvc-linux-amd64 stats
    ./recsvc-linux-amd64 bench --op add_view $COMMON
    ./recsvc-linux-amd64 bench --op set_pref $COMMON
    ./recsvc-linux-amd64 stats
    ./recsvc-linux-amd64 verify --users 1000000 --sample 5000

Optional second pass at a higher concurrency (the connection queue allows up to 256): repeat with
`--concurrency 64`. Run long jobs inside `screen`. Copy `results/*.json` back with `scp -J`.
