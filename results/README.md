# Result files

Raw JSON written by `recsvc load` and `recsvc bench` on the client machine, copied back unchanged. They contain
no host addresses and no credentials (reviewed: no address-like string in any file). Times are UTC.

| File | What | Binary | Scale | Notes |
|---|---|---|---|---|
| `load-20261224T091112Z.json` | load, 10% active | 96cf752 | 10,000 users / 2,000 items | OLD preferences shape (about 1.5 KB) |
| `load-20261224T092143Z.json` | load, all active | 2a1078a | 10,000 / 2,000 | OLD shape. **Overwrote the file of the fraction-0 run** (two runs in the same second); that run survives only in `docs/calibration-output.txt`. Fixed in 3450d9f |
| `load-20261224T093421Z.json` | load, 0% active | 1aebb04 | 10,000 / 2,000 | new shape: 2,240 bytes per user |
| `load-20261224T093421Z-2.json` | load, all active | 1aebb04 | 10,000 / 2,000 | new shape: 2,408.3 bytes per user |
| `load-20261224T094337Z.json` | load, 10% active | e3776c6 | 1,000,000 / 200,000 | 2,258.8 bytes per user |
| `read-20261224T091218Z.json`, `read-20261224T091236Z.json` | read with and without tags | 96cf752 | 1,000 active users | OLD shape |
| `add_view-20261224T091254Z.json`, `set_pref-20261224T091312Z.json` | writes | 96cf752 | 1,000 active users | OLD shape |
| `add_view-20261224T093434Z.json`, `set_pref-20261224T093452Z.json` | writes | 1aebb04 | 10,000 active users | new shape |
| `read-20261224T095720Z.json`, `read-20261224T095755Z.json` | read with and without tags | e3776c6 | 100,000 active users | the reference runs |
| `add_view-20261224T095830Z.json`, `set_pref-20261224T095906Z.json` | writes | e3776c6 | 100,000 active users | the reference runs |

| `mixed-20261224T105206Z.json`, `mixed-20261224T105334Z.json` | OPEN LOOP, read 10,000 + `add_view` 15,000 + `set_pref` 1,000 per second, then 1.5 x | b83a141 | 100,000 active users | no create or delete streams; the first runs with `host_cpu` |
| `create_user-20261224T112800Z.json`, `delete_user-20261224T112814Z.json` | closed loop, concurrency 8, 10 s | d1a7d77 | 1M users | users created and deleted in separate ID ranges, cleaned up afterwards; the `start_utc` of the delete run is after its setup |
| `mixed-20261224T112915Z.json`, `mixed-20261224T113428Z.json` | OPEN LOOP as above plus `create_user` 50 and `delete_user` 50 per second, then 1.5 x (75 each) | d1a7d77 | 100,000 active users | five streams; the cleanup of the created and unused users is in `notes` |

| `load-20261225T091214Z.json` | load, 10M users / 2M items, 10% active | 777dd5d | 10,000,000 / 2,000,000 | 2,259.6 bytes per user; 22.95 GB per node |
| `read-20261225T091448Z.json`, `read-20261225T091523Z.json`, `add_view-20261225T091558Z.json`, `set_pref-20261225T091633Z.json` | closed loop, concurrency 16, 30 s: read with and without tags, `add_view`, `set_pref` | 777dd5d | 10M users, 1M active | the first interval series with `host_cpu`, `nproc` and `saturated`-era binary |
| `create_user-20261225T091708Z.json`, `delete_user-20261225T091721Z.json` | closed loop, concurrency 8, 10 s | 777dd5d | 10M users | |
| `mixed-20261225T091738Z.json` | OPEN LOOP peak (10,000 / 15,000 / 1,000) plus create and delete 50/s each | 777dd5d | 10M users, 1M active | |
| `mixed-20261225T091848Z.json` | OPEN LOOP 1.5 x plus create and delete 75/s each (run R1) | 777dd5d | 10M users, 1M active | the run lost in a garbled terminal capture; it had completed |
| `mixed-20261224T114406Z.json` | OPEN LOOP 1.5 x, no create or delete (run C of the 1M table) | d1a7d77 | 1M users | before the `saturated` field existed: the 99 dropped slots are in `dropped_slots`, the flag is absent |

`mixed-20261225T103112Z.json` (run R2, 1.5 x at 10M) was written on the client machine and is not in this folder yet.

The fifteen files above the mixed runs are closed loop at concurrency 16, one operation at a time. All bench runs: 0 errors, verdict PASS.

## Known defects of the older files (the summary figures are NOT affected)

The totals, percentiles, error counts and verdicts come from the recorder and are correct in every file. Only the
interval series (`intervals`) of the older binaries is flawed, as described in `docs/ai-use-log.md`:

- **96cf752** (the first four bench files and the first load): the first interval labelled `measure` also contains
  the warmup, there is no `warmup` interval, and the last seconds of the measured window are missing.
- **1aebb04** (the two 10,000-user write runs): the warmup interval is correct, but the final interval is missing
  (the series covers 10 of the 15 measured seconds).
- **e3776c6** (the reference runs): the series is complete (the time-weighted interval rate equals the total
  throughput) and every interval has `length_sec`.
- In every file written before commit "Name the commit level" the effective policy `commit_level` is the bare number
  `0`, which is `COMMIT_ALL` (the configuration line `config_redacted` says `commit_level=all`).
- `read-20261224T095755Z.json` (no tags): `profile_total` shows count 1,880,937 and ok 1,880,936 with no error in
  any class, probably a call straddling the warmup reset; the verdict is not affected.

Server-side metrics are not collected by the tool. To correlate a run with the dashboards use `run.start_utc` and
`run.end_utc`.
