"""Move the management PostgreSQL from an external database to the installer-owned pod.

  sudo python3 installer/relocate_database.py --to managed --plan /root/relocate-plan.json
  sudo python3 installer/relocate_database.py --to managed --apply-reviewed-plan /root/relocate-plan.json

--plan only reads: the installation files, the cluster and the external
database (through the host psql the external-mode installer already requires).
--apply-reviewed-plan accepts only a plan made in the last 30 minutes whose
inputs are unchanged. It creates the managed PostgreSQL 17 pod exactly as a
fresh managed installation renders it, stops the API, dashboard and
maintenance services, copies the database with pg_dump/pg_restore from the
pinned PostgreSQL 17 image, compares every table's row count, then switches the
installation files and starts the services. The external database is only read
and stays available as the rollback. Any failure before the switch starts the
services again on the external database with the original files.
"""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import secrets
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request

sys.path.insert(0, str(Path(__file__).resolve().parent))
import host  # noqa: E402

database = host.database
ETC = Path('/etc/hakopod')
CONFIG = ETC / 'config.json'
MARKER = ETC / 'installation.json'
API_ENV = ETC / 'api.env'
URL = ETC / 'database-url'
RUNTIME_URL = ETC / 'secrets/database-url'
CA = ETC / 'database-ca.pem'
PASSWORD = ETC / 'secrets/postgres-password'
DATA = Path('/var/lib/hakopod/postgres')
BACKUPS = Path('/var/lib/hakopod/backups')
LOCK = Path('/run/lock/hakopod-install.lock')
KUBE = ['/opt/hakopod/tools/kubectl', '--kubeconfig=/etc/hakopod/admin-kubeconfig']
NAMESPACE = 'hakopod-system'
HELPER = 'hakopod-db-relocation'
# Stop writers first; start the API before the services that depend on it.
UNITS = ('hakopod-maintenance', 'hakopod-dashboard', 'hakopod-api')
MANAGED_URL = 'postgresql://hakopod:{}@10.43.0.20:5432/hakopod?sslmode=disable'
RELEASES = 'https://github.com/hakopod/hakopod/releases/download/v{}/SHA256SUMS'
PLAN_LIFETIME = 1800
# Every ordinary and partitioned table outside the system schemas, counted exactly.
COUNT_SQL = r"""SELECT n.nspname || '.' || c.relname, (xpath('/row/c/text()', query_to_xml(
  format('SELECT count(*) AS c FROM %I.%I', n.nspname, c.relname), false, true, '')))[1]::text
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname !~ '^pg_' ORDER BY 1"""
SOURCE_SQL = ("SELECT current_setting('server_version_num') || ' ' || pg_catalog.pg_database_size(current_database()) || ' ' || "
              "(SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace "
              "WHERE c.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_')")


def fail(message):
    raise ValueError(message)


def sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest() if Path(path).exists() else None


def run(args, *, input=None, stdin=None, stdout=subprocess.PIPE, env=None, timeout=120, what='command'):
    """Run without echoing output; report only the tail of stderr, which never holds credentials here."""
    result = subprocess.run(args, input=input, stdin=stdin, stdout=stdout, stderr=subprocess.PIPE, env=env, timeout=timeout)
    if result.returncode:
        detail = [line.strip() for line in result.stderr.decode(errors='replace').splitlines() if line.strip()][-4:]
        fail(what + ' failed' + (': ' + ' | '.join(detail) if detail else ''))
    return result.stdout.decode() if stdout == subprocess.PIPE else ''


def kubectl(*args, **kwargs):
    return run([*KUBE, *args], **kwargs)


def read_object(kind, name, namespace=None):
    args = ['get', kind, name, '--ignore-not-found', '-o', 'json'] + (['-n', namespace] if namespace else [])
    text = kubectl(*args, what='Reading ' + kind + '/' + name)
    return json.loads(text) if text.strip() else None


def source_connection():
    return database.parse_url(database.read_url_file(str(URL)), 'external')


def source_psql(connection, sql, timeout=600):
    env = database.command_environment(connection)
    env['PGAPPNAME'] = 'hakopod-relocation'
    return run(['psql', '-X', '-At', '-v', 'ON_ERROR_STOP=1', '-c', sql], env=env, timeout=timeout,
               what='Reading the external database')


def target_psql(sql, database_name='hakopod', timeout=600):
    return kubectl('exec', '-n', NAMESPACE, 'deployment/postgres', '--', 'psql', '-X', '-At', '-v', 'ON_ERROR_STOP=1',
                   '-U', 'hakopod', '-d', database_name, '-c', sql, timeout=timeout, what='Querying the managed database')


def counts(text):
    result = {}
    for line in text.splitlines():
        name, _, value = line.rpartition('|')
        result[name] = int(value)
    return result


def managed_config(config):
    return dict(config, database_mode='managed', database_url_file='', database_ca_file='')


def render(config, installation, out):
    host.render(managed_config(config), host.architecture(), installation, out)


def artifact_digests(config):
    """The marker fingerprint covers the installed version's server and dashboard archives."""
    names = [f'hakopod_{config["version"]}_linux_{host.architecture()}.tar.gz', f'hakopod_{config["version"]}_dashboard.tar.gz']
    try:
        with urllib.request.urlopen(RELEASES.format(config['version']), timeout=30) as response:
            text = response.read(65536).decode()
    except OSError:
        return None
    sums = dict(reversed(line.split('  ', 1)) for line in text.splitlines() if re.fullmatch(r'[0-9a-f]{64}  \S+', line))
    return {name: sums[name] for name in names} if all(name in sums for name in names) else None


# The objects host.render puts in postgres.json, as scripts/install.sh checks them.
MANAGED_OBJECTS = (('namespace', 'hakopod-system', None), ('persistentvolume', 'hakopod-postgres', None),
                   ('secret', 'postgres', NAMESPACE), ('service', 'postgres', NAMESPACE),
                   ('persistentvolumeclaim', 'postgres', NAMESPACE), ('deployment', 'postgres', NAMESPACE),
                   ('networkpolicy', 'postgres-private', NAMESPACE))


def managed_objects(installation):
    """Existing managed-database objects; each must already belong to this installation."""
    existing = []
    for kind, name, namespace in MANAGED_OBJECTS:
        current = read_object(kind, name, namespace)
        if current is None:
            continue
        if current['metadata'].get('labels', {}).get(host.LABEL) != installation:
            fail('Refusing unrelated Kubernetes object ' + kind + '/' + name)
        existing.append(kind + '/' + name)
    return existing


def make_plan(dump_dir=BACKUPS, fetch_artifacts=True):
    if os.geteuid() != 0:
        fail('Run as root')
    config, marker = json.loads(CONFIG.read_text()), json.loads(MARKER.read_text())
    if not marker.get('completed') or config.get('deployment_mode', 'self-hosted') != 'self-hosted':
        fail('A completed self-hosted installation is required')
    if config.get('database_mode', 'managed') != 'external':
        fail('This installation uses ' + config.get('database_mode', 'managed') + ' database mode; only external can move to managed')
    host.regular(URL, True)
    connection = source_connection()
    version, size, tables = (int(value) for value in source_psql(connection, SOURCE_SQL, timeout=60).split())
    if version >= 180000:
        fail('The external server is PostgreSQL ' + str(version // 10000) + '; the managed pod runs PostgreSQL 17, which cannot restore it')
    existing = managed_objects(marker['id'])
    if not existing and DATA.exists() and any(DATA.iterdir()):
        fail(str(DATA) + ' already holds files that no managed database object owns; inspect and move them first')
    dump_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    free = shutil.disk_usage(dump_dir).free
    if free < 3 * size + (1 << 30):
        fail('Relocation needs %d MiB free under %s for the dump and the new data; %d MiB is free' % ((3 * size + (1 << 30)) >> 20, dump_dir, free >> 20))
    artifacts = artifact_digests(config) if fetch_artifacts else None
    arch = host.architecture()
    resumable = bool(artifacts) and host.fingerprint(config, arch, artifacts) == marker.get('fingerprint')
    return {
        'schema_version': 1, 'kind': 'hakopod-database-relocation', 'created_at': int(time.time()),
        'installation': marker['id'],
        'from': {'mode': 'external', 'host': connection.host, 'port': connection.port, 'database': connection.database,
                 'user': connection.username, 'server_version_num': version, 'size_bytes': size, 'tables': tables},
        'to': {'mode': 'managed', 'image': host.PINS['postgres'], 'data': str(DATA), 'memory_mib': config.get('postgres_memory_mib', 256),
               'node': config['node_name'], 'existing_objects': existing},
        'inputs': {'config': sha256(CONFIG), 'marker': sha256(MARKER), 'database_url': sha256(URL), 'database_ca': sha256(CA)},
        'artifacts': artifacts if resumable else None,
        'steps': ['Create the managed PostgreSQL pod and its static volume as a fresh managed install does',
                  'Stop ' + ', '.join(UNITS) + '; applications keep serving',
                  'pg_dump -Fc from the external database with the pinned PostgreSQL 17 client; pg_restore into the managed database',
                  'Compare every table row count; any difference starts the services again on the external database',
                  'Save the current files, then switch database-url, api.env, config.json and the installation marker',
                  'Start the services and wait for API readiness'],
        'resume': 'installer --resume stays valid' if resumable else
                  'installer --resume will not apply afterwards (the marker fingerprint cannot be recomputed here); upgrades work as before',
        'external_database': 'Only read. It is never changed or deleted and remains the rollback.',
    }


def write_plan(path, plan):
    try:
        output = Path(path).open('x')
    except FileExistsError:
        fail(f'Plan file {path} already exists; remove it or choose another --plan path')
    with output:
        os.fchmod(output.fileno(), 0o600)
        output.write(json.dumps(plan, indent=2) + '\n')


def helper_pod(config, installation):
    return {'apiVersion': 'v1', 'kind': 'Pod', 'metadata': {'name': HELPER, 'namespace': NAMESPACE,
            'labels': {host.LABEL: installation, 'app.kubernetes.io/managed-by': 'hakopod', 'app': HELPER}},
            'spec': {'restartPolicy': 'Never', 'activeDeadlineSeconds': 14400, 'automountServiceAccountToken': False,
                     'nodeSelector': {'kubernetes.io/hostname': config['node_name']},
                     'securityContext': {'runAsUser': 70, 'runAsGroup': 70, 'runAsNonRoot': True, 'seccompProfile': {'type': 'RuntimeDefault'}},
                     'containers': [{'name': 'client', 'image': host.PINS['postgres'], 'command': ['sleep', '14400'],
                                     'securityContext': {'allowPrivilegeEscalation': False, 'capabilities': {'drop': ['ALL']}},
                                     'resources': {'requests': {'cpu': '50m', 'memory': '64Mi'}, 'limits': {'cpu': '1', 'memory': '512Mi'}}}]}}


def dump(connection, config, installation, destination):
    """pg_dump runs in a pinned PostgreSQL 17 pod; credentials arrive on stdin, never in argv or the cluster."""
    kubectl('delete', 'pod', HELPER, '-n', NAMESPACE, '--ignore-not-found', '--wait=true', timeout=120, what='Removing an old client pod')
    kubectl('create', '-f', '-', input=json.dumps(helper_pod(config, installation)).encode(), what='Starting the PostgreSQL 17 client pod')
    try:
        kubectl('wait', '--for=condition=Ready', 'pod/' + HELPER, '-n', NAMESPACE, '--timeout=300s', timeout=320, what='Waiting for the client pod')
        env = database.command_environment(connection)
        # One stdin script carries the CA (as a heredoc) and the libpq settings.
        setup = ''
        ca = Path(env.get('PGSSLROOTCERT', ''))
        if ca.is_file():
            pem = ca.read_text()
            if 'HAKOPOD_CA_END' in pem:
                fail('Unexpected database CA content')
            setup = "cat > /tmp/ca.pem <<'HAKOPOD_CA_END'\n" + pem.rstrip('\n') + '\nHAKOPOD_CA_END\n'
            env['PGSSLROOTCERT'] = '/tmp/ca.pem'
        setup += ''.join('export %s=%s\n' % (key, shlex.quote(value)) for key, value in env.items()
                         if key.startswith('PG') and key != 'PGPASSFILE')
        script = 'set -e; umask 077; f=$(mktemp); cat > "$f"; . "$f"; rm -f "$f"; export PGPASSFILE=/dev/null PGAPPNAME=hakopod-relocation; exec pg_dump --no-password -Fc'
        with open(destination, 'xb') as output:
            os.fchmod(output.fileno(), 0o600)
            run([*KUBE, 'exec', '-i', '-n', NAMESPACE, 'pod/' + HELPER, '--', 'sh', '-c', script], input=setup.encode(), stdout=output,
                timeout=7200, what='pg_dump from the external database')
    finally:
        subprocess.run([*KUBE, 'delete', 'pod', HELPER, '-n', NAMESPACE, '--ignore-not-found', '--wait=false'], capture_output=True, timeout=60)
    with open(destination, 'rb') as check:
        if check.read(5) != b'PGDMP':
            fail('pg_dump did not produce a custom-format archive')


# Newer PostgreSQL minor releases (seen on 16.16) store a pg_attver column option
# that PostgreSQL 17.11 rejects. It is not Hakopod data; drop only that statement.
ATTVER = re.compile(r'ALTER TABLE ONLY \S+ ALTER COLUMN \S+ SET \(pg_attver=[0-9]+\);')


# Staged on the managed volume, outside PGDATA, so pg_restore can seek and no
# command is ever fed a stream it may stop reading (which stalls kubectl exec).
STAGED_DUMP = '/var/lib/postgresql/data/hakopod-relocation.dump'
STAGED_SCHEMA = '/var/lib/postgresql/data/hakopod-relocation-schema.sql'


def restore(source):
    """Schema as filtered SQL, then data and indexes with pg_restore. Returns the dropped option count."""
    # The managed database is not in use until the switch, so it is safe to recreate.
    target_psql('DROP DATABASE IF EXISTS hakopod WITH (FORCE)', 'postgres')
    target_psql('CREATE DATABASE hakopod OWNER hakopod', 'postgres')
    pod = [*KUBE, 'exec', '-n', NAMESPACE, 'deployment/postgres', '--']
    feed = [*KUBE, 'exec', '-i', '-n', NAMESPACE, 'deployment/postgres', '--']
    size = os.path.getsize(source)
    try:
        with open(source, 'rb') as archive:
            # cat always reads to end of input; allow 10 minutes plus 1 second per MiB.
            run([*feed, 'sh', '-c', 'umask 077; cat > ' + STAGED_DUMP], stdin=archive, timeout=600 + (size >> 20),
                what='Copying the dump into the managed pod')
        if run([*pod, 'sh', '-c', 'wc -c < ' + STAGED_DUMP], timeout=60, what='Checking the copied dump').strip() != str(size):
            fail('The dump copied into the managed pod is incomplete')
        schema = run([*pod, 'pg_restore', '--section=pre-data', '--no-owner', '--no-privileges', '-f', '-', STAGED_DUMP],
                     timeout=600, what='Reading the dumped schema').splitlines(keepends=True)
        kept = [line for line in schema if not ATTVER.fullmatch(line.rstrip('\n'))]
        run([*feed, 'sh', '-c', 'umask 077; cat > ' + STAGED_SCHEMA], input=''.join(kept).encode(), timeout=600,
            what='Copying the schema into the managed pod')
        run([*pod, 'psql', '-X', '-q', '-v', 'ON_ERROR_STOP=1', '--single-transaction', '-U', 'hakopod', '-d', 'hakopod', '-f', STAGED_SCHEMA],
            timeout=1800, what='Restoring the schema into the managed database')
        run([*pod, 'pg_restore', '-U', 'hakopod', '-d', 'hakopod', '--section=data', '--section=post-data',
             '--no-owner', '--no-privileges', '--exit-on-error', '--single-transaction', STAGED_DUMP],
            timeout=7200, what='pg_restore of data and indexes into the managed database')
    finally:
        subprocess.run([*pod, 'rm', '-f', STAGED_DUMP, STAGED_SCHEMA], capture_output=True, timeout=60)
    return len(schema) - len(kept)


def owner(path, user, mode):
    account = pwd.getpwnam(user)
    os.chown(path, account.pw_uid, account.pw_gid)
    os.chmod(path, mode)


def units_active():
    return [unit for unit in UNITS if subprocess.run(['systemctl', 'is-active', '--quiet', unit]).returncode == 0]


def start(units):
    for unit in reversed(UNITS):
        if unit in units:
            subprocess.run(['systemctl', 'start', unit], timeout=120)


def api_ready(seconds=120):
    import http.client
    deadline = time.time() + seconds
    while time.time() < deadline:
        try:
            connection = http.client.HTTPConnection('127.0.0.1', 8080, timeout=3)
            connection.request('GET', '/readyz')
            if connection.getresponse().status == 200:
                return True
        except OSError:
            pass
        time.sleep(2)
    return False


SAVED = {CONFIG: 'config.json', MARKER: 'installation.json', API_ENV: 'api.env', URL: 'database-url',
         RUNTIME_URL: 'runtime-database-url', CA: 'database-ca.pem'}


def save_files(directory):
    for path, name in SAVED.items():
        if path.exists():
            shutil.copy2(path, directory / name)


def restore_files(directory):
    for path, name in SAVED.items():
        if (directory / name).exists():
            host.write(path, (directory / name).read_text(), 0o644 if path == CA else 0o600)
    owner(RUNTIME_URL, 'hakopod-api', 0o400)


def rollback_text(directory):
    return ('Rollback to the external database (it was never changed):\n'
            '  sudo systemctl stop hakopod-maintenance hakopod-dashboard hakopod-api\n'
            f'  sudo install -m 0600 {directory}/config.json /etc/hakopod/config.json\n'
            f'  sudo install -m 0600 {directory}/installation.json /etc/hakopod/installation.json\n'
            f'  sudo install -m 0600 {directory}/api.env /etc/hakopod/api.env\n'
            f'  sudo install -m 0600 {directory}/database-url /etc/hakopod/database-url\n'
            f'  sudo install -m 0400 -o hakopod-api -g hakopod-api {directory}/runtime-database-url /etc/hakopod/secrets/database-url\n'
            + (f'  sudo install -m 0644 {directory}/database-ca.pem /etc/hakopod/database-ca.pem\n' if (directory / 'database-ca.pem').exists() else '')
            + '  sudo systemctl start hakopod-api hakopod-dashboard hakopod-maintenance\n'
            'Writes made on the managed database after the switch are not copied back. The managed pod and '
            '/var/lib/hakopod/postgres can stay; remove them only after deciding not to retry.\n')


def apply(plan):
    if plan.get('schema_version') != 1 or plan.get('kind') != 'hakopod-database-relocation' or not isinstance(plan.get('created_at'), int):
        fail('Not a database relocation plan')
    if not 0 <= time.time() - plan['created_at'] <= PLAN_LIFETIME:
        fail('Relocation plan expired: plans are valid for 30 minutes. Prepare and review a fresh plan')
    lock = LOCK.open('a')
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        fail('Another installer, module or upgrade is running; retry when it finishes')
    fresh = make_plan(fetch_artifacts=False)
    for field in ('installation', 'inputs'):
        if fresh[field] != plan[field]:
            fail('The installation changed since the plan was reviewed (' + field + '); prepare and review a fresh plan')
    for field in ('host', 'port', 'database', 'user', 'server_version_num'):
        if fresh['from'][field] != plan['from'][field]:
            fail('The external database changed since the plan was reviewed; prepare and review a fresh plan')
    if fresh['to'] != plan['to']:
        fail('The managed database objects changed since the plan was reviewed; prepare and review a fresh plan')
    config, marker = json.loads(CONFIG.read_text()), json.loads(MARKER.read_text())
    if plan['artifacts'] and host.fingerprint(config, host.architecture(), plan['artifacts']) != marker.get('fingerprint'):
        fail('The reviewed artifact record no longer matches the installation marker; prepare and review a fresh plan')
    installation, connection = marker['id'], source_connection()
    work = BACKUPS / ('relocation-' + time.strftime('%Y%m%d%H%M%S'))
    work.mkdir(mode=0o700, parents=True)
    save_files(work)
    (work / 'ROLLBACK.txt').write_text(rollback_text(work))

    print('1/6 Creating the managed PostgreSQL pod', flush=True)
    if not PASSWORD.exists():
        host.write(PASSWORD, secrets.token_hex(32) + '\n')
    DATA.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chown(DATA, 70, 70)
    with tempfile.TemporaryDirectory(prefix='hakopod-relocate-') as tmp:
        render(config, installation, Path(tmp))
        kubectl('apply', '--server-side', '--field-manager=hakopod-installer', '-f', str(Path(tmp) / 'postgres.json'), what='Applying the managed PostgreSQL objects')
    kubectl('-n', NAMESPACE, 'rollout', 'status', 'deployment/postgres', '--timeout=300s', timeout=320, what='Waiting for the managed PostgreSQL pod')

    active = units_active()
    print('2/6 Stopping ' + (', '.join(active) or 'no running services') + '; applications keep serving', flush=True)
    for unit in active:
        run(['systemctl', 'stop', unit], what='Stopping ' + unit)
    try:
        print('3/6 Copying the database with pg_dump and pg_restore (PostgreSQL 17 client)', flush=True)
        dump(connection, config, installation, work / 'external.dump')
        dropped = restore(work / 'external.dump')
        if dropped:
            print('    left out %d pg_attver column options that PostgreSQL 17 does not accept' % dropped, flush=True)
        print('4/6 Comparing row counts of every table', flush=True)
        before, after = counts(source_psql(connection, COUNT_SQL)), counts(target_psql(COUNT_SQL))
        if before != after or len(before) != plan['from']['tables']:
            differences = sorted(name for name in set(before) | set(after) if before.get(name) != after.get(name))
            fail('Row counts differ for %d of %d tables (first: %s)' % (len(differences), len(before), ', '.join(differences[:5]) or 'table list changed'))
        print('    %d tables, %d rows, identical' % (len(after), sum(after.values())), flush=True)
    except (Exception, KeyboardInterrupt) as error:
        start(active)
        fail(f'{error}. Nothing was switched: the services are running on the external database again. '
             f'The partial managed copy is reset by the next attempt. Details are kept in {work}')

    print('5/6 Switching the installation to the managed database', flush=True)
    try:
        url = MANAGED_URL.format(PASSWORD.read_text().strip()) + '\n'
        host.write(URL, url)
        host.write(RUNTIME_URL, url)
        owner(RUNTIME_URL, 'hakopod-api', 0o400)
        # Only this line differs between external and managed renders; keep the rest as installed.
        lines = [line for line in API_ENV.read_text().splitlines() if not line.startswith('HAKOPOD_MANAGED_POSTGRES=')]
        host.write(API_ENV, '\n'.join(lines + ['HAKOPOD_MANAGED_POSTGRES="true"']) + '\n')
        new_config = managed_config(config)
        host.write(CONFIG, json.dumps(new_config, indent=2) + '\n')
        marker['database_files'] = {str(URL): host.digest(URL), str(RUNTIME_URL): host.digest(RUNTIME_URL)}
        if plan['artifacts']:
            marker['fingerprint'] = host.fingerprint(new_config, host.architecture(), plan['artifacts'])
        host.write(MARKER, json.dumps(marker) + '\n')
        if CA.exists():
            CA.unlink()
    except (Exception, KeyboardInterrupt) as error:
        restore_files(work)
        start(active)
        fail(f'Switching files failed ({error}); the saved files were restored and the services run on the external database.')

    print('6/6 Starting ' + ', '.join(reversed(active)), flush=True)
    start(active)
    if 'hakopod-api' in active and not api_ready():
        fail('The API did not become ready on the managed database. Inspect journalctl -u hakopod-api.\n' + rollback_text(work))
    print('Done. Hakopod now uses the managed PostgreSQL pod. The external database was not changed.')
    print('Saved files, the dump and rollback steps: ' + str(work))
    print(rollback_text(work), end='')


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--to', choices=['managed'], required=True)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--plan', metavar='FILE')
    mode.add_argument('--apply-reviewed-plan', metavar='FILE')
    args = parser.parse_args(argv)
    try:
        if args.plan:
            plan = make_plan()
            write_plan(args.plan, plan)
            print(json.dumps(plan, indent=2))
            print('Review this plan, then within 30 minutes run:\n  sudo python3 ' + sys.argv[0] + ' --to managed --apply-reviewed-plan ' + args.plan)
        else:
            apply(json.loads(Path(args.apply_reviewed_plan).read_text()))
    except (ValueError, OSError, subprocess.TimeoutExpired) as error:
        print('error: ' + str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
