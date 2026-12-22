---
name: skill-creator
description: Use when creating or updating a skill.
license: Apache-2.0
compatibility: opencode
metadata:
  source: bundled-defaults
  domain: core
---

# Skill creator

A skill is a folder at `~/.agents/skills/<skill-name>/` holding a `SKILL.md` and, when needed,
bundled resources. Its `description` is in your context every turn and decides when the skill loads.
Its body is read only after that, each time the skill is used. Write both for another instance of
you: it is already capable, so spend words only on what it would not know, such as the procedure,
the domain's facts and gotchas, and reasons behind non-obvious rules.

## Create or update a skill

1. Collect two or three concrete requests the skill should handle, from the conversation or the
   person. They decide the triggers and the contents.
2. For each request, note what you would otherwise redo every time:
   - code rewritten on each use becomes a script in `scripts/`
   - schemas, API notes or policies to read on demand become files in `references/`
   - templates, images or boilerplate copied into output become files in `assets/`
3. For a new skill, run `agentz skill init <skill-name>`, adding `--resource scripts`,
   `--resource references` or `--resource assets` for each folder it needs. For an existing skill,
   read its files first and edit them in place.
4. Write the resources, and test each script by running it on a real example.
5. Write `SKILL.md`, as below.
6. Run `agentz skill validate ~/.agents/skills/<skill-name>` and fix what it reports.

## Name

Use lowercase letters, digits and single hyphens, in a short verb-led phrase such as `rotate-pdf`.
Normalize a title such as "Plan Mode" to `plan-mode`, and prefix with the tool when that helps it
trigger, such as `gh-address-comments`. The folder has the same name.

## SKILL.md

- Front matter: `name`, and a `description` of at most 1,024 characters saying when to load the
  skill, with one trigger per distinct case, such as "Use when creating or editing Word documents."
  Put what the skill does and how in the body.
- Body: the steps in order, in the imperative, then the reference material they need. Match the
  detail to how fragile the task is: guidance where many approaches work, an exact script where one
  sequence must be followed.
- Keep the body under about 500 lines. Move detail that only some requests need into `references/`,
  one level deep, and link each file from `SKILL.md` with when to read it. Give a reference file
  over 100 lines a table of contents, and for a very large one, the patterns to search it with.
- Keep each fact in one place, either `SKILL.md` or a reference file.
- Include only files the skill uses. A README, changelog or install guide is noise to the agent
  reading it.
