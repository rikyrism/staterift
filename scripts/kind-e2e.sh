#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export KUBECONFIG="${KUBECONFIG_KIND:-$HOME/.kube/kind-staterift}"
NS=staterift
CACHE=/tmp/staterift-plugin-cache
pids=()

cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  if [[ "${KEEP:-0}" != 1 ]]; then
    kind delete cluster --name staterift >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

mkdir -p "$CACHE" && chmod 777 "$CACHE"

echo "==> cluster"
kind get clusters 2>/dev/null | grep -qx staterift || kind create cluster --config test/kind/cluster.yaml --kubeconfig "$KUBECONFIG" >/dev/null
docker build -q -t staterift:dev . >/dev/null
docker build -q --target fakes -t staterift-fakes:dev . >/dev/null
kind load docker-image staterift:dev staterift-fakes:dev --name staterift >/dev/null
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null

echo "==> dependencies"
kubectl -n "$NS" apply -f test/kind/deps.yaml >/dev/null
kubectl -n "$NS" rollout status deploy/moto deploy/fakes --timeout=300s >/dev/null
kubectl -n "$NS" delete job bootstrap --ignore-not-found >/dev/null
kubectl -n "$NS" apply -f test/kind/bootstrap.yaml >/dev/null
kubectl -n "$NS" wait --for=condition=complete job/bootstrap --timeout=1200s >/dev/null
kubectl -n "$NS" logs job/bootstrap -c apply | tail -1

echo "==> helm install"
helm upgrade --install staterift charts/staterift -n "$NS" -f test/kind/values.yaml --wait --timeout 5m >/dev/null
kubectl -n "$NS" get pods

kubectl -n "$NS" port-forward svc/staterift 8080:80 >/dev/null 2>&1 & pids+=($!)
kubectl -n "$NS" port-forward svc/fakes 4566:4566 >/dev/null 2>&1 & pids+=($!)
kubectl -n "$NS" port-forward svc/moto 5055:5000 >/dev/null 2>&1 & pids+=($!)
sleep 3

E2E_EXTERNAL=1 ./scripts/e2e.sh
