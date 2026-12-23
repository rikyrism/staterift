<p align="center">
  <img src="docs/assets/logo.svg" width="112" alt="staterift logo">
</p>

<h1 align="center">staterift</h1>

<p align="center">
  Self-hosted drift detection for Terraform and OpenTofu.<br>
  Find ClickOps changes and see who made them.
</p>

<p align="center">
  <a href="https://github.com/rikyrism/staterift/actions/workflows/ci.yml"><img src="https://github.com/rikyrism/staterift/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="MIT license"></a>
  <img src="https://img.shields.io/badge/terraform%20%7C%20opentofu%20%7C%20terragrunt-supported-7B42BC" alt="terraform, opentofu, terragrunt">
</p>

---

Someone edits a security group in the console. Terraform does not know until the next apply, and nobody knows who did it.

staterift runs read-only drift checks on a schedule, shows exactly which attributes changed, and looks up the audit log to tell you **who** most likely changed them, **when** and **how** (console, CLI, SDK). It keeps the history, alerts you when drift changes, and runs in your cluster with `helm install`.

Commercial platforms such as Spacelift, env0 and HCP Terraform offer drift detection in paid plans. staterift is a small open-source service that does only this.

## Features

- **Scheduled and on-demand checks** for Terraform, OpenTofu and Terragrunt stacks from git or a local path
- **Read-only by design**: `plan -refresh-only -lock=false`, never `apply`, never writes state
- **Attribute-level diff** with sensitive values masked
- **Who changed it**: AWS CloudTrail lookup with actor, event, time, source IP and origin (console, cli, sdk); changes made by Terraform itself are ignored
- **Classified findings**: `modified` (changed outside IaC) and `deleted` (in state, gone from the cloud)
- **Web UI and JSON API** with the last 200 runs per stack
- **Notifications** to Slack or any webhook, only when drift appears, changes or resolves
- **Prometheus metrics**, alert rules and a Grafana dashboard in the chart
- **CLI mode** for CI pipelines: exit code `2` on drift, text, JSON or Markdown output
- No stored cloud credentials: uses IRSA, Workload Identity or whatever the environment provides

## Quick start

Try it locally against a mock AWS. Needs Docker, `curl` and `jq`.

```sh
git clone https://github.com/rikyrism/staterift.git && cd staterift
make demo
```

This starts staterift with a demo stack, makes "console" changes to an S3 bucket and a security group, and checks that staterift catches them. Open <http://localhost:8080> to look around, then `make down`.

![run page](docs/assets/run.png)

## Install

### Helm

```sh
helm install staterift oci://ghcr.io/rikyrism/charts/staterift \
  --namespace staterift --create-namespace \
  -f values.yaml
```

```yaml
# values.yaml
serviceAccount:
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/staterift
config:
  stacks:
    - name: prod-network
      tool: tofu
      schedule: "0 */6 * * *"
      source:
        git:
          url: https://x-access-token:${GIT_TOKEN}@github.com/acme/infra.git
          ref: main
          path: envs/prod/network
  attribution:
    aws:
      enabled: true
      region: ap-southeast-1
  notify:
    slack:
      webhookURL: ${SLACK_WEBHOOK_URL}
envFrom:
  - secretRef:
      name: staterift-secrets
serviceMonitor:
  enabled: true
prometheusRule:
  enabled: true
```

The role needs read access to the resources in your stacks, read access to the state backend and `cloudtrail:LookupEvents`. AWS's managed `ReadOnlyAccess` policy is a good starting point; add `kms:Decrypt` if the state bucket uses a customer managed key.

### Docker

```sh
docker run -p 8080:8080 \
  -v $PWD/staterift.yaml:/etc/staterift/staterift.yaml:ro \
  -v staterift-data:/data \
  ghcr.io/rikyrism/staterift
```

The image ships OpenTofu and Terragrunt. For Terraform, extend it and add the `terraform` binary.

### CLI in CI

```sh
staterift check --config staterift.yaml --format markdown
```

Exit code `0` means clean, `2` means drift, `1` means a check failed. See [docs/ci.md](docs/ci.md) for a scheduled GitHub Actions example.

## How it works

```
cron / UI / API ──▶ fetch source ──▶ init + plan -refresh-only ──▶ show -json
                                                                     │
          Slack / webhook ◀── notify on change ◀── store ◀── diff + CloudTrail lookup
```

For each drifted resource staterift takes its identifiers (`id`, `arn`, `name`, `bucket`), queries CloudTrail for successful write events of the matching AWS service since the last clean check, skips events made by Terraform or OpenTofu, and picks the newest one. That is the most likely author, not proof: several people may have touched the resource, and CloudTrail events can arrive up to about 15 minutes late.

Details: [design](docs/design.md) · [configuration](docs/configuration.md) · [API](docs/api.md)

## Related projects

- [tfdrift-falco](https://github.com/higakikeita/tfdrift-falco): real-time detection from audit events through Falco, with a UI and AWS, GCP and Azure support. Choose it if you already run Falco or need alerts within seconds. staterift compares real state through `plan -refresh-only`, so it needs no event pipeline and works with any provider.
- [driftctl](https://github.com/snyk/driftctl): CLI that also finds resources missing from your state.
- [Terrakube](https://github.com/terrakube-io/terrakube) and [OTF](https://github.com/leg100/otf): full Terraform Cloud alternatives. Choose them if you want to run plan and apply there too.

## Roadmap

- [ ] GCP Audit Logs, Azure Activity Log and Huawei Cloud CTS attribution
- [ ] Drift cause analysis: console change vs unapplied commit vs variable change vs provider upgrade
- [ ] Event-driven checks from EventBridge / Event Grid instead of waiting for the schedule
- [ ] Unmanaged resource discovery and codify to a pull request with `import` blocks
- [ ] Remediation: open a PR to match the cloud, or apply with approval
- [ ] OPA policies for drift (ignore, warn, auto-fix)
- [ ] Cost impact of drift with Infracost

## Development

```sh
make test   # unit and integration tests, needs tofu in PATH
make lint
make e2e    # full stack in Docker Compose
```

## License

[MIT](LICENSE)
