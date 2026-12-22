# AI use log: corrections to the plan

Each entry: what the plan said, what the docs/source say, how it was verified.
Source for client facts: `github.com/aerospike/aerospike-client-go/v8@v8.10.0`
(module source and `go.mod`, fetched from the Go module proxy), plus Go package docs.

## 1. Client constructor name
- **Plan:** implied `NewClientWithPolicyAndHosts`.
- **Actual:** `NewClientWithPolicyAndHost(policy *ClientPolicy, hosts ...*Host)` (singular "Host", variadic). `as.NewHosts("host:port", ...)` parses the seed list.
- **Verified:** `client.go` in the v8.10.0 module source; the code compiles against it.

## 2. No `ErrKeyExists` sentinel
- **Plan (section 15):** map "key exists" with `errors.Is` or the result code.
- **Actual:** the client has `as.ErrKeyNotFound` but no matching sentinel for key-exists. Use the result code `KEY_EXISTS_ERROR` (via `*as.AerospikeError.ResultCode` / `Matches`). `ErrKeyNotFound` works with `errors.Is`.
- **Verified:** `grep ErrKey error.go` in the module source; `types.KEY_EXISTS_ERROR` exists in `types/result_code.go`.

## 3. Client error text contains node addresses (affects the "no addresses" rule)
- **Plan:** only `config.Redacted()` is mentioned as address-safe.
- **Actual:** `(*AerospikeError).Error()` formats `... Node: %s ...`, so printing or logging a client error leaks a node address.
- **Action:** `store.SafeError` prints only the result code. Never print a raw client error in `check`, logs or result files.
- **Verified:** `Error()` implementation in `error.go`.

## 4. Minimum Go version and module facts
- **Plan:** "confirm the current major version and its minimum Go version".
- **Actual:** latest is v8.10.0, `go 1.23.0` in its `go.mod`. v8.3.0 to v8.4.1 and v8.8.0 are retracted (do not pin those). Repo uses `go 1.23.0`.
- **Verified:** Go proxy `@latest` and the module `go.mod`.

## 5. Policy field names (confirmed, plan wording was a guess)
- `ClientPolicy.ConnectionQueueSize`, `ClientPolicy.MinConnectionsPerNode` exist (default queue 100).
- Timeouts are `BasePolicy.TotalTimeout` (embedded in `WritePolicy`); `WritePolicy.CommitLevel`, `.RecordExistsAction`, `.DurableDelete` exist.
- "Never expire" is `as.TTLDontExpire` (MaxUint32), passed as the expiration in `NewWritePolicy(generation, expiration)`.
- `Truncate(policy *InfoPolicy, namespace, set string, beforeLastUpdate *time.Time)` is the truncate call.

## Environment note (not a plan correction)
Inside the sandbox, Go's TLS verification against the module proxy fails (`x509: OSStatus -26276`); module downloads were run outside the sandbox. No effect on the deliverable.

## Step 3 source check: map, rank, batch and record-exists API (API shape only)

Checked against `cdt_map.go`, `client.go`, `record_exists_action.go`, `batch_policy.go`
and `types/result_code.go` of v8.10.0. **Source gives shape, not server behavior; every
behavior question below is left to `cmd/spike` and marked "unverified until spike".**
Each finding is marked `confirmed` or `wrong name or signature`.

| # | Item | Mark | Finding |
|---|---|---|---|
| 6 | Map policy and order constants | confirmed | `as.NewMapPolicyWithFlags(as.MapOrder.KEY_VALUE_ORDERED, as.MapWriteFlagsDefault)`. Order constants: `MapOrder.UNORDERED / KEY_ORDERED / KEY_VALUE_ORDERED`. `NewMapPolicy(order, MapWriteMode.X)` is for servers < 4.3 only. The policy's order applies when the map is created ("dictates the type of map to create when it does not exist"). |
| 7 | `MapPutOp` | confirmed | `MapPutOp(policy *MapPolicy, bin string, key, value any, ctx ...*CDTContext)`. Doc: returns the map size. |
| 8 | `MapPutItemsOp` | confirmed | takes `map[interface{}]interface{}`, not `map[int64]int64`; the loader must convert. |
| 9 | `MapRemoveByValueRangeOp` | confirmed | `(bin, valueBegin, valueEnd any, returnType, ctx...)`. Doc comment: begin inclusive, end exclusive; "If valueBegin is nil, the range is less than valueEnd. If valueEnd is nil, the range is greater than equal to valueBegin." So "older than cutoff" is `(bin, nil, cutoffMs, ...)`. Whether a nil bound is accepted by the server: unverified until spike. |
| 10 | `MapRemoveByRankRangeOp` | confirmed (signature note) | `(bin string, rank int, returnType, ctx...)` has **no count**: "removes map items starting at specified rank to the last ranked item". The count form is a separate function, `MapRemoveByRankRangeCountOp(bin, rank, count, returnType)`. So "keep ranks -20..-1" can be written either as `RemoveByRankRangeOp(bin, -20, NONE\|INVERTED)` or `RemoveByRankRangeCountOp(bin, -20, 20, NONE\|INVERTED)`. Behavior when \|rank\| > map size: unverified until spike. |
| 11 | `MapReturnType` | confirmed | `NONE`=0, `COUNT`=5, `INVERTED`=0x10000 (a flag, combine with `\|`). Doc: with INVERTED "the keys outside of the specified key range will be removed and returned". |
| 12 | `MapGetByRankRangeOp` | confirmed (signature note) | `(bin, rank, returnType)` is rank to last; `MapGetByRankRangeCountOp(bin, rank, count, returnType)` limits the count. |
| 13 | `MapSizeOp` | confirmed | `MapSizeOp(bin, ctx...)`, a read op. |
| 14 | `Operate` with mixed ops | confirmed | `Operate(*WritePolicy, *Key, ...*Operation) (*Record, Error)`. Doc: "Single operation returns value directly. `OpResults` ([]any) is only returned when multiple operations target the same bin." Order and content of `OpResults` entries for ops with `NONE`: unverified until spike. The method carries a "TODO: remove in next major release" comment but is not marked deprecated. |
| 15 | `BatchGet` | confirmed | `BatchGet(*BatchPolicy, []*Key, ...string) ([]*Record, Error)`. Doc: positional order, "If a key is not found, the positional record will be nil". Needs a `BatchPolicy` (added to `store.Policies.Batch`, same total timeout as reads). Behavior with a mix of present and missing keys: unverified until spike. |
| 16 | `UPDATE_ONLY` / `CREATE_ONLY` | confirmed | constants are package-level `as.UPDATE_ONLY`, `as.CREATE_ONLY` on `WritePolicy.RecordExistsAction`. Source docs: `UPDATE_ONLY` "Fail if record does not exist", `CREATE_ONLY` "Fail if record exists". `KEY_EXISTS_ERROR` is documented for create-only on an existing record. |
| 17 | Result code for `UPDATE_ONLY` on a missing record | unverified | the source does not state it. `KEY_NOT_FOUND_ERROR` is documented as "retrieving, touching or replacing a record that doesn't exist". Expected but not assumed: spike prints the observed code. |
| 18 | No-fail flag on remove ops | confirmed (answers section 15) | `MapWriteFlagsNoFail` exists but only as a flag of `MapPolicy` for put operations. None of the remove ops takes a flag or policy, so there is no no-fail style flag for remove-by-rank. |

Neither of the two "signature note" items is a wrong name; none of the names in the
step 3 brief turned out to be wrong. The one real consequence for the plan: the plan's
trim idea works without a count (`RemoveByRankRangeOp` from -20 inverted), but only the
spike can tell whether it errors on short maps.
