---
name: workflow-results
description:
  Use when a workflow run's result is missing, incomplete or contradicts its evidence, when someone
  asks why a run failed or why they heard nothing, or when auditing or repairing a run.
license: Apache-2.0
compatibility: opencode
metadata:
  source: bundled-defaults
  domain: core
---

# Workflow results

A finished run's notification carries its status, execution session and final message. Answer from
that message when it covers the question. Investigate when it is missing, incomplete or contradicts
its evidence, or when someone asks for an audit.

## Investigate the run

Go only as deep as the question needs, and say which evidence is missing or expired.

1. `get_workflow_run` gives the status, each node's phase and message, what a scheduled run
   observed, whether it stayed quiet, and the execution session. `list_workflow_runs` finds a run,
   and a prompt schedule's workflow has the schedule's name. A run without a session failed before
   it started, so its status message is all the evidence there is.
2. `get_steps` and `artifact_get`, given the run's `run_name`, read its steps: each attempt's
   status, reason, result, exact script or prompt, log, outputs and a sub-agent step's transcript. A
   step name's latest attempt decides its node, and earlier attempts stay readable for comparison.
3. Read the execution transcript when the steps do not explain the result:

   ```sh
   opencode session export --standalone SESSION_ID > /tmp/workflow-SESSION_ID.json
   ```

   Read it with `jq` or file tools. Each `subagent` tool call names its child `sessionID`, which
   exports the same way. Read only the run's session and its descendants, and leave OpenCode's
   database untouched.

## Runs nobody heard about

- A scheduled run that found nothing meeting its reporting condition ends quiet: the run history
  keeps its result and observation, and no notification is sent.
- A skipped run never started, because the previous run was still going, the cluster could not start
  it in time, or a one-off's time had passed when it was changed. Its message gives the times and
  the fix. A streak of skipped runs sends one notice.
- A schedule made in the web UI has no conversation, so its results and failures appear only in the
  run history. `list_workflow_schedules` shows where each schedule's results go.

## Repair

- Repair a workflow created in this conversation within the original task's scope, following any
  standing instructions about repairs. For one created elsewhere or of unclear origin, explain the
  problem and ask before changing it or its scripts, skills or configuration. Scheduling or
  subscribing to a workflow grants no permission to repair it.
- Check for side effects before retrying an interrupted action, because it may have gone through.
- To finish what a failed run left, resolve what blocked it, for example by having the person sign in
  or approve the action in your browser. Then give `start_workflow_run` its name as `continue_run`,
  once, in the conversation that received its result.
- A finished run's steps cannot be redone. Repair the logic they ran: a prompt schedule's prompt
  with `update_workflow_schedule`, or a workflow with several stages through the `workflow-creator`
  skill. Then test it with a new run when a run is safe to repeat.
