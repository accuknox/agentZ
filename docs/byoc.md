# How AgentZ runs a workspace on your cluster

Bring your own compute (BYOC) lets a General workspace run on a Kubernetes cluster that you operate.
You still use the AgentZ web app and gateway. The cluster opens the connection to AgentZ. It needs
no public Kubernetes API or inbound route from AgentZ.

Consider a scheduled workflow that finishes while the cluster is offline. The worker can run the
workflow with its local configuration, credentials and storage. It cannot tell whether the person
who requested the notification still has access. AgentZ checks that permission when the result
reaches the control plane. Removing a member blocks delivery to them. The agent's schedule keeps
running.

## Where the state lives

| Question                                      | Authority                                                                                                                              | What a disconnect means                                                                                     |
| --------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------- |
| Who has access? Where does the workspace run? | The control plane stores membership, grants and placement in PostgreSQL.                                                               | Access changes take effect at the gateway. The worker learns about pending restrictions when it reconnects. |
| What configuration is active?                 | The target cluster stores the objects, their Kubernetes UIDs, revisions and readiness.                                                 | The gateway can show the last report. Live reads and ordinary edits need the worker.                        |
| Where are the secrets?                        | The worker stores private keys and credential revisions in its OpenBao installation.                                                   | Local work can use credentials while the services it depends on remain reachable.                           |
| Did a message run?                            | The gateway owns the input queue. The runtime records admission on the cluster. OpenCode keeps the session on the agent's home volume. | The gateway keeps accepted input. A missing reply leaves the outcome unresolved.                            |
| What can Lens show?                           | The control plane indexes reports. The worker observer stores captured detail on its volume.                                           | Indexed history remains searchable. Playback that needs the worker must wait.                               |

## Register a cluster and place a workspace

The operator
[enables the gateway and SPIRE](self-hosting-guide/README.md#let-organizations-connect-their-own-clusters-optional)
and sets `spec.experimental.byoc` on the organization's Tenant. A superadmin registers a cluster.
The registration creates an installation ID bound to the organization. The cluster administrator
[installs the worker](self-hosting-guide/worker.md) with a single-use invitation.

The [worker chart](../deploy/worker) lets the administrator run
[preflight checks](self-hosting-guide/worker.md#check-the-cluster) before starting the manager.
These checks exercise prerequisites such as storage, networking and registry access. The operator
should resolve failures before continuing. A warning can leave an optional feature unavailable. For
example, a worker without Prometheus can run agents but cannot report compute history.

The [enrollment code](../internal/enrollment) checks the initial trust bundle. The connector uses
its persistent identity and SPIRE workload credentials to authenticate to the gateway. The gateway
checks the organization, installation and current enrollment. A rejoin replaces the enrollment for
the same installation. The installation ID, the live connection and the credential encryption key
have different lifetimes.

A connected worker reports readiness and supported operations. The superadmin compares the public
key fingerprint with the cluster's Installation object before approving the key. The administrator
must also allow new placements. A ready cluster can still lack enough free capacity to start an
agent.

When you create a General workspace, the control plane saves its placement. The worker provisions
the workspace namespace. Later requests resolve the stored placement and check the workspace
identity on the target. A resource with the same name on another cluster cannot satisfy a reference.
Organization resources can be inherited only on the same target. Inference pools belong to a
workspace. Coding workspaces stay on Hosted.

Turning off the Tenant flag hides new setup and placement. Existing workspaces keep their target,
and administrators can still manage and remove them.

## How a call reaches the worker

1. The gateway checks the caller's permissions and resolves the target. Hosted calls can use the
   runtime in the gateway process. Remote calls use the
   [typed runtime contracts](../internal/runtime/runtimepb).
2. The [connector](../internal/link/connector.go) opens outbound gRPC connections. It offers
   single-use streams for the gateway to send calls back over. Control operations, interactive work
   and bulk transfers have separate limits. A file transfer cannot take a slot reserved for Stop.
3. The [gateway replica](../internal/link/gateway.go) that accepts the session records its route in
   PostgreSQL. A request landing on another replica can reach the owner through an authenticated
   relay. The owner checks the generation so an old route cannot select a replacement session.
4. The worker checks the requested method and scope before calling the local runtime in the same
   process. The handshake negotiates the link protocol. Each operation also needs a compatible
   contract. An incompatible feature can be unavailable on an otherwise connected cluster.

Before its certificate expires, the connector starts the next set of handshakes while the current
session still serves calls. It then closes the current session and joins with a new generation. A
reconnect can interrupt a stream. Once the gateway hands off a call, the transport cannot infer
whether a missing response means the worker ran it. The operation's own record determines what
AgentZ can safely do next.

## Save a resource and its credentials

For a new resource, the [gateway](../internal/gateway/configuration.go) reserves the operation
before contacting the target. The operation identifies the resource, caller, request and expected
revision. Reusing the operation ID with changed intent fails.

The worker stages an inactive object. The gateway records its Kubernetes UID before requesting
activation. This prevents a delayed approval from activating a new object that reused the name. For
edits, the [worker decision](../internal/runtime/configuration/decision.go) records the result with
the object update. If the reply disappears, recovery can read that decision or close the attempt
against the same predecessor. A late write cannot overtake a successful close.

For a credential, the [browser](../web/features/credentials/seal.ts) encrypts the value for the
approved recipient. The gateway can store and forward the encrypted submission. The worker checks
the descriptor and opens the envelope. The [credential store](../internal/custody/store.go) writes
the secret and receipt together in OpenBao. If acceptance races closure, the first decision wins.
Retirement removes the value and preserves the decision so delayed submissions cannot restore it.

For provider sign-in, the control plane binds the callback to the user and target. The worker
exchanges the authorization code and refreshes tokens. Removing or replacing an MCP sign-in removes
the local credentials. It leaves the provider grant unchanged. The native agent calls services
through the local gateway and authorization components. They enforce policy and add credentials
outside the agent process.

## Follow a chat message through Stop and recovery

The [input queue](../internal/gateway/queue.go) records the request before acknowledging it to the
composer. The request ID lets a caller recover the original receipt after a lost response.
Acceptance means the gateway saved the message. It says nothing yet about model execution.

The dispatcher reserves the next input. The [admission code](../internal/agentexec/admission.go)
checks the target and coordinates the dispatch through a Kubernetes Lease. The dispatch ID and agent
UID distinguish a retry from new work. If the runtime loses the reply from OpenCode, it can look for
the message in the session before deciding what happened.

[Stop](../internal/gateway/conversation_stop.go) records the last dispatch it covers and blocks
conflicting input. If the worker is unreachable, the gateway reports Stop as pending. The agent may
still be running. When contact resumes, AgentZ reconciles the pending Stop with the worker before
allowing a new turn. Check recovered drafts before retrying an unsent message.

## Run steps and deliver results

The local controllers wake the agent, apply the cluster's capacity limits and run workflow steps. A
schedule can start while disconnected if the cluster has the required model, tools and storage. An
integration that needs the control plane still needs connectivity.

The worker retains results for delivery. The control plane checks the current destination and access
before delivering them. For a step that continues a conversation, reserving a queue entry does not
confirm delivery. The [worker](../internal/runtime/stepresults.go) waits for admission to the native
session.

## Read observations after an outage

The [worker observer](../internal/observer/worker.go) saves captured content and its pending index
report together in SQLite. The [receiver](../internal/observer/receive.go) checks the source and
resource identities and stores the index and checkpoint together. If the acknowledgement gets lost,
the worker sends the batch again. The receiver returns the stored checkpoint without duplicating the
events.

Lens can list indexed events without a live worker. Opening a capture requires a fresh access check
and a scoped read of the requested fields. Expired detail, an offline worker and a gap in sampling
have different causes. An empty value cannot stand in for all three. Telemetry sent directly to the
control plane stays there.

The [compute history endpoint](../internal/gateway/compute.go) reads usage without waking an agent.
The gateway saves the last successful series for each agent UID and time range. If the worker
reports a gap, the response can include both the reason and an older series with its observation
time. A new agent that reuses a name cannot inherit that series.

## Upgrade or remove a worker

The cluster administrator controls upgrades. The optional
[update job](self-hosting-guide/worker.md#opt-into-updates) requires cluster administrator rights,
so the chart leaves it off by default. When enabled, it waits for all agents to sleep and installs
the release authorized in the cluster. The control plane cannot select a version or start an
upgrade.

Draining stops new placements. Disconnecting revokes the connection and can leave local work
running. Managed deletion needs a live worker to confirm cleanup against the recorded resource
identities. Rejoin a disconnected cluster to finish that work. Abandonment records that AgentZ
cannot verify local cleanup. It is irreversible.

The [removal procedure](self-hosting-guide/worker.md#remove-a-cluster) covers the Helm release,
persistent volumes and external services that remain under the cluster administrator's control. Use
the [review checklist](byoc-review.md) to exercise the boundaries above.
