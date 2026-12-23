# API

All endpoints return JSON. When basic auth is configured it applies to everything except `/healthz` and `/metrics`.

| Method | Path | Description |
|---|---|---|
| GET | `/api/v1/stacks` | Stacks with their last finished run and whether a check is running |
| GET | `/api/v1/stacks/{name}/runs?limit=50` | Run history, newest first |
| POST | `/api/v1/stacks/{name}/run` | Start a check. `202 {"run_id": 7}`, `409` if one is already running, `404` for an unknown stack |
| GET | `/api/v1/runs/{id}` | A run with its findings |
| GET | `/healthz` | `200 ok` when the database is reachable |
| GET | `/metrics` | Prometheus metrics |

```sh
curl -X POST localhost:8080/api/v1/stacks/prod-network/run
curl localhost:8080/api/v1/runs/7 | jq '.findings[] | {address, who: .attribution.actor}'
```

## Metrics

| Metric | Labels | |
|---|---|---|
| `staterift_stack_drifted` | stack | 1 if the last successful check found drift |
| `staterift_stack_findings` | stack | drifted resources in the last successful check |
| `staterift_checks_total` | stack, status | checks by result: clean, drifted, error |
| `staterift_check_duration_seconds` | stack | check duration histogram |
| `staterift_last_check_timestamp_seconds` | stack | time of the last finished check |
| `staterift_last_check_failed` | stack | 1 if the most recent check failed |
| `staterift_notify_failures_total` | | notifications that could not be sent |
