#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

API=http://localhost:8080
FAKES=http://localhost:4566
MOTO=http://localhost:5055

cleanup() {
  if [[ "${KEEP:-0}" != 1 && "${E2E_EXTERNAL:-0}" != 1 ]]; then
    docker compose down -v --remove-orphans >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

fail() {
  echo "FAIL: $*" >&2
  [[ "${E2E_EXTERNAL:-0}" == 1 ]] || docker compose logs staterift | tail -30 >&2
  exit 1
}
step() { echo "==> $*"; }

check() {
  local id status
  id=$(curl -fsS -X POST "$API/api/v1/stacks/demo/run" | jq -r .run_id)
  for _ in $(seq 150); do
    status=$(curl -fsS "$API/api/v1/runs/$id" | jq -r .run.status)
    [[ "$status" != running ]] && break
    sleep 2
  done
  echo "$id"
}

record() {
  curl -fsS -X POST "$FAKES/record" -d "$1" >/dev/null
}

auth() {
  echo "Authorization: AWS4-HMAC-SHA256 Credential=test/20260101/us-east-1/$1/aws4_request, SignedHeaders=host, Signature=test"
}

ec2() {
  curl -fsS "$MOTO/" -H "$(auth ec2)" -d "Version=2016-11-15&$1"
}

ssh_rule() {
  ec2 "Action=$1&GroupId=$sg&IpPermissions.1.IpProtocol=tcp&IpPermissions.1.FromPort=22&IpPermissions.1.ToPort=22&IpPermissions.1.IpRanges.1.CidrIp=0.0.0.0/0" >/dev/null
}

tag_bucket() {
  curl -fsS -X PUT "$MOTO/demo-logs?tagging" -H "$(auth s3)" -H "Content-Type: application/xml" -d "<Tagging><TagSet>$1</TagSet></Tagging>" >/dev/null
}

if [[ "${E2E_EXTERNAL:-0}" != 1 ]]; then
  step "starting stack"
  docker compose up -d --build --quiet-pull >/dev/null
fi
for _ in $(seq 120); do
  curl -fsS "$API/healthz" >/dev/null 2>&1 && break
  sleep 2
done
curl -fsS "$API/healthz" >/dev/null || fail "staterift not healthy"

step "baseline check is clean"
id=$(check)
status=$(curl -fsS "$API/api/v1/runs/$id" | jq -r .run.status)
[[ "$status" == clean ]] || fail "baseline status $status: $(curl -fsS "$API/api/v1/runs/$id" | jq -r .run.error)"

step "simulating clickops changes"
sg=$(ec2 "Action=DescribeSecurityGroups&Filter.1.Name=group-name&Filter.1.Value.1=web" | tr -d '\n' | grep -o '<groupId>sg-[^<]*' | head -1 | cut -d'>' -f2)
[[ -n "$sg" ]] || fail "security group not found"
tag_bucket "<Tag><Key>owner</Key><Value>bob</Value></Tag>"
ssh_rule AuthorizeSecurityGroupIngress
record '{"resource":"demo-logs","event_source":"s3.amazonaws.com","event_name":"PutBucketTagging","actor":"arn:aws:sts::123456789012:assumed-role/admin/alice","user_agent":"console.amazonaws.com","source_ip":"203.0.113.10"}'
record "{\"resource\":\"$sg\",\"event_source\":\"ec2.amazonaws.com\",\"event_name\":\"AuthorizeSecurityGroupIngress\",\"actor\":\"arn:aws:iam::123456789012:user/bob\",\"user_agent\":\"aws-cli/2.31.0 Python/3.13\",\"source_ip\":\"198.51.100.7\"}"

step "drift is detected and attributed"
id=$(check)
run=$(curl -fsS "$API/api/v1/runs/$id")
[[ $(jq -r .run.status <<<"$run") == drifted ]] || fail "expected drifted: $run"
[[ $(jq -r .run.findings <<<"$run") == 2 ]] || fail "expected 2 findings: $run"
bucket=$(jq -c '.findings[] | select(.address == "aws_s3_bucket.logs")' <<<"$run")
[[ $(jq -r .attribution.actor <<<"$bucket") == *alice ]] || fail "bucket actor: $bucket"
[[ $(jq -r .attribution.origin <<<"$bucket") == console ]] || fail "bucket origin: $bucket"
jq -e '.changes[] | select(.path == "tags.owner" and .after == "bob")' <<<"$bucket" >/dev/null || fail "bucket diff: $bucket"
sgf=$(jq -c '.findings[] | select(.address == "aws_security_group.web")' <<<"$run")
[[ $(jq -r .attribution.origin <<<"$sgf") == cli ]] || fail "sg origin: $sgf"
jq -e '.changes[] | select(.path == "ingress[0].from_port" and .after == "22")' <<<"$sgf" >/dev/null || fail "sg diff: $sgf"
curl -fsS "$API/runs/$id" | grep -q "alice" || fail "run page missing actor"

step "notification sent once"
hooks=$(curl -fsS "$FAKES/webhook")
[[ $(jq length <<<"$hooks") == 1 && $(jq -r '.[0].kind' <<<"$hooks") == drift_detected ]] || fail "webhooks: $hooks"
check >/dev/null
[[ $(curl -fsS "$FAKES/webhook" | jq length) == 1 ]] || fail "repeat drift should not notify"
curl -fsS "$API/metrics" | grep -q 'staterift_stack_drifted{stack="demo"} 1' || fail "metrics drifted"

step "reverting changes resolves drift"
curl -fsS -X DELETE "$MOTO/demo-logs?tagging" -H "$(auth s3)" >/dev/null
ssh_rule RevokeSecurityGroupIngress
id=$(check)
[[ $(curl -fsS "$API/api/v1/runs/$id" | jq -r .run.status) == clean ]] || fail "expected clean after revert"
[[ $(curl -fsS "$FAKES/webhook" | jq -r '.[-1].kind') == drift_resolved ]] || fail "resolved webhook missing"
curl -fsS "$API/metrics" | grep -q 'staterift_stack_drifted{stack="demo"} 0' || fail "metrics resolved"

echo "PASS"
