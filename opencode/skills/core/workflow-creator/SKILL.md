---
name: workflow-creator
description:
  Use when creating or revising a saved workflow: stages that depend on an earlier stage's outcome,
  or work started on demand with inputs or by webhook. A single task on a schedule needs only
  workflow-scheduler.
license: Apache-2.0
compatibility: opencode
metadata:
  source: bundled-defaults
  domain: core
---

# Workflow creator

A workflow is a saved directed acyclic graph: each node is one stage, each edge one allowed
transition, and branching lives on edges rather than inside node instructions. A run executes the
nodes one at a time in its own session, with nobody watching.

## Build it

1. Sample the real sources or inputs before deciding the stages, so each node's instructions name
   what it actually reads and produces.
2. Save the whole graph with one `create_workflow` call. Give each node concrete `instructions`, a
   `goal` and `done_criteria`. Add `preferred_skills` when a node should load a skill first, and
   `preferred_tools` only when they give real guidance. Put fetching, parsing or calculation that
   every run would redo in a tested script in your home, and name it in the node's instructions.
3. Test it with one real run. When the person wants it scheduled and a run now is fine, schedule it
   through the `workflow-scheduler` skill with `run_now`, and let that first run be the test.
   Otherwise, when a run is safe to repeat, use `start_workflow_run`. Call it working once you have
   read the run's result.

## Graph rules

- The graph is connected and acyclic, with at least one start node and one terminal node.
- Give a node several outgoing edges only when the next stage depends on a decision or outcome. Each
  of those edges needs a non-empty `branch_label` and `condition_summary`. A straight transition has
  both as empty strings.

## Inputs

- Omit `inputs` and `arbitrary_json` when the workflow takes no parameters. Otherwise use one of
  them: typed `inputs` for named scalar parameters, or `arbitrary_json` for one free-form JSON
  payload.
- Each typed input is a schema object with `type` and `required` inside it. Nested objects, arrays
  and other JSON Schema keywords are rejected.
- `arbitrary_json.default_payload` prefills the run form. It is not a fallback at run time.

## Fan-out nodes

A run chooses how to execute each node. When a node splits into independent pieces, such as one per
source, repository or file, and they are numerous, slow or heavy, the run can execute them as
isolated steps, each in its own pod. Cheap uniform pieces run in one local script. The saved graph
stays plain nodes and edges.

- Model a fan-out as one node whose instructions describe a single piece and how to split the work,
  followed by a node that combines the pieces' results.
- Steps see none of the agent's files, including skills under `~/.agents/skills`. Sub-agent steps
  get the skills attached to the agent and its connected apps. Script steps get only the image and
  its packages. Name in the node instructions the script each piece runs, so the run can inline it
  or upload it as a step input.
- Have each piece return a small JSON result or a file, so the combining node reads it directly.

## Revise

- Read the definition with `get_workflow`, then save the whole revised graph with `create_workflow`
  and `replace: true`.
- A locked workflow can be unlocked only by someone with Use access, on the Workflows page, so ask
  them. The lock protects the workflow, so leave it in place rather than deleting or renaming the
  workflow to get around it. The same goes for a name conflict when creating: choose another name,
  or revise the existing workflow if it is the same job.
- When a replacement's inputs no longer fit a schedule's saved inputs, the error names the schedules
  and fields. Fix the definition, or update those schedules' inputs rather than recreating them, so
  they keep their delivery.

## Example

```json
{
  "workflow_name": "repo-triage",
  "title": "Repository triage",
  "summary": "Inspect a reported issue, then route it to a fix or a request for details.",
  "inputs": {
    "issue_url": { "type": "string", "required": true, "format": "uri" }
  },
  "nodes": [
    {
      "name": "intake",
      "instructions": "Read the issue at issue_url and the code it mentions.",
      "goal": "Understand the report.",
      "done_criteria": "The affected code and expected behaviour are known."
    },
    {
      "name": "reproduce",
      "instructions": "Reproduce the reported behaviour with a minimal test.",
      "goal": "Confirm current behaviour.",
      "done_criteria": "The bug is reproduced or ruled out."
    },
    {
      "name": "fix",
      "instructions": "Fix the cause and run the tests.",
      "goal": "Land a verified fix.",
      "done_criteria": "The new test and the existing suite pass."
    },
    {
      "name": "clarify",
      "instructions": "List the details needed to reproduce the issue.",
      "goal": "Unblock reproduction.",
      "done_criteria": "The missing details are listed for the reporter."
    }
  ],
  "edges": [
    { "source": "intake", "target": "reproduce", "branch_label": "", "condition_summary": "" },
    {
      "source": "reproduce",
      "target": "fix",
      "branch_label": "reproduced",
      "condition_summary": "The reported behaviour reproduces."
    },
    {
      "source": "reproduce",
      "target": "clarify",
      "branch_label": "needs-info",
      "condition_summary": "It cannot be reproduced with the information given."
    }
  ]
}
```
