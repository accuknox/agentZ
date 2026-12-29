# General workspace API checks

Run from the repo root with Bun, curl and the web dependencies installed:

```sh
bun hack/parity/inventory.mjs
go test ./internal/gateway ./internal/native ./internal/runtime -run '^Test(OpenCodeReviewedOperations|NativeRegistry|NativeRPCArgumentScope|NativeRejectsSubstitution|InteractiveNativeRestrictions|InteractiveArguments)$'
bun hack/parity/run.ts
```

## Inventory

The inventory reads the original contract and tool list from Git at `336a0a30`, so the checkout must
include that commit. It compares routes, classifications, generated clients, plugins, tools, nested
methods and streams. The Go tests check native dispatch and restrictions. These checks are static
and in-process. A classification does not prove live support.

## Live run

Use a synthetic browser session with admin access to two disposable General workspaces on one
gateway. Set:

- `COOKIE_JAR`: the session's private curl cookie file.
- `WEB_URL`, `GATEWAY_URL` and `ORG_ID`.
- `HOSTED_WORKSPACE` and `BYOC_WORKSPACE`: workspace IDs.
- `HOSTED_MODEL_URL` and `BYOC_MODEL_URL`: OpenAI-compatible base URLs ending in `/v1`.

Use only synthetic endpoints without credentials. Hosted needs a public model URL. The customer
workspace opts into private inference. An HTTP URL opts into unencrypted inference, so use HTTP only
on an isolated test network.

The run checks both placements and cross-workspace isolation. `bun hack/parity/run.ts byoc chat`
runs a subset. The first argument is `both`, `hosted` or `byoc`. The second is `all`, `sandbox`,
`agent`, `credential`, `dashboard`, `tools`, `workflow`, `chat`, `steps`, `stop` or `history`. A
single placement needs only its own workspace ID and model URL and skips isolation checks.

Each run uses fresh names, writes JSON lines and exits nonzero on failure. The operation summary
lists expected denials with their HTTP status. Cleanup uses the original agent creation time and
configuration revisions. An accepted deletion can stay pending on the target, so check the reported
names after an interruption.

The credential scenario writes a file and checks that the same bytes survive each secret change. It
samples agent status around each read, logs transient HTTP errors with request IDs and fails on HTTP
502 even if access recovers. During rollout it accepts HTTP 409 only for `agent_not_ready`.
`readyMs` is the time to the first of three consecutive successful reads with the agent IDLE before
and after. Without an observed interruption it samples for at least 12 seconds.

## Synthetic model

`go run ./hack/parity` serves an unauthenticated `zlab` model on port 8080 under `/v1`. Run it
inside each isolated test network, or build it for a test pod, and use the address each placement
can reach.

- Chat and history expect `Synthetic local response.`, including the period.
- Steps: `AZ25-DAG` triggers one `run_steps` call. Its `produce` script writes `az25-local` to
  `source.txt` and `consume` returns that file. The test checks the run, result, full and resumed
  downloads and the producer log.
- Stop uses a separate batch to test queued edits, stale revision rejection, removal, interruption
  and confirmed cancellation.
- Workflow publishes a suspended schedule and cancels a manual run. A second run uses
  `AZ44-WORKFLOW` to execute the same steps and check both downloads. Deleting that run must
  invalidate its gateway ticket.

These fixtures do not prove real-provider compatibility. Offline scheduling and lost network replies
need separate cluster tests.
