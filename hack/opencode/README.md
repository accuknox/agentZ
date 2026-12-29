# Hosted OpenCode baseline

The baseline is AgentZ `336a0a30` with the OpenCode contract changes, before chat dispatch was
extracted.

## Contracts and authorization

Run `go test ./hack/openapi ./internal/gateway -run 'Test(Gateway|OpenCode)'` from the repo root.
Run the OpenCode generation steps in the Makefile twice and compare the merged YAML, native matcher
and Go clients. The runtime and generator read the exact plugin release from
`opencode/config/package.json`. The generator checks that the web client pins the same release and
that the upstream schema matches a reviewed digest. Review argument, response, error and capability
changes before updating that digest. Keep the two external session references in `openapi/base.yaml`
on the same release.

The [inventory](../openapi/operations.yaml) classifies 211 management and 193 native operations at
the baseline. New operations need their own entries. Classes describe execution and connectivity and
grant no access. AgentZ excludes native pairing and server connect. Watch endpoints keep their
owner's class. The native event stream, PTY upgrades, client MCP, browser tunnel and machine link
need stream handling.

[The client tests](../../internal/gateway/opencode_routes_test.go) call all 42 reviewed operations
over prefixed and dedicated Basic auth against a synthetic upstream. A successful request only shows
that the gateway reached the intended native path. OpenCode still checks input, flags, origin,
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

The native secret API is a **parity conflict**. A permitted Hosted call is not enough authority to
forward customer credentials or native tokens. These checks do not implement remote custody, a
worker transport or authenticated browser flows.

## Process restart

Run `bun hack/opencode/restart.mjs` with the pinned OpenCode on PATH and the `opencode/config`
dependencies installed. The probe uses a disposable home, a loopback model and gateway, synthetic
credentials and the plugins in this checkout. It uses no Kubernetes volume and no real provider.

One queued prompt triggers two model requests around an authenticated `list_workflows` call. Each of
two hard restarts triggers one more model request before the first readiness check, with no extra
prompt from AgentZ. Removing both token paths leaves only the local tools. The probe also checks
that an unauthenticated plugin read returns 401 and that listing credentials returns a synthetic key
stored directly in the disposable home.
