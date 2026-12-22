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
