#!/usr/bin/env bash
# End-to-end check of installer/relocate_database.py on throwaway infrastructure.
#
# Needs OrbStack on macOS (the `orb` CLI and its Docker engine). It:
#   1. runs PostgreSQL 16 with verified TLS in a Docker container (the "external" database);
#   2. installs Hakopod $FROM in a fresh Debian machine with database_mode=external;
#   3. adds rows, plans and applies the relocation with this checkout's installer/;
#   4. checks API readiness, row counts and that the external database is unchanged;
#   5. runs installer --resume with the new config, then --upgrade to $TO.
# Everything it creates is removed on exit (HAKOPOD_TEST_KEEP=1 keeps it after a failure).
# It never touches another machine or cluster.
set -euo pipefail
from=${HAKOPOD_FROM_VERSION:-0.1.0-alpha.90}
to=${HAKOPOD_TO_VERSION:-0.1.0-alpha.91}
root=$(cd "$(dirname "$0")/.." && pwd)
id=hkreloc$$
vm=$id
pg=$id-pg
work=$(mktemp -d "${TMPDIR:-/tmp}/$id.XXXXXX")
port=$((20000 + $$ % 10000))
# Large enough that the dump (about 20 MB) exceeds the exec stream buffers.
rows=400000

cleanup() {
  status=$?
  if [ "$status" != 0 ] && [ -n "${HAKOPOD_TEST_KEEP:-}" ]; then
    printf 'Kept for inspection: orb machine %s, container %s, files %s\n' "$vm" "$pg" "$work" >&2; return
  fi
  orb delete -f "$vm" >/dev/null 2>&1 || true; docker rm -f "$pg" >/dev/null 2>&1 || true; rm -rf "$work"
}
trap cleanup EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
pass() { printf 'PASS: %s\n' "$*"; }
vmroot() { orb -m "$vm" sudo "$@"; }
external_sql() { vmroot env PGPASSWORD="$password" PGSSLMODE=verify-full PGSSLROOTCERT=/root/relocate-ca.pem psql -X -At -h host.orb.internal -p "$port" -U hakopod_ext -d hakopod -c "$1"; }
managed_sql() { vmroot /opt/hakopod/tools/kubectl --kubeconfig=/etc/hakopod/admin-kubeconfig -n hakopod-system exec deployment/postgres -- psql -X -At -U hakopod -d hakopod -c "$1"; }
ready() {
  for _ in $(seq 90); do
    [ "$(vmroot curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/readyz)" = 200 ] && return 0
    sleep 2
  done
  return 1
}

# External PostgreSQL 16 with a private CA, named as the machine reaches it.
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=relocation-test-ca -keyout "$work/ca.key" -out "$work/ca.crt" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj /CN=host.orb.internal -keyout "$work/server.key" -out "$work/server.csr" 2>/dev/null
printf 'subjectAltName=DNS:host.orb.internal\n' > "$work/san"
openssl x509 -req -in "$work/server.csr" -CA "$work/ca.crt" -CAkey "$work/ca.key" -CAcreateserial -days 2 -extfile "$work/san" -out "$work/server.crt" 2>/dev/null
password=$(openssl rand -hex 24)
docker run -d --name "$pg" -p "$port:5432" -e POSTGRES_USER=hakopod_ext -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=hakopod \
  -v "$work:/tls:ro" postgres:16-alpine sh -c 'install -o postgres -m 0600 /tls/server.key /var/lib/postgresql/server.key &&
    install -o postgres -m 0644 /tls/server.crt /var/lib/postgresql/server.crt &&
    exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/var/lib/postgresql/server.crt -c ssl_key_file=/var/lib/postgresql/server.key' >/dev/null

orb create debian:bookworm "$vm" >/dev/null
# OrbStack machines share one kernel and its swap. Never swapoff (that changes every
# machine); hide swap from the installer and kubelet inside this machine's mount namespace only.
vmroot sh -c 'printf "Filename\tType\tSize\tUsed\tPriority\n" > /run/noswaps && mount --bind /run/noswaps /proc/swaps'
vmroot bash -c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl ca-certificates python3 postgresql-client >/dev/null'
node_ip=$(orb -m "$vm" hostname -I | awk '{print $1}')
node_name=$(orb -m "$vm" hostname)
to_vm() { orb -m "$vm" sudo sh -c "umask 077; cat > $1"; }
to_vm /root/relocate-ca.pem < "$work/ca.crt"
vmroot chmod 0644 /root/relocate-ca.pem
COPYFILE_DISABLE=1 tar -C "$root" --exclude __pycache__ -cf - installer | orb -m "$vm" sudo sh -c 'mkdir -p /root/relocate && tar -C /root/relocate -xf - && mv /root/relocate/installer /root/relocate-installer'
printf 'postgresql://hakopod_ext:%s@host.orb.internal:%s/hakopod?sslmode=verify-full\n' "$password" "$port" | to_vm /root/hakopod-database-url
cat > "$work/install.json" <<EOF
{"schema_version": 1, "version": "$from", "app_domain": "apps.relocate.test", "node_ip": "$node_ip",
 "node_name": "$node_name", "supervisor_host": "$node_ip", "dashboard_mode": "ssh",
 "dashboard_origin": "http://localhost:3000", "dashboard_port": 3000, "tls_cert_file": "", "tls_key_file": "",
 "acme": "off", "acme_email": "", "storage": false, "database_mode": "external",
 "database_url_file": "/root/hakopod-database-url", "database_ca_file": "/root/relocate-ca.pem",
 "install_docker": false, "k3s_memory_mib": 2048, "api_memory_mib": 256, "dashboard_memory_mib": 320,
 "postgres_memory_mib": 256, "max_pods": 50}
EOF
to_vm /root/install.json < "$work/install.json"
vmroot curl -fsSL "https://github.com/hakopod/hakopod/releases/download/v$from/installer.sh" -o /root/installer.sh
vmroot sh /root/installer.sh --version "$from" --config /root/install.json --yes </dev/null || fail "external-mode install of $from failed"
ready || fail 'API not ready after install'
pass "installed $from with an external PostgreSQL 16"

external_sql "CREATE TABLE relocation_probe (id integer PRIMARY KEY, body text NOT NULL); INSERT INTO relocation_probe SELECT g, md5(g::text) || md5((g::bigint * 7919)::text) || md5((g::bigint * 104729)::text) FROM generate_series(1, $rows) g" >/dev/null
before=$(external_sql "SELECT count(*) FROM relocation_probe")

relocate() { vmroot env PYTHONDONTWRITEBYTECODE=1 python3 /root/relocate-installer/relocate_database.py --to managed "$@"; }
plan=$(relocate --plan /root/relocate-plan.json) || fail 'plan failed'
grep -q '"mode": "external"' <<<"$plan" || fail 'plan does not describe the external source'
grep -q 'installer --resume stays valid' <<<"$plan" || fail 'plan cannot keep --resume valid'
grep -qi "$password" <<<"$plan" && fail 'plan printed the database password'
relocate --plan /root/relocate-plan.json >/dev/null 2>&1 && fail 'a second plan overwrote the reviewed file'
pass 'plan is read-only, complete and does not print credentials'

out=$(relocate --apply-reviewed-plan /root/relocate-plan.json 2>&1) || { printf '%s\n' "$out"; fail 'apply failed'; }
printf '%s\n' "$out"
grep -qi "$password" <<<"$out" && fail 'apply printed the database password'
[ "$(vmroot python3 -c 'import json;print(json.load(open("/etc/hakopod/config.json"))["database_mode"])')" = managed ] || fail 'config still external'
grep -q 'HAKOPOD_MANAGED_POSTGRES="true"' <<<"$(vmroot cat /etc/hakopod/api.env)" || fail 'api.env not switched'
vmroot test ! -e /etc/hakopod/database-ca.pem || fail 'unused external CA left in /etc/hakopod'
ready || fail 'API not ready on the managed database'
[ "$(managed_sql 'SELECT count(*) FROM relocation_probe')" = "$before" ] || fail 'probe rows missing after relocation'
[ "$(external_sql 'SELECT count(*) FROM relocation_probe')" = "$before" ] || fail 'external database changed'
pass "relocated $before probe rows plus the schema; API ready; external database unchanged"

relocate --plan /root/relocate-plan-2.json >/dev/null 2>&1 && fail 'a managed installation was planned again'
pass 'a second relocation is refused'

vmroot sh /root/installer.sh --version "$from" --config /etc/hakopod/config.json --resume --yes </dev/null || fail '--resume refused the relocated installation'
ready || fail 'API not ready after --resume'
pass '--resume accepts the relocated installation'

vmroot sh /root/installer.sh --upgrade --version "$to" --yes </dev/null || fail "--upgrade to $to failed"
ready || fail "API not ready after upgrading to $to"
[ "$(vmroot readlink /opt/hakopod/current)" = "releases/$to" ] || fail "current release is not $to"
[ "$(managed_sql 'SELECT count(*) FROM relocation_probe')" = "$before" ] || fail 'probe rows missing after upgrade'
pass "--upgrade to $to succeeds on the managed database"
echo 'All relocation checks passed.'
