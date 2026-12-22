---
name: workflow-scheduler
description:
  Use when someone wants work to run later or repeatedly, such as a digest, a watch or a reminder,
  or wants to change, pause or delete a schedule.
license: Apache-2.0
compatibility: opencode
metadata:
  source: bundled-defaults
  domain: core
---

# Workflow scheduler

A schedule runs a prompt, or a saved workflow, unattended: by cron, or once at a set time. A prompt
is saved as a one-step workflow named after the schedule, so one `create_workflow_schedule` call
turns most requests into a working schedule.

## Create a schedule

1. When the conversation suggests similar work is already scheduled, check `list_workflow_schedules`
   and change that schedule rather than adding a second one.
2. Write the prompt for someone who never saw this conversation: what to check or do, the sources by
   service and name (such as "the golang/go GitHub repository"), and what to report in what shape.
   Write conditions such as "only when something changed" into the prompt: each run compares against
   the previous run's observation and stays quiet when nothing meets them. Give `workflow_name`
   instead for a saved workflow built with the `workflow-creator` skill.
3. When every run would redo the same fiddly fetching, parsing or calculation, such as paging
   through an API and computing statistics, first write a script in your home that does it, run it
   once to check its output, and have the prompt run it by its absolute path.
4. Take the timing from the request, in the person's time zone. Daily means every day. When the time
   is missing, pick a sensible one and say which. A single moment, such as "at 5pm" or "tomorrow at
   9am", is a one-off: give `run_at` as a local date and time.
5. Results come back to this conversation, and so does every failure or skipped run. Choose the
   first run from the kind of work:
   - Digests, checks and watches, including "tell me when": `run_now`, so the person sees real
     output now and later runs have a baseline.
   - Reminders: no `run_now`. The run's final message is the reminder.
   - Output that goes elsewhere, such as a dashboard: write "report only problems" into the prompt,
     and set `run_now` when the output should exist now.
6. Confirm in one or two sentences: what will run, and the next run as the tool reports it.

Each of these is one call:

- "Every Monday send me a digest of new golang/go issues": name `golang-issues-digest`, prompt "List
  the issues opened in the golang/go GitHub repository since the previous run (on the first run, the
  past week), with number, title, labels and link, grouped by label.", schedule `0 9 * * 1`,
  `run_now`.
- "Remind me tomorrow at 9am to call the dentist": name `dentist-reminder`, prompt "Write a one-line
  reminder to call the dentist.", `run_at` tomorrow's date at 09:00.

## Change, pause or delete

- `update_workflow_schedule` changes only the fields you give, and `paused` stops and resumes runs.
  Give a new `prompt` to change a prompt schedule's work, and revise a workflow with several stages
  through the `workflow-creator` skill. Either change drops the baseline, so the next run reports in
  full rather than only changes.
- Deleting stops a schedule's runs and notifications for good, so delete only when the person asks
  to remove it. Set `confirmed=true` only when they asked in this conversation. Otherwise the tool
  asks them.
