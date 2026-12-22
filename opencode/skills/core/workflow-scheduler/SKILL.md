---
name: workflow-scheduler
description:
  Use when scheduling work to run later or repeatedly, such as a digest, a watch or a reminder, or
  when changing, pausing or deleting a schedule.
license: Apache-2.0
compatibility: opencode
metadata:
  source: bundled-defaults
  domain: core
---

# Workflow scheduler

A schedule runs a prompt, or a saved workflow, unattended: by cron, or once at a set time. Each run
sees only its instructions and the previous run's observation. One `create_workflow_schedule` call
turns a request into a working schedule.

## Create a schedule

1. When the conversation suggests similar work is already scheduled, read `list_workflow_schedules`
   and change that schedule instead of adding a second one.
2. Write the prompt for someone who never saw this conversation: what to check or do, the sources
   and accounts by service (such as "the golang/go GitHub repository"), and what to report in what
   shape. Put conditions such as "only if it changed" in the prompt: the run compares against the
   previous observation and stays quiet when nothing meets them. Use `workflow_name` instead only
   for a saved workflow with several stages.
3. Take the timing from the request. Daily means every day. When the time is missing, pick a
   sensible one and say which. "At 5pm" or "tomorrow morning" is a one-off: use `run_at`.
4. Set `subscribe` when the person wants results here: digests, alerts and reminders. Leave it off
   when the output goes elsewhere, such as a dashboard. When that is unclear, ask a yes/no question.
5. Set `run_now` for digests, checks and watches, including "tell me when" requests, so the person
   sees real output and later runs get a baseline. Leave it off for reminders and for side effects
   nobody asked for yet.
6. Confirm in one or two sentences: what will run, the next run as the tool reports it, and where
   results go. The first run's result arrives on its own, so end your turn.

For example, "every Monday send me the new golang/go issues" is one call: name
`golang-issues-digest`, prompt "List the issues opened in the golang/go GitHub repository since the
previous run, with number, title, labels and link, grouped by label.", schedule `0 9 * * 1`,
`subscribe` and `run_now`.

## Change, pause or delete

- `update_workflow_schedule` changes only the fields you give. Set `paused` to stop and resume runs.
- Deleting stops a schedule's runs and notifications for good, so delete only when the person asks
  to remove it. Set `confirmed=true` only when they asked in this conversation; otherwise the tool
  asks them.
