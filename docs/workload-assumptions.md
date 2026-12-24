# Workload assumptions

Where each rate comes from matters: the first three are the customer's figures, the last two were added in phase 2.

| Stream | Rate | Source |
|---|---|---|
| profile reads (user get + tag batch) | 10,000 per second at peak | the customer's discovery table (`docs/IMPLEMENTATION_PLAN.md` section 1) |
| view writes (`add_view`) | 15,000 per second at peak | the same table |
| preference updates (`set_pref`) | about 1,000 per second | the same table |
| **new users (`create_user`)** | **about 100,000 per day on average, bursts of up to 50 per second** | **an assumption stated by the user for phase 2; not in the customer's discovery table, not measured** |
| **deleted users (`delete_user`)** | **about 100,000 per day on average, bursts of up to 50 per second** | **the same assumption** |

## What follows from the user-stated figures (arithmetic)

- 100,000 per day is **1.16 per second** on average; the burst of 50 per second is **43 times** the average.
- At the burst rate a whole day's volume takes 2,000 seconds (33 minutes). How long a real burst lasts is not known.
- 100,000 new users are about **224 MB** per node at 2,240 bytes each (every node holds a copy, RF 2); an equal number of deletes removes the same, so the data volume stays level. A durable delete leaves a tombstone of **48 bytes** until the server expires it: 100,000 deletes are about 4.8 MB.
- The benchmark uses 50 per second as its rate for each stream; `--scale 1.5` makes that 75 per second.

## How the benchmark models them

- `create_user` creates users with fresh IDs in a range above the loaded users and below the reserved range, with preferences of the standard size (2,240 bytes, the same generator as the loaded users) and no views.
- `delete_user` deletes users that a setup phase created beforehand, outside the measured window, using the configured delete (durable). The create and delete streams never touch the active users that the other three streams use.
- Both are off by default in the mixed run (`--create-rate` and `--delete-rate` default to 0), so the earlier mixed runs are reproduced exactly.
- Whatever a run created or did not delete is deleted afterwards, also when the run fails; the deletes are durable, so each run leaves tombstones.
- Not modelled: a deleted user's later events (the `AddView` after `DeleteUser` case is covered by the integration tests), and bursts as such: arrivals are evenly spaced at the stated rate.
