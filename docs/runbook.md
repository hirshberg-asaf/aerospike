# Runbook: load and benchmark on the client machine

All commands run on the client machine in the directory that holds the binary and `.env`. The binary is either a fresh `make dist` build copied with `scp -J`, or the committed ready-to-run build `release/recsvc-linux-amd64` (verify it with `sha256sum -c release/SHA256SUMS`; it prints `777dd5d` for `version`). In the commands below the binary is called `recsvc-linux-amd64`.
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

## 6. Mixed open-loop run: the customer's peak, then 1.5 times the peak

An open-loop run issues requests on a fixed schedule instead of waiting for the previous one, and measures every
latency from the scheduled start. `--op mixed` runs three streams at once, each on active users only:
read with tags 10,000/s, `add_view` 15,000/s, `set_pref` 1,000/s. It fails (exit status 1, the JSON is still
written) if any stream achieves less than 95% of its target or more than 1% of the calls fail.

    COMMON="--op mixed --users 1000000 --active-users 100000 --items 200000 --duration 60s --warmup 10s"
    ./recsvc-linux-amd64 bench $COMMON                 # the peak: 10,000 / 15,000 / 1,000 per second
    ./recsvc-linux-amd64 bench $COMMON --scale 1.5     # 1.5 x: 15,000 / 22,500 / 1,500 per second
    ./recsvc-linux-amd64 verify --users 1000000 --sample 5000
    ./recsvc-linux-amd64 stats

Rates can also be set stream by stream: `--read-rate`, `--add-view-rate`, `--set-pref-rate` (requests per second),
and `--scale` multiplies them. `--max-inflight` (default AS_CONN_QUEUE_SIZE) caps the requests in flight; slots that
cannot be issued are dropped and counted. A single operation at a fixed rate: `--op read --rate 5000`.

What to read in the output and in the JSON: per stream the achieved rate against the target, the latency FROM THE
SCHEDULED START (`open_loop.streams[].latency_from_scheduled_start_us`, the one to compare with the 3 ms target),
the service time and the issue delay (how late the generator itself was), dropped and late slots, and `host_cpu`
(steal and idle) with `nproc` and `gomaxprocs`. If a run fails because a stream is below 95%, the reason names the
stream; at 1.5 x that is information about the limit, not necessarily a defect.

## 7. create_user and delete_user

Users are created and deleted in two ID ranges between the loaded users and the reserved range; the rate
assumption is in `docs/workload-assumptions.md` (about 100,000 per day each, bursts of up to 50 per second).

Closed loop, each new operation on its own (about 12 s each). `create_user` stops when `--pool-users` users
exist and `delete_user` first creates `--pool-users` users (setup, outside the measured window), so the data
added is bounded: 300,000 users are about 0.67 GB and 400,000 about 0.9 GB per node, temporarily. Check the
namespace has that room first. If the pool runs out before the duration, the run ends early and says so.

    COMMON="--users 1000000 --active-users 100000 --items 200000 --concurrency 8 --duration 10s --warmup 2s"
    ./recsvc-linux-amd64 bench --op create_user $COMMON --pool-users 300000
    ./recsvc-linux-amd64 bench --op delete_user $COMMON --pool-users 400000
    ./recsvc-linux-amd64 stats        # users must be back at 1,000,000 objects; the tombstones have grown

The mixed run with the two new streams (they are off unless their rate is given):

    COMMON="--op mixed --users 1000000 --active-users 100000 --items 200000 --duration 60s --warmup 10s"
    ./recsvc-linux-amd64 bench $COMMON --create-rate 50 --delete-rate 50                  # the peak plus the burst
    ./recsvc-linux-amd64 bench $COMMON --create-rate 50 --delete-rate 50 --scale 1.5      # 1.5 x everything, 75 per second each
    ./recsvc-linux-amd64 verify --users 1000000 --sample 5000
    ./recsvc-linux-amd64 stats

The delete pool of an open-loop run is sized from the rate and the duration (rate x time + 25% + 1,000 users),
about 5,400 users at 50 per second. Every run deletes what it created and what it did not use, and the
`notes` of its result file say how many users that was.

## 8. The 10,000,000-user session (10M users, 1M active, 2M items)

The customer's size. Needs about 23 GB per node (9M inactive users x 2,240 B, 1M active users about 2,435 B, 2M items x 176 B;
arithmetic, not measured) plus headroom, and the primary index in memory. **Check the namespace's total and free storage
and memory on the dashboards first.** `--truncate --yes` empties the users and items sets (the 1M data set and its tombstones
go). Run it inside `screen`; the whole session takes roughly half an hour, the load itself about 2 to 3 minutes.

    cd ~/aerospike; set -a; source .env; set +a; chmod +x recsvc-linux-amd64
    ./recsvc-linux-amd64 version                       # the commit of the build you copied
    sha256sum recsvc-linux-amd64 | cut -c1-16

    ./recsvc-linux-amd64 stats                         # first: the baseline; do yesterday's 637,458 tombstones still exist?

    ./recsvc-linux-amd64 load --users 10000000 --items 2000000 --truncate --yes
    ./recsvc-linux-amd64 verify --users 10000000 --sample 5000
    ./recsvc-linux-amd64 stats                         # expect about 2,260 bytes per user on average

    # single operations, closed loop (reads first, on the freshly loaded data)
    COMMON="--users 10000000 --active-users 1000000 --items 2000000 --concurrency 16 --duration 30s --warmup 5s"
    ./recsvc-linux-amd64 bench --op read $COMMON
    ./recsvc-linux-amd64 bench --op read --tags=false $COMMON
    ./recsvc-linux-amd64 bench --op add_view $COMMON
    ./recsvc-linux-amd64 bench --op set_pref $COMMON
    COMMON_CD="--users 10000000 --active-users 1000000 --items 2000000 --concurrency 8 --duration 10s --warmup 2s"
    ./recsvc-linux-amd64 bench --op create_user $COMMON_CD --pool-users 300000
    ./recsvc-linux-amd64 bench --op delete_user $COMMON_CD --pool-users 400000
    ./recsvc-linux-amd64 verify --users 10000000 --sample 5000
    ./recsvc-linux-amd64 stats

    # mixed, open loop: the peak with the 50/s burst of creates and deletes, then 1.5 x
    MIXED="--op mixed --users 10000000 --active-users 1000000 --items 2000000 --duration 60s --warmup 10s --create-rate 50 --delete-rate 50"
    ./recsvc-linux-amd64 bench $MIXED
    ./recsvc-linux-amd64 bench $MIXED --scale 1.5
    ./recsvc-linux-amd64 verify --users 10000000 --sample 5000
    ./recsvc-linux-amd64 stats

Leave `--create-rate 50 --delete-rate 50` out of `$MIXED` to run the three-stream mix of the earlier 1M runs A and C. A run in
which slots were dropped prints a `WARNING: SATURATED` line and has `saturated: true` in `open_loop`; it still passes or fails
by the rate and error rules. Copy only the JSON files back: `scp -J ... '<user>@<client>:~/aerospike/results/*.json' results/`.

## 9. Stepped load of about 10 minutes, for watching in Grafana (`scripts/stepped-load.sh`)

Three open-loop mixed runs in a row at 1.5x, 1.75x and 2.0x the customer's peak (200 s measured + 10 s warmup each; 15,000 / 22,500 / 1,500
requests per second at 1.5x up to 20,000 / 30,000 / 2,000 at 2.0x), on the 10M-user data set. No create or delete streams, so that
Ctrl-C at any moment leaves nothing behind. It stops at the first step that fails (a stream under 95% of its rate, or more than 1% errors),
prints the UTC time of every step, writes everything to `loadtest-<timestamp>.log`, and runs `verify` and `stats` at the end.

    scp -J <user>@<bastion> scripts/stepped-load.sh <user>@<client>:~/aerospike/        # from the laptop
    cd ~/aerospike && bash stepped-load.sh                                              # on the client machine

Settings through environment variables (`STEPS="1.5 1.75 2.0"`, `STEP_SECONDS=200`, `USERS`, `ACTIVE`, `ITEMS`). Expected client CPU,
by arithmetic from the 1.5x runs (46%): about 54% at 1.75x and 61% at 2.0x. Dropped slots print a WARNING but do not stop the script.
