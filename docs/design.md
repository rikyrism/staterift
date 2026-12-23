# staterift — design

## Problem

Infrastructure managed by Terraform or OpenTofu drifts when people change it outside the pipeline (console clicks, CLI hotfixes, scripts). Paid platforms (Spacelift, env0, HCP Terraform, Firefly) detect drift, tell you who caused it and help fix it. Open-source options are single-purpose CLIs with no history, no UI and AWS-only attribution.

staterift is a self-hosted drift detection service: install it with Helm, point it at your stacks, and it tells you what drifted, who changed it and when.

## Scope

v0.1:

- scheduled and on-demand drift checks for Terraform, OpenTofu and Terragrunt stacks
- stacks from a local path or a git repository
- read-only checks: `plan -refresh-only -lock=false`, never `apply`
- findings classified as `modified` (changed outside IaC) or `deleted` (in state, gone from the cloud)
- attribute-level diff with sensitive values masked
- attribution from AWS CloudTrail: actor, event, time, source IP, origin (console, cli, sdk)
- history stored in SQLite
- web UI and JSON API
- Slack and generic webhook notifications on state change only
- Prometheus metrics
- `staterift check` CLI for CI with exit code 2 on drift
- Helm chart, container image, Docker Compose demo against a local AWS mock

Later: GCP, Azure and Huawei attribution, drift cause analysis, event-driven checks, unmanaged resource discovery and codify, remediation pull requests, OPA drift policies, drift cost.

Not planned: running plan/apply for pull requests, stack dependencies, user management. Those belong to Atlantis-style platforms.

## Architecture

```
            ┌──────────────── staterift serve ─────────────────┐
 cron  ───▶ │ scheduler ─▶ runner ─▶ detector ─▶ attributor    │ ──▶ CloudTrail
 UI/API ──▶ │                │           │           │         │
            │                ▼           ▼           ▼         │
            │          source fetch   plan JSON    findings    │
            │          (git/local)   (tofu/tf/tg)     │        │
            │                                         ▼        │
            │                 store (SQLite) ◀── notifier ─────│──▶ Slack / webhook
            │                 metrics /metrics                 │
            └──────────────────────────────────────────────────┘
```

One process, one replica. Checks run as subprocesses with a global concurrency limit and at most one run per stack at a time.

## Detection

1. Fetch the source: `git clone --depth 1 --branch <ref>` into a temp dir, or use the local path.
2. `<tool> init -input=false`
3. `<tool> plan -refresh-only -lock=false -input=false -detailed-exitcode -out=plan.bin`
4. `<tool> show -json plan.bin`
5. Read `resource_drift`. `update` becomes `modified`, `delete` becomes `deleted`.
6. Diff `change.before` and `change.after` into attribute paths. Values under `before_sensitive`/`after_sensitive` are replaced by `(sensitive)`.

Exit code 0 means clean, 2 means drift, anything else is an error stored with the last lines of output.

## Attribution (AWS)

For each `aws_*` finding, candidate identifiers are taken from the resource values: `id`, `arn`, `bucket`, `name`. CloudTrail `LookupEvents` is called with `ResourceName` for each candidate over the window `[last clean run, now]`, capped by `lookback` (default 7 days, CloudTrail holds 90). Events are filtered to write events, and events whose user agent shows Terraform or OpenTofu are skipped since those are the pipeline itself. The newest remaining event wins.

Origin is derived from the user agent: console, aws-cli, sdk, or api. Calls are rate limited to stay under the LookupEvents quota (2 per second per account and region).

Attribution failures never fail a run; the finding is stored without an actor.

## Data model

- `runs`: id, stack, trigger (schedule, manual, api), status (running, clean, drifted, error), started_at, finished_at, error, findings count
- `findings`: run_id, address, type, kind, changes (JSON), actor, event_name, event_time, origin, source_ip

Stacks live in config, not the database.

## Notifications

Sent when the set of drifted addresses of a stack changes: new drift, drift changed, or resolved. A stack that stays drifted with the same resources is quiet.

## Configuration

YAML file (`--config`, default `/etc/staterift/staterift.yaml`) with `${ENV}` expansion for secrets.

```yaml
stacks:
  - name: prod-network
    tool: tofu
    schedule: "0 */6 * * *"
    source:
      git:
        url: https://github.com/acme/infra.git
        ref: main
        path: envs/prod/network
    env:
      AWS_REGION: ap-southeast-1
    args: ["-var-file=prod.tfvars"]
attribution:
  aws:
    enabled: true
    lookback: 168h
notify:
  slack:
    webhookURL: ${SLACK_WEBHOOK_URL}
  webhook:
    url: https://example.com/hooks/drift
server:
  baseURL: https://staterift.example.com
  maxConcurrent: 2
```

## Security

- Read-only by design: no apply, no state writes, `-lock=false`.
- Cloud credentials come from the environment (IRSA, Workload Identity, instance roles); staterift stores none.
- The chart runs as non-root with a read-only root filesystem.
- Optional basic auth on the UI and API; production use should sit behind an authenticating ingress.
- Plan output can contain sensitive data; only masked diffs are stored, never the raw plan.

## Interfaces

- `GET /` stacks overview, `GET /stacks/{name}`, `GET /runs/{id}`
- `POST /stacks/{name}/run` trigger a check
- `GET /api/v1/stacks`, `GET /api/v1/stacks/{name}/runs`, `GET /api/v1/runs/{id}`, `POST /api/v1/stacks/{name}/run`
- `GET /healthz`, `GET /metrics`

Metrics: `staterift_stack_drifted{stack}`, `staterift_stack_findings{stack}`, `staterift_checks_total{stack,status}`, `staterift_check_duration_seconds{stack}`, `staterift_last_check_timestamp_seconds{stack}`.
