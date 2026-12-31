#!/usr/bin/env bash
# Run scripts/install-database-controllers.sh against a throwaway K3s cluster.
#
# Starts a private Docker network with a K3s server container and a Debian
# runner that stands in for the Hakopod server (/etc/hakopod marker, admin
# kubeconfig and /opt/hakopod/tools/kubectl, as the release installer lays
# them out). The runner downloads the real installer kit of
# HAKOPOD_TEST_VERSION from GitHub. Everything is removed on exit; no other
# cluster or kubeconfig is used.
set -euo pipefail
version=${HAKOPOD_TEST_VERSION:-0.1.0-alpha.91}
k3s_image=rancher/k3s:v1.35.12-k3s1
runner_image=python:3.12-bookworm
cnpg_image=ghcr.io/cloudnative-pg/cloudnative-pg:1.30.1@sha256:923c267ec29636db3bee20f993d0ec4973fa22998e1adad37da79e4d32b5bc07
here=$(cd "$(dirname "$0")" && pwd)
id=hakopod-dbctl-test-$$
server=$id-k3s
runner=$id-runner

cleanup() { docker rm -f "$server" "$runner" >/dev/null 2>&1 || true; docker network rm "$id" >/dev/null 2>&1 || true; }
trap cleanup EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
pass() { printf 'PASS: %s\n' "$*"; }
on_runner() { docker exec "$runner" "$@"; }
kubectl() { on_runner /opt/hakopod/tools/kubectl --kubeconfig=/etc/hakopod/admin-kubeconfig "$@"; }
install() { on_runner bash /root/install-database-controllers.sh "$@"; }

docker network create "$id" >/dev/null
docker run -d --name "$server" --network "$id" --privileged --tmpfs /run --tmpfs /var/run \
  "$k3s_image" server --tls-san "$server" --disable traefik --disable metrics-server >/dev/null
docker run -d --name "$runner" --network "$id" "$runner_image" sleep infinity >/dev/null

for _ in $(seq 60); do docker exec "$server" test -s /etc/rancher/k3s/k3s.yaml 2>/dev/null && break; sleep 2; done
on_runner mkdir -p /opt/hakopod/tools /etc/hakopod
docker cp "$server:/bin/k3s" - | docker cp - "$runner:/opt/hakopod/tools/"
on_runner mv /opt/hakopod/tools/k3s /opt/hakopod/tools/kubectl
docker exec "$server" cat /etc/rancher/k3s/k3s.yaml | sed "s#https://127.0.0.1:6443#https://$server:6443#" |
  docker exec -i "$runner" sh -c 'umask 077; cat > /etc/hakopod/admin-kubeconfig'
printf '{"id":"test-%s","completed":true}\n' "$$" | docker exec -i "$runner" sh -c 'cat > /etc/hakopod/installation.json'
printf '{"version":"%s","deployment_mode":"self-hosted"}\n' "$version" | docker exec -i "$runner" sh -c 'cat > /etc/hakopod/config.json'
docker cp "$here/install-database-controllers.sh" "$runner:/root/install-database-controllers.sh"
for _ in $(seq 60); do kubectl get nodes 2>/dev/null | grep -q ' Ready' && break; sleep 2; done
kubectl wait --for=condition=Ready node --all --timeout=120s >/dev/null

install --engines nosuch >/dev/null 2>&1 && fail 'unknown engine accepted'
pass 'unknown engine refused'
install --check >/dev/null 2>&1 && fail '--check passed before installation'
pass '--check fails while PostgreSQL controller is missing'

install | tee /dev/stderr | grep -q 'Done.' || fail 'default PostgreSQL install did not finish'
image=$(kubectl -n cnpg-system get deployment cnpg-controller-manager -o jsonpath='{.spec.template.spec.containers[0].image}')
[ "$image" = "$cnpg_image" ] || fail "CNPG image is $image"
kubectl get --raw '/apis/postgresql.cnpg.io/v1/namespaces/default/clusters?limit=1' >/dev/null || fail 'CNPG Cluster CRD is not listable'
owner=$(kubectl -n cnpg-system get deployment cnpg-controller-manager -o jsonpath='{.metadata.labels.hakopod\.com/installation}')
[ "$owner" = "test-$$" ] || fail "deployment owner label is '$owner'"
uid=$(kubectl -n cnpg-system get deployment cnpg-controller-manager -o jsonpath='{.metadata.uid}')
pass 'PostgreSQL controller installed with the pinned image and installation label'

install --check || fail '--check failed after installation'
pass '--check passes after installation'

install >/dev/null || fail 're-run failed'
[ "$(kubectl -n cnpg-system get deployment cnpg-controller-manager -o jsonpath='{.metadata.uid}')" = "$uid" ] || fail 're-run replaced the deployment'
pass 're-run is idempotent'

install --engines postgresql,redis | tee /dev/stderr | grep -q 'Done.' || fail 'Redis install did not finish'
install --engines redis --check >/dev/null || fail 'Redis controller does not pass admission checks'
pass 'Redis controller installed and passes the annotation and timeout checks'

kubectl -n redis-operator set env deployment/redis-operator EXEC_COMMAND_TIMEOUT=5m >/dev/null
kubectl -n redis-operator rollout status deployment/redis-operator --timeout=180s >/dev/null
out=$(install --engines redis --check 2>&1) && fail '--check accepted a changed Redis command timeout'
grep -q 'EXEC_COMMAND_TIMEOUT differs' <<<"$out" || fail "unexpected drift report: $out"
install --engines redis >/dev/null || fail 're-run did not restore the Redis controller'
install --engines redis --check >/dev/null || fail 'Redis controller still differs after re-run'
pass '--check reports drift from the release and a re-run restores it'

out=$(install --plan-only --engines postgresql) || fail '--plan-only failed'
apply_line=$(grep -o 'cd /root/[^ ]* && sudo python3 installer/modules.py .*' <<<"$out") || fail "no apply command printed: $out"
kitdir=$(sed 's#^cd \([^ ]*\) .*#\1#' <<<"$apply_line"); planfile=${apply_line##* }
on_runner test -f "$kitdir/installer/modules.py" || fail '--plan-only removed the kit it points to'
on_runner test -f "$planfile" || fail '--plan-only did not keep the plan'
pass '--plan-only keeps the kit and plan it tells the operator to apply'

kubectl create namespace clickhouse-operator >/dev/null
out=$(install --engines clickhouse 2>&1) && fail 'adopted an unowned namespace'
grep -q 'unowned' <<<"$out" || fail "unexpected refusal: $out"
kubectl -n clickhouse-operator get deployment clickhouse-operator >/dev/null 2>&1 && fail 'applied objects after refusing'
pass 'unowned controller objects are refused before any change'

secret_like=$(install --engines postgresql,redis --check 2>&1 | grep -Eic 'password|token|BEGIN ' || true)
[ "$secret_like" = 0 ] || fail 'output contains secret-like text'
pass 'no secret-like output'
echo 'All installer checks passed.'
