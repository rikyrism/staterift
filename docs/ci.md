# Running in CI

No server needed: `staterift check` runs the same checks once and exits.

```yaml
name: drift

on:
  schedule:
    - cron: "0 6 * * *"
  workflow_dispatch:

permissions:
  id-token: write
  contents: read
  issues: write

jobs:
  drift:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - uses: opentofu/setup-opentofu@v2
        with:
          tofu_wrapper: false
      - uses: aws-actions/configure-aws-credentials@v5
        with:
          role-to-assume: arn:aws:iam::123456789012:role/drift-readonly
          aws-region: ap-southeast-1
      - name: Install staterift
        run: |
          curl -fsSL https://github.com/rikyrism/staterift/releases/latest/download/staterift_linux_amd64.tar.gz | tar -xz staterift
      - name: Check
        id: check
        run: |
          set +e
          ./staterift check --config staterift.yaml --format markdown > drift.md
          echo "code=$?" >> "$GITHUB_OUTPUT"
      - name: Open issue on drift
        if: steps.check.outputs.code == '2'
        run: gh issue create --title "Drift detected $(date -u +%F)" --body-file drift.md
        env:
          GH_TOKEN: ${{ github.token }}
      - if: steps.check.outputs.code != '0' && steps.check.outputs.code != '2'
        run: exit 1
```

Use `local` sources pointing at directories in the checked-out repository:

```yaml
stacks:
  - name: prod-network
    source:
      local: envs/prod/network
attribution:
  aws:
    enabled: true
```
