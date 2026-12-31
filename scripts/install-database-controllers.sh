#!/usr/bin/env bash
# Install the managed-database controllers on a self-hosted Hakopod server.
#
#   curl -fsSL https://hakopod.com/scripts/install-database-controllers.sh | sudo bash
#   curl -fsSL https://hakopod.com/scripts/install-database-controllers.sh | sudo bash -s -- --engines postgresql,redis
#
# The controllers come from the installer kit of the Hakopod release that is
# already installed: the kit is downloaded from GitHub and checked against that
# release's SHA256SUMS, and its pinned, digest-locked controller bundle is
# planned and applied with the kit's own managed-databases module. Objects are
# labeled with this installation's id, so re-running is safe and controller
# objects created by anything else are never adopted. Nothing here reads or
# prints Secret contents, creates databases, or restarts K3s.
set -euo pipefail
unset BASH_ENV ENV CDPATH
# Root must not run a program from the current directory: drop relative and empty PATH entries.
clean_path='' rest=$PATH:
while [ -n "$rest" ]; do
  case "$rest" in /*) clean_path=${clean_path:+$clean_path:}${rest%%:*};; esac
  rest=${rest#*:}
done
PATH=${clean_path:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}
export PATH

usage() {
  cat <<'EOF'
Usage: install-database-controllers.sh [--engines LIST] [--check | --plan-only]

  --engines LIST  Comma-separated controllers to install. Default: postgresql.
                  Supported: postgresql, redis, mysql, mongodb, clickhouse.
  --check         Verify the selected controllers the way Hakopod admission
                  does. Changes nothing.
  --plan-only     Download and verify the kit, check capacity, write the
                  reviewed plan under /root and stop.

Run as root on the Hakopod server of a completed self-hosted installation.
EOF
}

die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# Everything runs inside main so a truncated `curl | bash` download never runs part of it.
main() {
engines=postgresql
mode=apply
while [ $# -gt 0 ]; do
  case "$1" in
    --engines) [ $# -ge 2 ] || die '--engines needs a value'; engines=$2; shift 2 ;;
    --engines=*) engines=${1#*=}; shift ;;
    --check) mode=check; shift ;;
    --plan-only) mode=plan; shift ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; die "unknown option: $1" ;;
  esac
done
engines=$(printf '%s' "$engines" | tr ',' ' ')
for engine in $engines; do
  case "$engine" in
    postgresql|redis|mysql|mongodb|clickhouse) ;;
    *) die "unsupported engine '$engine'; choose from postgresql, redis, mysql, mongodb, clickhouse" ;;
  esac
done
[ -n "$engines" ] || die 'select at least one engine'

# Prerequisites --------------------------------------------------------------
[ "$(id -u)" = 0 ] || die 'run as root, for example: curl -fsSL https://hakopod.com/scripts/install-database-controllers.sh | sudo bash'
[ "$(uname -s)" = Linux ] || die 'run this on the Linux Hakopod server'
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported architecture $(uname -m); Hakopod supports amd64 and arm64" ;;
esac
for tool in python3 curl tar flock; do
  command -v "$tool" >/dev/null || die "$tool is required"
done
python3 -I -c 'import sys; sys.exit(sys.version_info < (3, 8))' || die 'python3 3.8 or newer is required'

etc=/etc/hakopod
[ -f "$etc/installation.json" ] && [ -f "$etc/config.json" ] ||
  die "no Hakopod installer installation found in $etc. This script supports servers installed with https://hakopod.com/scripts/installer.sh; see https://hakopod.com/docs/managed-databases/#install-the-database-controllers"
version=$(python3 -I - "$etc" <<'PY'
import json, re, sys
etc = sys.argv[1]
marker = json.load(open(etc + '/installation.json'))
config = json.load(open(etc + '/config.json'))
if not marker.get('completed') or config.get('deployment_mode', 'self-hosted') != 'self-hosted':
    sys.exit('error: a completed self-hosted Hakopod installation is required')
if not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?', str(config.get('version', ''))):
    sys.exit('error: the installed Hakopod version is not recorded in config.json')
print(config['version'])
PY
)

if [ -x /opt/hakopod/tools/kubectl ] && [ -f "$etc/admin-kubeconfig" ]; then
  kube_json='["/opt/hakopod/tools/kubectl","--kubeconfig='"$etc"'/admin-kubeconfig","--request-timeout=15s"]'
elif command -v k3s >/dev/null; then
  kube_json='["k3s","kubectl","--request-timeout=15s"]'
else
  die 'K3s is not installed on this server (neither /opt/hakopod/tools/kubectl nor k3s was found)'
fi
export HAKOPOD_KUBE="$kube_json" HAKOPOD_ENGINES="$engines"
kube() { python3 -I -c 'import json,os,sys; os.execvp(*(lambda k: (k[0], k + sys.argv[1:]))(json.loads(os.environ["HAKOPOD_KUBE"])))' "$@"; }
kube get --raw /readyz >/dev/null 2>&1 || die 'the Kubernetes API is not reachable; check: systemctl status hakopod-k3s'

printf 'Hakopod %s on Linux/%s. Controllers: %s\n' "$version" "$arch" "$engines"

# Download and verify the installed release's installer kit ----------------
# --plan-only keeps the kit under /root so the printed apply command can use it.
if [ "$mode" = plan ]; then
  work="/root/hakopod-database-controllers-$version-$(date +%Y%m%d%H%M%S)"
  mkdir -m 700 "$work"
else
  work=$(mktemp -d /tmp/hakopod-db-controllers.XXXXXX)
  trap 'rm -rf "$work"' EXIT
fi
base="https://github.com/hakopod/hakopod/releases/download/v$version"
kit="hakopod_${version}_installer"
echo "Downloading the Hakopod $version installer kit"
fetch() { curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --retry 3 --max-time 300 "$1" -o "$2"; }
fetch "$base/SHA256SUMS" "$work/SHA256SUMS"
fetch "$base/$kit.tar.gz" "$work/$kit.tar.gz"
python3 -I - "$work" "$kit.tar.gz" <<'PY'
import hashlib, re, sys
work, name = sys.argv[1:]
sums = {}
for line in open(work + '/SHA256SUMS'):
    m = re.fullmatch(r'([0-9a-f]{64})  (\S+)\n?', line)
    if m: sums[m[2]] = m[1]
digest = hashlib.sha256(open(work + '/' + name, 'rb').read()).hexdigest()
if sums.get(name) != digest:
    sys.exit('error: installer kit checksum does not match the release SHA256SUMS')
PY
tar -xzf "$work/$kit.tar.gz" -C "$work" --no-same-owner
bundle="$work/$kit/deploy/database-controllers"
[ -f "$bundle/manifest.json" ] && [ -f "$work/$kit/installer/database_controllers.py" ] ||
  die "the Hakopod $version kit has no database controller bundle; upgrade Hakopod first"
export HAKOPOD_BUNDLE="$bundle" HAKOPOD_INSTALLER="$work/$kit/installer"
python3 -I - <<'PY'
import json, os, sys
files = json.load(open(os.environ['HAKOPOD_BUNDLE'] + '/manifest.json')).get('files', {})
missing = [e for e in os.environ['HAKOPOD_ENGINES'].split() if e + '.json' not in files]
if missing:
    sys.exit('error: the installed Hakopod release does not ship %s; upgrade Hakopod first' % ', '.join(missing))
PY

# Verification: the live controller must match the release bundle, which is
# rendered to pass internal/cluster DatabaseControllerAvailable, and its rollout
# and custom resource API must be available the way admission checks them.
verify() {
  python3 -I - <<'PY'
import json, os, subprocess, sys
kube = json.loads(os.environ['HAKOPOD_KUBE'])
APIS = {
    'postgresql': ['postgresql.cnpg.io/v1/clusters'],
    'redis': ['redis.redis.opstreelabs.in/v1beta2/redis', 'redis.redis.opstreelabs.in/v1beta2/redisclusters'],
    'mysql': ['mysql.oracle.com/v2/innodbclusters'],
    'mongodb': ['mongodbcommunity.mongodb.com/v1/mongodbcommunity'],
    'clickhouse': ['clickhouse.altinity.com/v1/clickhouseinstallations'],
}
def literal_env(container):
    return {e['name']: e.get('value', '') for e in container.get('env', []) if 'valueFrom' not in e}
failed = False
for engine in os.environ['HAKOPOD_ENGINES'].split():
    problems = []
    for api in APIS[engine]:
        group_version, plural = api.rsplit('/', 1)
        if subprocess.run(kube + ['get', '--raw', '/apis/%s/namespaces/default/%s?limit=1' % (group_version, plural)], capture_output=True, timeout=30).returncode:
            problems.append('%s.%s is not listable' % (plural, group_version.split('/')[0]))
    want = [o for o in json.load(open(os.path.join(os.environ['HAKOPOD_BUNDLE'], engine + '.json')))['items'] if o['kind'] == 'Deployment'][0]
    namespace, name = want['metadata']['namespace'], want['metadata']['name']
    result = subprocess.run(kube + ['get', 'deployment', name, '-n', namespace, '-o', 'json'], capture_output=True, timeout=30)
    image = '-'
    if result.returncode:
        problems.append('deployment is missing')
    else:
        d = json.loads(result.stdout)
        s = d.get('status', {})
        if (d['metadata'].get('deletionTimestamp') or s.get('observedGeneration', 0) < d['metadata'].get('generation', 0)
                or s.get('availableReplicas', 0) < 1 or s.get('updatedReplicas', 0) < 1 or s.get('updatedReplicas', 0) != s.get('replicas', 0)
                or s.get('availableReplicas', 0) < s.get('updatedReplicas', 0) or s.get('unavailableReplicas', 0) > 0):
            problems.append('no available current rollout')
        live_pod, want_pod = d['spec']['template'], want['spec']['template']
        image = ', '.join(c['image'] for c in live_pod['spec'].get('containers', []))
        for key, value in want_pod.get('metadata', {}).get('annotations', {}).items():
            if key.startswith('hakopod.io/') and live_pod.get('metadata', {}).get('annotations', {}).get(key) != value:
                problems.append('annotation %s differs from the release' % key)
        for kind in ('containers', 'initContainers'):
            live = {c['name']: c for c in live_pod['spec'].get(kind, [])}
            wanted = want_pod['spec'].get(kind, [])
            if sorted(live) != sorted(c['name'] for c in wanted):
                problems.append('%s differ from the release' % kind)
                continue
            for c in wanted:
                l = live[c['name']]
                if l['image'] != c['image']:
                    problems.append('%s image differs from the release pin' % c['name'])
                if l.get('args') != c.get('args') or l.get('command') != c.get('command'):
                    problems.append('%s arguments differ from the release' % c['name'])
                live_env = literal_env(l)
                for key, value in literal_env(c).items():
                    if live_env.get(key) != value:
                        problems.append('%s setting %s differs from the release' % (c['name'], key))
                limits = l.get('resources', {}).get('limits', {})
                if not limits.get('cpu') or not limits.get('memory'):
                    problems.append('%s has no CPU or memory limit' % c['name'])
    failed |= bool(problems)
    print('  %-10s %-9s %s/%s  %s' % (engine, 'ready' if not problems else 'NOT READY', namespace, name, image))
    for problem in problems:
        print('             - ' + problem)
sys.exit(1 if failed else 0)
PY
}

if [ "$mode" = check ]; then
  verify && echo 'All selected controllers pass the Hakopod admission checks.'
  exit
fi

busy='another Hakopod installer or module is running; retry when it finishes'
install -d -m 0700 /run/hakopod
exec 9>/run/hakopod/install.lock
flock -n 9 || die "$busy"
if [ -d /opt/hakopod/maintenance ] && [ ! -f /opt/hakopod/maintenance/locks.py ]; then
  # The maintenance helper of an earlier release only knows this path, where every user can create files.
  legacy=/run/lock/hakopod-install.lock
  mkdir -p /run/lock
  (umask 077; set -C; : > "$legacy") 2>/dev/null || true
  case "$(stat -c '%u %h %F' -- "$legacy" 2>/dev/null)" in
    '0 1 regular file'|'0 1 regular empty file') ;;
    *) die "$legacy does not belong to root. Check that no Hakopod operation is running, remove it, then retry" ;;
  esac
  exec 8<>"$legacy"
  flock -n 8 || die "$busy"
fi

# Capacity: each controller not yet installed must fit on one eligible node,
# counting requests the way the scheduler does.
python3 -I - <<'PY'
import json, os, re, subprocess, sys
kube = json.loads(os.environ['HAKOPOD_KUBE'])
def get(*args):
    return json.loads(subprocess.run(kube + list(args) + ['-o', 'json'], check=True, capture_output=True, timeout=60).stdout)
UNITS = {'': 1, 'n': 1e-9, 'u': 1e-6, 'm': 1e-3, 'k': 1e3, 'M': 1e6, 'G': 1e9, 'T': 1e12, 'P': 1e15, 'E': 1e18,
         'Ki': 2**10, 'Mi': 2**20, 'Gi': 2**30, 'Ti': 2**40, 'Pi': 2**50, 'Ei': 2**60}
def quantity(value):
    m = re.fullmatch(r'([0-9]*\.?[0-9]+(?:e[+-]?[0-9]+)?)([a-zA-Z]*)', str(value or 0))
    if not m or m[2] not in UNITS:
        sys.exit('error: cannot read the Kubernetes quantity %r' % value)
    return float(m[1]) * UNITS[m[2]]
RES = ('cpu', 'memory')
def requests(pod):
    # Scheduler rule: max(sum of containers, largest init container) plus overhead.
    total = [sum(quantity(c.get('resources', {}).get('requests', {}).get(r)) for c in pod.get('containers', [])) for r in RES]
    for c in pod.get('initContainers', []):
        total = [max(total[i], quantity(c.get('resources', {}).get('requests', {}).get(r))) for i, r in enumerate(RES)]
    return [total[i] + quantity((pod.get('overhead') or {}).get(r)) for i, r in enumerate(RES)]
nodes = {n['metadata']['name']: n for n in get('get', 'nodes')['items']
         if not n['spec'].get('unschedulable') and not any(t.get('effect') in ('NoSchedule', 'NoExecute') for t in n['spec'].get('taints', []))
         and any(c['type'] == 'Ready' and c['status'] == 'True' for c in n['status'].get('conditions', []))}
free = {name: [quantity(n['status']['allocatable'][r]) for r in RES] for name, n in nodes.items()}
for p in get('get', 'pods', '-A')['items']:
    node = p['spec'].get('nodeName')
    if node in free and p.get('status', {}).get('phase') not in ('Succeeded', 'Failed'):
        used = requests(p['spec'])
        free[node] = [free[node][i] - used[i] for i in (0, 1)]
pending = []
for engine in os.environ['HAKOPOD_ENGINES'].split():
    for obj in json.load(open(os.path.join(os.environ['HAKOPOD_BUNDLE'], engine + '.json')))['items']:
        if obj['kind'] != 'Deployment':
            continue
        if subprocess.run(kube + ['get', 'deployment', obj['metadata']['name'], '-n', obj['metadata']['namespace'], '-o', 'name'], capture_output=True, timeout=30).returncode == 0:
            continue
        pod = obj['spec']['template']['spec']
        pending += [(engine, pod.get('nodeSelector', {}), requests(pod))] * obj['spec'].get('replicas', 1)
for engine, selector, need in sorted(pending, key=lambda item: item[2], reverse=True):
    fits = [name for name in free if all(nodes[name]['metadata'].get('labels', {}).get(k) == v for k, v in selector.items())
            and free[name][0] >= need[0] and free[name][1] >= need[1]]
    if not fits:
        where = ' on an %s node' % selector['kubernetes.io/arch'] if 'kubernetes.io/arch' in selector else ''
        sys.exit('error: the %s controller needs %dm CPU and %d MiB unreserved%s, and no ready node has that room. '
                 'Free capacity or add a node, then re-run' % (engine, need[0] * 1000, need[1] / 2**20, where))
    best = max(fits, key=lambda name: free[name])
    free[best] = [free[best][i] - need[i] for i in (0, 1)]
    print('Capacity: %s controller (%dm CPU, %d MiB) fits on node %s' % (engine, need[0] * 1000, need[1] / 2**20, best))
if not pending:
    print('Capacity: the selected controllers are already running')
PY

# Plan and apply with the kit's reviewed module -----------------------------
plan="$work/plan.json"
MODE=$mode PLAN=$plan KIT="$work/$kit" ETC=$etc python3 -I - <<'PY' || die 'controller installation stopped. Objects already applied stay in place; fix the cause above and re-run this command'
import json, os, sys
sys.path.insert(0, os.environ['HAKOPOD_INSTALLER'])
from pathlib import Path
from database_controllers import make_plan, apply_plan, write_plan
# Released kits up to alpha.91 pass this list to kubectl wait and rollout status, where a
# request timeout cuts the watch short. Every call keeps its own process timeout.
kube = [arg for arg in json.loads(os.environ['HAKOPOD_KUBE']) if not arg.startswith('--request-timeout')]
bundle, engines = Path(os.environ['HAKOPOD_BUNDLE']), os.environ['HAKOPOD_ENGINES'].split()
installation = json.load(open(os.environ['ETC'] + '/installation.json'))['id']
try:
    plan = make_plan(bundle, engines, installation, kube)
except ValueError as error:
    print('error: ' + str(error), file=sys.stderr)
    if 'unowned' in str(error):
        print('That object was created outside Hakopod (for example by a hand-applied manifest or a development script).\n'
              'Delete or migrate it after checking no databases depend on it, then re-run. '
              'See https://hakopod.com/docs/managed-databases/#install-the-database-controllers', file=sys.stderr)
    sys.exit(1)
write_plan(Path(os.environ['PLAN']), plan)
new = [r for r in plan['resources'] if r['existing'] is None]
print('Plan: %d objects (%d new, %d already owned by this installation)' % (len(plan['resources']), len(new), len(plan['resources']) - len(new)))
for r in plan['resources']:
    for c in r.get('containers', []):
        print('  %s/%s: %s requests %s limits %s' % (r['identity'][2], r['identity'][3], c['image'], c['resources'].get('requests'), c['resources'].get('limits')))
if os.environ['MODE'] == 'plan':
    print('Plan written to ' + os.environ['PLAN'] + '. Review it, then apply it within 30 minutes with:\n'
          '  cd ' + os.environ['KIT'] + ' && sudo python3 installer/modules.py managed-databases --engines ' + ' '.join(engines) + ' --apply-reviewed-plan ' + os.environ['PLAN'])
    sys.exit(0)
print('Applying; waiting for CRDs and rollouts (up to 4 minutes per controller)')
try:
    result = apply_plan(bundle, plan, kube)
except Exception as error:  # one line; kubectl output is never echoed
    print('error: %s: %s' % (type(error).__name__, error), file=sys.stderr)
    sys.exit(1)
record = Path(os.environ['ETC']) / 'database-controllers.json'
record.write_text(json.dumps(result) + '\n'); record.chmod(0o600)
PY
[ "$mode" = plan ] && exit 0

echo 'Installed controllers:'
verify || die 'a controller did not pass verification; inspect it with: sudo k3s kubectl get pods -A'
echo 'Done. Managed databases for these engines can now be created from the dashboard.'
}
main "$@"
