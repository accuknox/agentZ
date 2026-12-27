# General workspace API checks

Run from the repo root with Bun, curl and the web dependencies installed. Use a dedicated synthetic
browser session with admin access to two disposable General workspaces on one gateway. Set
`COOKIE_JAR` to the path of its private curl cookie file. Set `WEB_URL`, `GATEWAY_URL`, `ORG_ID`,
`HOSTED_WORKSPACE`, `BYOC_WORKSPACE`, `HOSTED_MODEL_URL` and `BYOC_MODEL_URL`. The workspace
variables are IDs. The URLs for the model are OpenAI-compatible base URLs ending in `/v1`. Use only
synthetic endpoints without credentials. Hosted requires a public destination. The customer
workspace opts into private inference. Supplying an HTTP URL opts into unencrypted inference. Use
HTTP only on an isolated test network.

```sh
bun hack/parity/inventory.mjs
go test ./internal/gateway ./internal/native ./internal/runtime -run '^Test(GatewayRouteCoverage|OpenCodeReviewedOperations|NativeRegistry|NativeRPCArgumentScope|NativeRejectsSubstitution|InteractiveNativeRestrictions|InteractiveArguments)$'
bun hack/parity/run.ts
```

The inventory reads the original contract and tool list from Git at `336a0a30`. Use a checkout that
includes that commit. It compares routes, handling classifications, generated clients, plugins,
tools, nested methods and streams. The Go tests check manual routes, native dispatch and
restrictions. These are static and in-process checks. A classification does not establish live
support.

The live run checks both placements and cross-workspace isolation. Run a subset with
`bun hack/parity/run.ts byoc chat`. The first argument accepts `both`, `hosted` or `byoc`. The
second accepts `all`, `sandbox`, `agent`, `credential`, `dashboard`, `tools`, `workflow`, `chat`,
`steps`, `stop` or `history`. A single placement only needs its own workspace ID and model URL and
omits isolation checks. Each run uses fresh names, writes JSON lines and exits nonzero on failure.
The operation summary includes expected denials, labeled with their HTTP status. Cleanup uses the
original agent creation time and configuration revisions. Accepted deletion can remain pending on
the target. Check the reported names after an interruption.

The credential scenario writes a file and checks that the same bytes survive each secret change. It
samples agent status before and after each read, reports transient HTTP errors with request IDs, and
fails on HTTP 502 even if access recovers. During rollout it accepts HTTP 409 only for
`agent_not_ready`. After a change, `readyMs` measures the first of three consecutive successful
reads bracketed by IDLE. Without an observed interruption, the test samples for at least 12 seconds.

Run `go run ./hack/parity` inside each isolated test network, or build the same binary for a test
pod. It serves an unauthenticated synthetic `zlab` model on port 8080 under `/v1`. Use the address
reachable from each placement. Chat and history expect `Synthetic local response.` including the
period. For steps the fixture responds to `AZ25-DAG` with one `run_steps` call. Its `produce` script
writes `az25-local` to `source.txt` and the dependent `consume` script returns the file content. The
test checks the live run, result, full and resumed downloads and producer log. Stop uses a separate
batch to test queued edits, stale revision rejection, removal, interruption and confirmed
cancellation. Inference fixtures do not establish real-provider compatibility. The workflow check
publishes a suspended schedule and cancels a manual run. A second run uses `AZ44-WORKFLOW` to
execute the same steps and check both downloads. Deleting that run must invalidate its gateway
ticket. Offline scheduling and lost network replies require separate cluster tests.
