# Hosted OpenCode baseline

Measured on Linux amd64 on 23 December 2026. The baseline uses AgentZ `336a0a30` with the OpenCode
contract and benchmark changes, before extracting chat dispatch. Use the same commands, fixtures and
CPU setting on each revision.

## Contracts and authorization

Run `go test ./hack/openapi ./internal/gateway -run 'Test(Gateway|OpenCode)'` from the repository
root. Run the OpenCode generation steps in the Makefile twice and compare the merged YAML, native
matcher and Go clients. The runtime and generator read the exact plugin release from
`opencode/config/package.json`. The generator checks the web client and the entire upstream schema
digest. Review the argument, response, error and capability changes before updating that digest.
Keep the two external session references in `openapi/base.yaml` on the same release.

The [inventory](../openapi/operations.yaml) classifies 211 management and 193 native IDs at the
baseline. Later operations need their own entries. Classes describe execution and connectivity. They
confer no access. AgentZ excludes native pairing and server connect. The manual route check covers
both listeners, the inference aliases and model suffixes, preflights, MCP, step signing and Studio
callbacks. Watch endpoints retain their owner's classification. The native event stream, PTY
upgrades, client MCP, browser tunnel and machine link require stream handling.

[The client tests](../../internal/gateway/opencode_routes_test.go) exercise all 42 reviewed
operations over prefixed and dedicated Basic auth with a synthetic upstream. A successful request
here means the gateway reached the intended native path. OpenCode still checks input, flags, origin,
permissions and tickets.

| Operations                                                                            | Current handling and constraint on remote execution                                                                                                                                                                                   |
| ------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| credential.list                                                                       | Agent use permits listing. The native response contains values. Keep customer credentials out of this store and response.                                                                                                             |
| credential.create, integration.connect.key                                            | Basic denied. Native accepts raw values. Require separate credential custody before any customer integration.                                                                                                                         |
| credential.update, credential.activate, credential.remove                             | Basic denied. Respect label, selection and revocation semantics for the specific binding.                                                                                                                                             |
| integration.connect.external, integration.command.connect, integration.oauth.connect  | Basic denied. Authorize the method and attempt at the target. Keep answers and tokens local.                                                                                                                                          |
| integration.command.status, integration.oauth.status                                  | Basic denied. Require secret read access and bind the status to the originating attempt.                                                                                                                                              |
| integration.command.cancel, integration.oauth.cancel, integration.oauth.complete      | Basic denied. Scope cancellation or completion to the attempt. Never replay a code.                                                                                                                                                   |
| experimental.integration.wellknown.add, experimental.mcp.add, experimental.mcp.remove | Basic denied. Discovery, config with headers and removal require the corresponding secret authority.                                                                                                                                  |
| experimental.mcp.connect, experimental.mcp.disconnect                                 | Agent use. Resolve an existing server name locally with target egress policy.                                                                                                                                                         |
| experimental.mcp.client.token, experimental.mcp.client                                | Agent use. Leave token preflight, origin and socket checks to the native service.                                                                                                                                                     |
| debug.heapDump, debug.location.list, debug.location.evict                             | Agent use. Dumps can contain secrets and must stay local. List and evict only within the agent.                                                                                                                                       |
| experimental.config.update                                                            | Agent use. The release accepts only a shell selection.                                                                                                                                                                                |
| experimental.automation.list, get, create, pause, resume, delete                      | Agent use. Preserve native feature denials. Create and resume can start autonomous work. Pause and deletion do not prove settlement.                                                                                                  |
| experimental.machine.list, add, link, remove                                          | Agent use. Preserve feature gating, pairing policy, peer identity and egress limits. Link is duplex.                                                                                                                                  |
| experimental.space.sync, subscribe, unsubscribe, write, reset                         | Agent use. Bind subscriptions to the event stream. Keep content local and invalidate cursors on reset.                                                                                                                                |
| experimental.browser.tunnel, rpc.call                                                 | Agent use. The browser requires native session, ticket and target checks. Only the packaged goal read and ten browser methods are admitted. OpenCode validates their arguments. Unknown domains and methods get the native 400 error. |

The existing native secret API is a **parity conflict**. A permitted Hosted call is insufficient
authority to forward customer credentials or native tokens. These checks do not implement remote
custody, a worker transport or authenticated browser flows.

## Process restart

Run `bun hack/opencode/restart.mjs` with the pinned OpenCode on PATH and the dependencies installed
in `opencode/config`. The probe uses a disposable home, a loopback model and gateway, synthetic
credentials and the plugins in this checkout.

One direct queued prompt triggers two model requests around an authenticated `list_workflows` call.
Each of two hard restarts triggers another model request before the first readiness check. AgentZ
sends no additional prompt. Removing both token paths leaves only the local tools. The probe also
checks that an unauthenticated plugin read returns 401 and that OpenCode returns a synthetic key
when listing credentials stored directly in its disposable home. It uses neither a Kubernetes volume
nor a real provider.

## Gateway workload

```sh
go test -c -o /tmp/hosted.test ./internal/gateway
/usr/bin/time -v /tmp/hosted.test -test.run='^$' \
  -test.bench='Benchmark(ChatInputDelivery|OpenCodeEventAuth|AgentWatchFanout)$' \
  -test.cpu=4 -test.benchmem -test.benchtime=1s -test.count=5
```

Go 1.27.4, 8 shared Xeon Gold 6148 vCPUs, 30.3 GiB RAM, GOMAXPROCS 4. Each case ran in isolation
within the test process, five times for at least one second per sample. Concurrent builds on the
host affected timing. The table reports the median and range of five run means. All 20 samples
passed. The process used 15.54 s user and 0.78 s system CPU, 30.46 s elapsed and 102,592 KiB peak
RSS.

| One iteration                                                                        | Median (range)         | Median allocated bytes | Boundary calls                        |
| ------------------------------------------------------------------------------------ | ---------------------- | ---------------------: | ------------------------------------- |
| Authorize a signed-in owner for one agent's event stream                             | 37.19 µs (25.97–42.61) |                  6,746 | 3 SQL, 1 Kubernetes                   |
| Publish one unrelated namespace event to a registry with four active streams         | 60.79 ns (48.52–207.0) |                      0 | None                                  |
| Delete then republish one matching agent, waiting for four streams after each change | 1.91 ms (1.03–5.40)    |                 78,498 | 12 SQL, 4 Kubernetes, 5,480 SSE bytes |
| Check one queued user input with no pending steps and save sending state             | 2.10 ms (1.67–3.04)    |                 13,222 | 1 SQL, 4 parallel native HTTP calls   |

The fixtures use in-memory SQL and Kubernetes substitutes, an HTTP responder with 1 ms latency and
in-process SSE recorders. Chat measures preflight and the sending transition. It excludes queue
wait, cold wake, inference and model streaming. Use a deployed workload for network, database,
pod-level resource usage and end-to-end comparisons.
