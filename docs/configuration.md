# Configuration

staterift reads one YAML file, `/etc/staterift/staterift.yaml` by default. Override with `--config` or `STATERIFT_CONFIG`. `${VAR}` references are replaced with environment variables, so secrets stay out of the file. An unset variable is an error. Only the `${VAR}` form is replaced.

```yaml
stacks:
  - name: prod-network          # lowercase letters, digits and dashes
    tool: tofu                  # tofu (default), terraform or terragrunt
    schedule: "0 */6 * * *"     # standard cron; omit for manual checks only
    source:
      git:
        url: https://x-access-token:${GIT_TOKEN}@github.com/acme/infra.git
        ref: main               # branch or tag, default main
        path: envs/prod/network
      # local: /stacks/prod-network
    env:                        # extra environment for this stack's commands
      AWS_REGION: ap-southeast-1
      TF_VAR_environment: prod
    args: ["-var-file=prod.tfvars"]   # extra plan arguments

attribution:
  aws:
    enabled: true
    region: ap-southeast-1      # CloudTrail region; default from the environment
    lookback: 168h              # how far back to search, max 2160h (90 days)
    endpoint: ""                # custom CloudTrail endpoint, e.g. LocalStack

notify:
  slack:
    webhookURL: ${SLACK_WEBHOOK_URL}
  webhook:
    url: https://example.com/hooks/drift

server:
  addr: ":8080"
  baseURL: https://staterift.example.com   # used for links in notifications
  dataDir: /data                           # SQLite database and provider cache
  maxConcurrent: 2                         # checks running at the same time
  basicAuth:
    user: admin
    password: ${STATERIFT_PASSWORD}
```

## Sources

- **git**: shallow clone of `ref` on every check. Private repositories work with a token in the URL or with SSH (`git@...`) and a mounted key plus `GIT_SSH_COMMAND`. Credentials are removed from error messages and the UI.
- **local**: a directory already on disk. Commit `.terraform.lock.hcl`: with a lock file the directory can be read-only and is not modified. Without one, `init` creates it there. Terragrunt may also write generated files.

The stack must use a remote backend (S3, GCS, azurerm, HTTP, ...) or a state file reachable from the source directory.

## Attribution

CloudTrail is queried per stack. The region is `AWS_REGION` from the stack `env`, then `attribution.aws.region`, then the environment. IAM, CloudFront and Route 53 are looked up in `us-east-1`. Credentials follow `AWS_PROFILE` or the static `AWS_*` keys in the stack `env`; otherwise the process credentials are used.

A provider that assumes a role into another account in its own `provider` block is not followed: give that stack an `AWS_PROFILE` for the target account, or its changes stay unattributed.

## Webhook payload

```json
{
  "kind": "drift_detected",
  "stack": "prod-network",
  "run_id": 42,
  "url": "https://staterift.example.com/runs/42",
  "findings": [
    {
      "address": "aws_security_group.web",
      "type": "aws_security_group",
      "kind": "modified",
      "changes": [{"path": "ingress[0].from_port", "before": "(none)", "after": "22"}],
      "attribution": {
        "actor": "arn:aws:sts::123456789012:assumed-role/admin/alice",
        "event": "AuthorizeSecurityGroupIngress",
        "origin": "console",
        "source_ip": "203.0.113.10",
        "time": "2026-12-01T10:00:00Z"
      }
    }
  ]
}
```

`kind` is `drift_detected`, `drift_changed` or `drift_resolved`. A stack that stays drifted with the same changes does not send again. A failed notification is retried on the next check.
