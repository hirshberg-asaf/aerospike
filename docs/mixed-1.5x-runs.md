# The three 1.5 x mixed runs

All three runs: 1,000,000 users, 100,000 of them active, 200,000 items; open loop; 10 s warmup + 60 s measured; the rates
are 1.5 times the customer's peak (read with tags 15,000, `add_view` 22,500, `set_pref` 1,500 per second); latencies are
microseconds measured from the SCHEDULED start of each request; all times UTC; 2 nodes, AP, RF 2, server build 8.2.1.0.
Every run reached 100.0% of every target rate with 0 errors; none was stopped by the pass/fail rule.

| | Run A | Run B | Run C |
|---|---|---|---|
| result file | `results/mixed-20261224T105334Z.json` | `results/mixed-20261224T113428Z.json` | `mixed-20261224T114406Z.json` on the client machine, **not yet copied back**; the figures are from the console output (`docs/mixed-1.5x-rerun-output.txt`) |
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
