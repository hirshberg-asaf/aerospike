# The three 1.5 x mixed runs

All three runs: 1,000,000 users, 100,000 of them active, 200,000 items; open loop; 10 s warmup + 60 s measured; the rates
are 1.5 times the customer's peak (read with tags 15,000, `add_view` 22,500, `set_pref` 1,500 per second); latencies are
microseconds measured from the SCHEDULED start of each request; all times UTC; 2 nodes, AP, RF 2, server build 8.2.1.0.
Every run reached 100.0% of every target rate with 0 errors; none was stopped by the pass/fail rule.

| | Run A | Run B | Run C |
|---|---|---|---|
| result file | `results/mixed-20261224T105334Z.json` | `results/mixed-20261224T113428Z.json` | `results/mixed-20261224T114406Z.json` (copied back since; the console output is in `docs/mixed-1.5x-rerun-output.txt`) |
| binary | b83a141 | d1a7d77 | d1a7d77 |
| data set | 1M users, 100K active, 200K items | the same | the same |
| streams | 3: read, `add_view`, `set_pref` | 5: the three plus `create_user` 75/s and `delete_user` 75/s | 3: the same as A |
| run start (UTC) | 10:53:34 | 11:34:28 | 11:44:06 |
| measured window (UTC) | 10:53:44 to 10:54:44 | 11:34:38 to 11:35:38 | 11:44:16 to 11:45:16 |
| state of the cluster | after the 1M closed-loop runs and the first peak run | after 600,000 creates and 600,000 deletes minutes earlier (637,458 tombstones) | the same as B |
| read p50 / p99 / p99.9 / max | 1,362 / **3,129** / 4,855 / 15,183 | 1,360 / **3,475** / 5,731 / 12,607 | 1,329 / **3,331** / 11,383 / 21,423 |
| `tags_batch` p99 / `user_get` p99 | 2,763 / 780 | 3,109 / 752 | 2,965 / 730 |
| `add_view` p99 / `set_pref` p99 | 1,215 / 1,091 | 1,200 / 1,083 | 1,192 / 1,073 |
| the 12 interval p99s of the read: median, number over 3,000 | 3,075; 7 of 12 | 3,351; 12 of 12 | 3,213; 11 of 12 |
| late slots (issued over 1 ms after the schedule) / dropped slots | 202 / 0 | 12 / 0 | 52 / **99** |
| stall interval (5-second interval, UTC) | **10:54:04 to 10:54:09**: 186 late slots, interval read p99 3,921 | **11:34:48 to 11:34:53**: 4 late slots, interval read p99 5,191 (also 11:35:03 to 11:35:08: 7 late) | **11:44:26 to 11:44:31**: **99 dropped** (read 34, `add_view` 62, `set_pref` 3) and 36 late, interval read p99 12,359 |
| client process CPU / machine idle / steal | 47% / 52.3% / 0.0% | 46% / 49.9% / 0.0% | 45% / 53.8% / 0.0% |

## Reading the table
- **The read p99 is 3.1 to 3.5 ms in all three runs**, over the 3 ms target by 4% to 16%; at the peak (1 x) it is 1.76 to 1.80 ms.
- **Run C has no create or delete streams and is close to run B (+4% from C to B), so those streams are not the cause**; the step from A to C (+6.5%) could be the state of the cluster or noise: one run of each cannot separate them.
- **A stall interval** is the 5-second interval in which the late or dropped counters jumped. Each 1.5 x run has one; no run at the peak has one. Run C is the only run in which slots were dropped (the cluster-wide in-flight cap of 256 was reached); dropped slots do not change the verdict, they set `saturated: true` and print a WARNING.
- **What is not known:** the cause of the stalls. The tool records no Go garbage-collection or scheduler statistics (decided not to add them); steal is 0.0% and the client is about half idle in every run.

# The 1.5 x runs at 10,000,000 users

Same conditions as above except the data set: **10,000,000 users, 1,000,000 of them active, 2,000,000 items** (the customer's size), with the
create and delete streams at 75 per second each; binary 777dd5d; all times UTC; latencies in microseconds from the scheduled start.
Both runs reached 100.0% of every target with 0 errors and 0 dropped slots (`saturated: false`).

| | Run R1 | Run R2 |
|---|---|---|
| result file | `results/mixed-20261225T091848Z.json` | `mixed-20261225T103112Z.json` on the client machine, **not yet copied back**; figures from the console (`docs/10m-mixed-1.5x-rerun-output.txt`) |
| streams | 5: read 15,000, `add_view` 22,500, `set_pref` 1,500, `create_user` 75, `delete_user` 75 per second | the same |
| run start (UTC) / measured window (UTC) | 09:18:49 / 09:18:59 to 09:19:59 | 10:31:12 / 10:31:22 to 10:32:22 |
| state of the cluster | right after the load, the single operations and the peak run (about 6 minutes after the load's tombstones were cleared) | 73 minutes later, after R1 |
| read p50 / p99 / p99.9 / max | 1,223 / **2,671** / 4,071 / 7,711 | 1,286 / **2,909** / 4,179 / 8,091 |
| `tags_batch` p99 / `user_get` p99 | 2,231 / 830 | 2,495 / 847 |
| `add_view` / `set_pref` / `create_user` / `delete_user` p99 | 1,238 / 1,126 / 1,175 / 1,109 | 1,264 / 1,162 / 1,286 / 1,191 |
| the 12 interval p99s of the read: median, number over 3,000 | 2,679; 0 of 12 (range 2,437 to 2,909) | 2,892; 4 of 12 (range 2,537 to 3,263; the later intervals are higher) |
| late slots / dropped slots | 280 (read 86, `add_view` 186, `set_pref` 8) / 0 | 35 (read 15, `add_view` 16, `set_pref` 4) / 0 |
| late slots by interval | not in the JSON | 20 in 10:31:22 to 10:31:27, 11 in 10:31:27 to 10:31:32, then 2 and 2 |
| client process CPU / machine idle / steal | 45% / 53.7% / 0.0% | 46% / 52.1% / 0.0% |

At the same data size the peak (1 x, 50/s create and delete) gave a read p99 of 1,758 (`results/mixed-20261225T091738Z.json`, 09:17:38Z).

## Reading the 10M table
- **At the customer's data size the read p99 at 1.5 x is 2.67 and 2.91 ms: under 3 ms in both runs, with a margin of only 12% and 3%.** At 1M users it was 3.13, 3.48 and 3.33 ms (over). The tag batch p99 is 2.2 to 2.5 ms against 2.8 to 3.1 ms. The same rates are spread over ten times as many users and items; whether that is the reason (less contention on hot records) was not tested.
- **The two 10M runs differ by 9%**, and run R2's p99 drifts upward during the 60 s (median of its first six intervals 2,845, of its last six 3,056); R1 does not. One run of each: no conclusion about a trend.
- **No stall like those at 1M:** no dropped slots, no interval p99 above 3.3 ms. The late slots are few (0.012% and 0.0015% of 2.35 million), and in R2 and in the 10M peak run (48 late `add_view` slots in the first 5 seconds of the measured window) they cluster right after the warmup ends; not seen at 1M; cause not determined (it may be an effect of the switch from warmup to measurement in the tool).
