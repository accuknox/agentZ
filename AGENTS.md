AgentZ is an open source Kubernetes-native platform for managing and running AI agents.

## Guidelines

- Native-agents never see a credential, egress is default-deny, and tenants stay isolated. If a
  change would weaken any of these, stop and get a human decision first.
- Build for failure. Pods restart, responses get lost, refreshes race. Make operations idempotent
  and safe to retry.
- Fix the root cause. Choose what keeps the codebase coherent in a year over what ships fastest
  today.
- Delete before adding. The best diff is the smallest one that solves the problem: reuse what exists
  and skip speculative options.
- Slop and bad tech decisions bog apps down. Check every change for performance regressions.
- We like ambitious ideas, simple systems, and software that feels obvious. Don't keep complexity
  because it exists or add machinery because it looks impressive. Find the real constraint, then
  fight for the smallest model that makes correct behavior unsurprising. Measure twice, cut once,
  yagni. Fight scope creep and honor the dev's intent.
- Most code changes need no internal doc change. Agents can read the code.
- Avoid comments in most cases. If your code needs a comment to be understood, it would be better to
  rewrite it so it's easier to understand. Comment only for non-obvious rationale, constraints,
  invariants, and critical context that cannot be adequately expressed through code.
- This is NOT the NextJS you know. Read the relevant guide in `web/node_modules/next/dist/docs/`
  before writing any code.
