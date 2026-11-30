# OpenCode v1 → v2 release migration

One-off. Run it once per installation during the downtime window of the release that moves every
Agent to OpenCode v2. Delete this directory after that release.

## Run

Prerequisites: `kubectl` (cluster admin), `helm`, `jq`, `curl`, and a `psql` that reaches the
platform database. The Agent image is the release's OpenCode v2 agent image. Pass the same Helm
upgrade arguments you would use for the release after `--`.

```sh
AGENT_IMAGE=public.ecr.aws/k9v9d5v2/agentz/agent:vX.Y.Z \
CHART=./agentz-X.Y.Z.tgz \
PSQL="psql $DATABASE_URL" \
hack/migrations/opencode-v2/migrate.sh migrate -- -f values.yaml
```

| Variable      | Default            | Meaning                                                         |
| ------------- | ------------------ | --------------------------------------------------------------- |
| `AGENT_IMAGE` | required           | OpenCode v2 agent image, for the Jobs and every existing Agent  |
| `CHART`       | required (migrate) | Release chart (directory or package) to upgrade to              |
| `RELEASE`     | `agentz`           | Helm release                                                    |
| `NAMESPACE`   | `agentz-system`    | Release namespace                                               |
| `MANAGER`     | `$RELEASE-manager` | Manager Deployment                                              |
| `PSQL`        | `psql`             | Command that runs SQL from stdin, e.g. `kubectl exec -i … psql` |
| `DEADLINE`    | `3600`             | Seconds each Agent volume Job may run                           |

## Phases

1. `suspend`: record every WorkflowSchedule's `suspend`, suspend them all, and wait until the
   manager has suspended their CronJobs.
2. `stop`: record the manager's replicas, the Helm revision and every Agent's image; scale the
   manager to zero, fence Agent pods, scale every Agent to zero and wait until no Agent pod is left.
   The fence is a ValidatingAdmissionPolicy that denies every new Agent pod, so nothing restarts an
   Agent on an unmigrated or half-upgraded volume. Other pods, such as the manager's package Jobs,
   still run.
3. `migrate`: one Job per Agent volume, all in parallel, offline (no network, no credentials, no
   service account token, no providers, MCP servers or plugins). Each runs `job.sh`:
   - `preflight`: the database is `opencode.db` (an `opencode-stable.db` alone stops the Job), there
     is room for the backup and the migration, and v1's experimental tables are empty. It backs up
     with SQLite's `VACUUM INTO` and validates the backup, only if none exists.
   - `migrate`: OpenCode v2 serves on loopback with a random password, and its v1 migration runs.
     Only the status endpoint's `completed` ends the step.
   - `backfill`: `backfill.sql` restores message attribution and folds attachments back into their
     prompts as the gateway sends them, then the integrity and preservation checks run. The counts
     are the container's termination message.

   A per-Agent report follows. Any failed Agent stops the run before anything else changes.

4. `postgres`: `postgres.sql` resets busy chat sessions, renames preferred tools (`bash`→`shell`,
   `task`→`subagent`, `apply_patch`→`patch`) and keeps the evaluation results in
   `opencode_v1_evaluation_results`.
5. `skipped`: let the live WorkflowRun CRD accept the node phase `Skipped`, then rename every stored
   node phase `Disabled` to `Skipped` through the status subresource. Each patch carries the read
   `resourceVersion`, so one that raced another writer fails; rerun.
6. `crds`: apply the release's CRDs, which no longer accept `Disabled`. No stored WorkflowRun is
   invalid at any point.
7. `release`: `helm upgrade`, restore the manager and point every Agent at `AGENT_IMAGE`. The fence
   lifts only once the manager has reconciled each Agent and its Deployment carries the new image: a
   reconcile that read the Agent before the patch can briefly write the old image back. Then wait
   until every Agent is Ready and rolled out.
8. `resnapshot`: rewrite every stored evaluation transcript from its migrated sessions, read through
   the Agent's v2 API (port-forward and the Agent's OpenCode password). A transcript whose session
   is gone becomes "Transcript unavailable.".
9. `resume`: restore every schedule's recorded `suspend`.

Progress, the recorded states and the reports live in the `opencode-v2-migration` ConfigMap in the
release namespace. A rerun skips finished phases and resumes the current one: every phase is
idempotent, and a finished or running Job is never started again. After fixing a failure, rerun the
same command. A rerun after success changes nothing.

To add a phase, write `phase_<name>` in `migrate.sh` and insert its name into `MIGRATE`.

## Rollback

`migrate.sh rollback` returns to v1 from any point of a migration. It needs `AGENT_IMAGE` (the v2
image runs the restore Jobs) and the state ConfigMap:

1. `suspend` and `stop` as above: no writer is left.
2. `restore`: one Job per recorded Agent volume moves the v2 database aside
   (`opencode.v2-rolled-back.db`), copies the backup to `opencode.db`, and archives the used backup
   (`opencode.v1-backup-restored-<time>.db`).
3. `revert_postgres`: renames preferred tools back and restores the evaluation results.
4. `revert_skipped`: lets the live WorkflowRun CRD accept `Disabled` again and renames stored node
   phases `Skipped` back to `Disabled`. The CRD keeps accepting both.
5. `downgrade`: `helm rollback` to the recorded revision, then the manager, the recorded v1 Agent
   images, the fence and readiness as above.
6. `resume`: restore the recorded schedule states.

Data written on v2 after the cutover is not carried back. Agents created after the cutover were not
recorded: point them at a v1 image by hand. To migrate again later, delete the state ConfigMap and
the `opencode-v2-migration` Jobs first.

## Test

```sh
V1_IMAGE=<v1 agent image> V2_IMAGE=<v2 agent image> hack/migrations/opencode-v2/test.sh [TEST...]
```

`test_skipped` needs no agent images: it runs the `skipped`, `crds` and `revert_skipped` phases
against a bare etcd and kube-apiserver in Docker, with WorkflowRuns stored under the v1 CRD. It
checks after every step that the live CRD accepts every stored node phase, that a rename racing
another writer fails and a rerun finishes it, and that reruns write nothing.

It seeds a v1 database through the v1 API against a fake model (multi-turn chat, workflow-run and
judge permissions, a subagent child, a synthetic message, caller-chosen attributed ids, attachments,
a large session). Then it runs the Job steps in network-less containers and checks ids, parents,
attribution and attachments through the v2 API and the web chat timeline, idempotent reruns, crash
resume, backup integrity, and that only `completed` ends the migration. It also runs the Postgres
and re-snapshot phases against a disposable Postgres and the migrated v2 server, and the rollback.
