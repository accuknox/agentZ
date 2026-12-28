# Review and test a BYOC deployment

Start with [how a workspace runs on your cluster](byoc.md). The most important review question is
what happens when a request succeeds on the worker but the reply never reaches the gateway. Check
what the user sees, what proves the outcome and what a retry can do.

## Prepare a review

- [ ] Record the Git revision, image digests, chart versions, cluster versions and enabled flags.
      Keep the deployment under measurement unchanged through the last observation and cleanup.
      Record any difference between the measured build and the candidate.
- [ ] Use a disposable organization with a superadmin and a member. Prepare a Hosted General
      workspace and two General workspaces on the same customer cluster. Use a second installation
      and an unrelated organization for isolation checks. Give test resources the same names on
      different targets.
- [ ] Use synthetic prompts, a private test endpoint with a request counter and disposable
      credentials. Keep invitation contents, tokens, cookies, signed URLs and captured bodies out of
      the review notes.
- [ ] Check both a new database and an upgrade from the previous release. Review the
      [web migrations](../web/db/migrations) and
      [gateway migrations](../internal/gateway/db/migrations) together. Check that existing Hosted
      resources keep their owners and remain usable.

Run these checks from a clean checkout with the development dependencies installed.

```bash
git diff --stat main...HEAD
git diff --check main...HEAD
make generate
git diff --exit-code
make test
make lint
make build
```

Run the [API inventory](../hack/parity/README.md) from a checkout that contains the baseline commit.
The [OpenCode restart check](../hack/opencode/README.md#process-restart) uses synthetic services. It
demonstrates why seeing another model call after a restart does not prove that the gateway
dispatched a second prompt. Check the dispatch ID and the native session together.

```bash
bun hack/parity/inventory.mjs
bun hack/opencode/restart.mjs
```

## Review the changes

- [ ] Trace the workspace and organization IDs from
      [access resolution](../internal/gateway/access.go) through the
      [worker scope check](../internal/runtime/scope.go). Check the target UID at the point of use,
      especially for a workspace or agent recreated with the same name.
- [ ] Follow a save from the [gateway reservation](../internal/gateway/configuration.go) to the
      [worker decision](../internal/runtime/configuration/decision.go). Identify what blocks an old
      edit or delete from affecting a replacement object.
- [ ] Follow a message from [queueing](../internal/gateway/queue.go) through
      [admission](../internal/agentexec/admission.go). Check which component owns a retry before and
      after handoff, and how [Stop](../internal/gateway/conversation_stop.go) fences a late result.
- [ ] Inspect the [manager role](../deploy/kustomize/rbac/role.yaml) against the rendered manager
      permissions in both charts. The worker needs EndpointSlice reads for its local checks. Review
      the worker, observer and optional updater service accounts separately. Check that a native
      agent cannot mount the identity volume, workload socket or provider secrets.

## Exercise the release

- [ ] **Registration**. Follow the [worker installation guide](self-hosting-guide/worker.md).
      Compare the encryption key before approval. Try the invitation again. Only the intended
      installation joins. A used invitation cannot enroll a second worker.
- [ ] **SPIRE rotation**. On a disposable control plane, compare the SPIRE X.509 bundle with the
      public certificate in `spire-server-ca-keys`. Use `spire-server localauthority x509 prepare`
      and `activate` to rotate the intermediate. Confirm the root stays the same, the existing
      worker reconnects, and a second worker enrolls under the new intermediate.
- [ ] **Placement**. Run the [canary](self-hosting-guide/worker.md#run-a-canary). Try to place a
      Coding workspace on the worker. Disable the Tenant flag after setup. Coding stays Hosted. New
      cluster setup disappears. Existing management and cleanup still work.
- [ ] **Isolation**. As a member, open a file, inspect a trace and try to reuse each identifier from
      the other workspace. Try to select an organization resource on another target. The authorized
      reads succeed. Cross-workspace reads and cross-target references fail.
- [ ] **Edits**. Open the same resource twice. Save one edit, then submit the stale revision. Repeat
      a create with the original request ID, then change its body. The first edit survives. A stale
      edit or reused ID with different intent cannot overwrite it. The original request does not
      create a second resource.
- [ ] **Credentials**. Save a synthetic provider key. Exercise the provider, replace the key and
      retire it. Check the agent environment and logs for the synthetic marker. The provider sees
      the expected key. The native agent and logs do not. Replaying the old submission cannot
      restore access.
- [ ] **Network policy**. Call an allowed private endpoint and a destination outside the sandbox
      policy. Check the [Cilium retry setting](self-hosting-guide/worker.md#check-http-retries)
      against the endpoint counter. Only the allowed destination is reachable. Document repeated
      upstream calls separately from repeated AgentZ dispatches.
- [ ] **Chat**. Send a message with an attachment. While the agent works, queue another message,
      edit it and steer a third. Refresh the page. Check the order, author and attachment in the
      session. Each delivered message appears once. The edited draft replaces its earlier contents.
- [ ] **Capacity**. Fill the worker's step quota, then submit another step and release a slot. The
      extra step queues and makes progress when capacity returns. Work in an unrelated workspace
      remains usable.

## Lose the connection and recover

Use a dedicated test installation. Interrupt only the connector's network path to AgentZ.
**Disconnect** in the UI revokes access and requires rejoining, so it exercises a different case.

1. Start a long step and queue a draft. Schedule a workflow with local dependencies. Record the
   message IDs, run ID and destination. Interrupt the connection after the step starts.
2. Request Stop. Expect `503 stop_pending` while the worker is unreachable. Check that a new message
   cannot overtake Stop and that replaying an accepted request returns its original receipt.
3. Check the last reported status and indexed Lens history. Live file reads and worker capture
   playback should report unavailability. Keep working in the Hosted workspace.
4. Revoke the member's access before the scheduled result arrives. Check the worker's run record.
   The agent-owned schedule should still run when its dependencies are available.
5. Restore connectivity. Check that Stop settles, the draft can be recovered and the former member
   receives nothing. Compare the worker's run IDs with the control plane's results. Look for a
   missing or duplicate result. Open a retained capture as an authorized user.
6. Repeat the lost-reply case on a test gateway replica. Compare operation receipts and the endpoint
   counter before resubmitting. An unresolved outcome must stay visible until the authoritative
   record settles it.

## Decide whether to release

- [ ] Record pass, fail or untested for each case. Attach the build identity, timestamps, expected
      result, actual result and sanitized IDs for failures. Treat a missing result as unresolved.
- [ ] Check the final soak counts for lost inputs, duplicates, delivery after revocation, catch-up
      after reconnect and resource growth at steady load. Report clean-window errors separately from
      injected outages. Compare Hosted against its baseline.
- [ ] Separate queue commit from warm admission. For an already running agent, measure from dispatch
      reservation until the control plane saves the admission receipt. Record the full interval from
      input to receipt as well. Exclude cold startup and model response time. Report the p95 and the
      measured round trip for each placement. The proposed p95 goals are under 50 ms for commit and
      one round trip plus 50 ms for admission.
- [ ] Test real subscription sign-in and refresh only with authorized test accounts. Check external
      OAuth callbacks, managed artifacts and media playback separately. A model API key does not
      exercise those paths.
- [ ] Remove test schedules, agents, credentials and workspaces. Follow the
      [removal procedure](self-hosting-guide/worker.md#remove-a-cluster) for disposable
      installations. Verify cleanup before uninstalling the worker. Record any retained storage.
