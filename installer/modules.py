#!/usr/bin/env python3
"""Enable optional modules on an installer-owned self-hosted cluster."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile
import time

from database_controllers import ENGINES
import locks
import stops

LOCK_FILES = ()
KUBE = ['/opt/hakopod/tools/kubectl', '--kubeconfig=/etc/hakopod/admin-kubeconfig', '--request-timeout=15s']

def documents(text):
    decoder=json.JSONDecoder();items=[]
    while text.strip():
        value,end=decoder.raw_decode(text.lstrip());text=text.lstrip()[end:]
        items.extend(value['items'] if value.get('kind')=='List' else [value])
    return {'apiVersion':'v1','kind':'List','items':items}

def read(*args):
    raw=subprocess.check_output([*KUBE,*args,'-o','json'],timeout=20,text=True)
    return json.loads(raw) if raw.strip() else {}

def run(*args):
    # In its own session, a Ctrl-C in the terminal does not end Helm halfway.
    # It also keeps the installation lock when this process is killed while Helm works.
    helm=args[:1]==(HELM[0],)
    subprocess.run(args,check=True,timeout=240,start_new_session=helm,pass_fds=LOCK_FILES if helm else ())

AGENT=Path('/opt/hakopod/vpn/hakopod-vpn')
UNITS=Path('/etc/systemd/system')
AGENT_UNITS={'hakopod-vpn.service':'''[Unit]
Description=Hakopod private management access agent
After=network-online.target hakopod-k3s.service

[Service]
Type=oneshot
ExecStart=/opt/hakopod/vpn/hakopod-vpn sync
''','hakopod-vpn.timer':'''[Unit]
Description=Keep the Hakopod management firewall and VPN in step with the access policy

[Timer]
OnBootSec=5s
OnUnitActiveSec=10s
AccuracySec=1s

[Install]
WantedBy=timers.target
'''}

def install_vpn_agent(machine=None, agent=AGENT, units=UNITS):
    """Fetch hakopod-vpn for the installed release from its GitHub release,
    verify it against that release's SHA256SUMS, install it and start its timer."""
    import maintenance
    if shutil.which('nft') is None:
        raise ValueError('nft is required: install the nftables package, then run this module again')
    arch={'x86_64':'amd64','aarch64':'arm64'}.get(machine or os.uname().machine)
    if arch is None:raise ValueError('hakopod-vpn is published for x86_64 and aarch64 only')
    version=maintenance.current()
    release=json.loads(maintenance.fetch(maintenance.REPO+'/releases/tags/v'+version,2<<20))
    if not isinstance(release,dict) or release.get('tag_name')!='v'+version:
        raise ValueError('The release for the installed version was not found')
    checksums=maintenance.checksum_map(maintenance.fetch(maintenance.asset_url(release,'SHA256SUMS'),65536))
    root=f'hakopod-vpn_{version}_linux_{arch}'
    with tempfile.TemporaryDirectory(prefix='hakopod-vpn-') as tmp:
        archive=maintenance.download(release,root+'.tar.gz',checksums,Path(tmp),64<<20)
        with tarfile.open(archive,'r:gz') as bundle:
            member=bundle.getmember(root+'/hakopod-vpn')
            if not member.isfile() or member.size>64<<20:raise ValueError('The hakopod-vpn archive is invalid')
            data=bundle.extractfile(member).read()
    agent.parent.mkdir(parents=True,exist_ok=True);agent.parent.chmod(0o755)
    temporary=agent.with_name('.hakopod-vpn.tmp')
    temporary.unlink(missing_ok=True)
    with open(os.open(temporary,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o700),'wb') as out:out.write(data)
    os.chown(temporary,0,0);temporary.chmod(0o755);temporary.replace(agent)
    for name,text in AGENT_UNITS.items():
        (units/name).write_text(text);(units/name).chmod(0o644)
    wireguard=subprocess.run(['modprobe','wireguard'],capture_output=True,timeout=60).returncode==0
    run('systemctl','daemon-reload')
    run('systemctl','enable','--now','hakopod-vpn.timer')
    if not wireguard:
        print('The wireguard kernel module is not available: the firewall, Tailscale, OpenVPN and IPsec work, the WireGuard connector and server do not.')

CONFIG=Path('/etc/hakopod/config.json')
API_ENV=Path('/etc/hakopod/api.env')
HELM=['/opt/hakopod/tools/helm','--kubeconfig=/etc/hakopod/admin-kubeconfig']

INGRESS='hakopod-ingress-kubernetes-ingress'
# The HAProxy settings from before a change that has not finished.
INGRESS_COPY=Path('/var/lib/hakopod/maintenance/haproxy-settings.json')

def release_status(name, namespace, output):
    """The status of an installed Helm release, or '' without one. Plain `helm list` hides interrupted ones."""
    found=json.loads(output([*HELM,'-n',namespace,'list','--all','--filter','^'+name+'$','-o','json'],timeout=60,text=True) or '[]')
    return found[0]['status'] if found else ''

def settle_release(label, name, namespace, run_command, output):
    """Return a release to its last working version if a change of it was cut off. Helm refuses others until then."""
    status=release_status(name,namespace,output)
    if not status:raise ValueError(label+' is not installed by Hakopod on this server')
    if status=='deployed':return
    history=json.loads(output([*HELM,'-n',namespace,'history',name,'-o','json'],timeout=60,text=True) or '[]')
    revisions=[item['revision'] for wanted in ('superseded','deployed') for item in history if item['status']==wanted]
    if not revisions:raise ValueError(label+' was never installed completely (Helm status: '+status+'). Finish the installation first')
    command=[*HELM,'-n',namespace,'rollback',name,str(revisions[-1])]
    print('An earlier change of '+label+' did not finish (Helm status: '+status+'). Returning to the last working version first.',flush=True)
    try:run_command(*command,'--wait','--timeout','3m')
    except (ValueError,subprocess.SubprocessError) as error:
        reason=str(error) if isinstance(error,ValueError) else 'Helm failed'
        raise ValueError(label+' could not return to its last working version: '+reason+'. Retry with: sudo '+' '.join(command)) from None

HAPROXY_UNITS={'us':1,'ms':1000,'s':10**6,'m':60*10**6,'h':3600*10**6,'d':86400*10**6}

def refuse_harmful_annotations(read_json):
    """Stop before HAProxy is replaced if the new pod could not start.

    A rate limit without a usable period makes HAProxy refuse the settings of all applications.
    The running pod keeps its last good settings, but a new one never becomes ready."""
    found=[]
    for item in read_json('get','ingresses','--all-namespaces').get('items',[]):
        notes={key.split('/',1)[1]:value for key,value in (item['metadata'].get('annotations') or {}).items() if key.startswith(('haproxy.org/','haproxy.com/'))}
        period=re.fullmatch(r'([0-9]+)(us|ms|s|m|h|d)?',notes.get('rate-limit-period',''))
        # HAProxy counts in milliseconds up to this number, about 24 days, and refuses its whole configuration above it.
        if notes.get('rate-limit-requests','').strip() and (not period or int(period[1])*HAPROXY_UNITS[period[2] or 'ms']>2147483647000):
            found.append('-n '+item['metadata']['namespace']+' '+item['metadata']['name'])
    if found:
        raise ValueError('HAProxy could not start again, and every application would lose its public traffic: '
            'an Ingress has haproxy.org/rate-limit-requests without a valid haproxy.org/rate-limit-period (up to 24 days). Nothing was changed. '
            'Take the annotation out of the Kubernetes patch of the application, then remove it here:\n'
            +'\n'.join('  sudo '+' '.join(KUBE[:2])+' annotate ingress '+name+' haproxy.org/rate-limit-requests- haproxy.com/rate-limit-requests-' for name in found))

def ingress_state(read_json, *args):
    """The HAProxy settings with Hakopod's own record of them, and the metadata they come from.
    The API refuses settings that do not match that record, so both are always put back together."""
    item=read_json('-n','haproxy-controller','get','configmap',INGRESS,*args)
    meta=item.get('metadata') or {}
    return {'data':item.get('data') or {},
            'annotations':{key:value for key,value in (meta.get('annotations') or {}).items() if key.startswith('hakopod.io/')}},meta

def ingress_revision(state):
    return state['annotations'].get('hakopod.io/proxy-revision')

def ingress_changed(saved, read_json):
    """Whether a person changed the settings after the copy was made and Helm did not overwrite that.
    The API also writes its log format there by itself, so its writes count only with a new revision."""
    state,meta=ingress_state(read_json,'--show-managed-fields')
    last=time.strftime('%Y-%m-%dT%H:%M:%SZ',time.gmtime(INGRESS_COPY.stat().st_mtime))
    writes=[(item.get('manager'),item.get('time','')) for item in meta.get('managedFields',[])]
    last=max([last]+[moment for name,moment in writes if name=='helm'])
    return any(moment>last and (name!='hakopod' or ingress_revision(state)!=ingress_revision(saved)) for name,moment in writes if name!='helm')

def ingress_as_helm_wrote_it(state, output):
    """Whether the settings are what Helm wrote last, apart from the log format that the API adds by itself.
    A save from before that is gone, although its revision is still recorded."""
    values=json.loads(output([*HELM,'-n','haproxy-controller','get','values','hakopod-ingress','--all','-o','json'],timeout=30,text=True)) or {}
    config=values.get('kubernetes-ingress',{}).get('controller',{}).get('config') or {}
    plain=lambda data:{key:str(value) for key,value in data.items() if key not in ('log-format','syslog-server','logasap')}
    return plain(config)==plain(state['data'])

def settle_ingress(read_json, run_command, output):
    """Finish what an interrupted HAProxy change left behind: its settings and its Helm release."""
    if INGRESS_COPY.exists():
        saved=json.loads(INGRESS_COPY.read_text())
        state=ingress_state(read_json)[0]
        if state!=saved and ingress_changed(saved,read_json) and not ingress_as_helm_wrote_it(state,output):
            kept=INGRESS_COPY.with_suffix('.old')
            INGRESS_COPY.replace(kept)
            print('HAProxy settings were changed after an interrupted update, so they stay as they are. The settings from before that update are in '+str(kept)+'.',flush=True)
        else:keep_ingress_config(saved,read_json,run_command)
    settle=lambda:settle_release('HAProxy','hakopod-ingress','haproxy-controller',run_command,output)
    if release_status('hakopod-ingress','haproxy-controller',output) in ('','deployed'):return settle()
    live=ingress_values(read_json,output)[1]
    try:settle()
    finally:keep_ingress_config(live,read_json,run_command)

def ingress_values(read_json, output):
    """The values of the installed HAProxy release and its live settings, which
    Hakopod and administrators change without Helm. Call it right before Helm."""
    import host
    values=json.loads(output([*HELM,'-n','haproxy-controller','get','values','hakopod-ingress','-o','json'],timeout=30,text=True)) or {}
    controller=values.setdefault('kubernetes-ingress',{}).setdefault('controller',{})
    controller['replicaCount']=read_json('-n','haproxy-controller','get','deployment',INGRESS)['spec']['replicas']
    live=ingress_state(read_json)[0]
    controller['config']=live['data']
    host.write(INGRESS_COPY,json.dumps(live))
    return values,live

def keep_ingress_config(live, read_json, run_command, succeeded=False):
    """Put the settings back after Helm ran. Helm adds missing defaults, and a
    rollback removes everything it did not install, traffic rules included.
    After a success, settings saved in the dashboard after Helm wrote its own stay."""
    path=lambda key:'/metadata/annotations/'+key.replace('~','~0').replace('/','~1')
    for attempt in range(5):
        current,meta=ingress_state(read_json)
        if current==live:break
        if succeeded and ingress_changed(live,read_json):
            try:several=int(ingress_revision(current))>int(ingress_revision(live) or 0)+1
            except (TypeError,ValueError):several=False
            if several:print('HAProxy settings were saved more than once in the dashboard during this change, and only the last save is certain to be kept. Check them under Settings > Hakopod Edge.',flush=True)
            break
        # Refused when the API saves settings in this moment. Look again then.
        change=[{'op':'test','path':'/metadata/resourceVersion','value':meta['resourceVersion']},{'op':'add','path':'/data','value':live['data']}]
        change+=[{'op':'add','path':path(key),'value':value} for key,value in live['annotations'].items() if current['annotations'].get(key)!=value]
        change+=[{'op':'remove','path':path(key)} for key in current['annotations'] if key not in live['annotations']]
        with tempfile.TemporaryDirectory(prefix='hakopod-ingress-') as tmp:
            patch=Path(tmp)/'patch.json';patch.write_text(json.dumps(change))
            try:run_command(*KUBE,'-n','haproxy-controller','patch','configmap',INGRESS,'--type=json','--patch-file',str(patch))
            except (ValueError,subprocess.SubprocessError):
                if attempt==4:raise
                continue
        if ingress_revision(current)!=ingress_revision(live):
            print('HAProxy settings that were saved in the dashboard during this change are lost. Check them under Settings > Hakopod Edge and save them again.',flush=True)
        break
    INGRESS_COPY.unlink(missing_ok=True)

def set_public_tcp_ports(requested, config_path=CONFIG, api_env=API_ENV, chart=None, run_command=None, read_json=None, port_free=None, output=None):
    """Change the public TCP allowlist of a completed installation: HAProxy host
    ports, the API's HAKOPOD_PUBLIC_TCP_PORTS and config.json move together.
    A port still claimed by an application is never removed."""
    import host
    run_command=run_command or run
    read_json=read_json or read
    port_free=port_free or host.port_free
    output=output or subprocess.check_output
    chart=chart or Path(__file__).resolve().parents[1]/'deploy/charts/hakopod-platform'
    config=json.loads(config_path.read_text())
    ports=host.public_tcp_ports(config,requested)
    current=set(config.get('public_tcp_ports',[]))
    claimed={int(item['metadata']['name'].rsplit('-',1)[1]) for item in read_json('-n','haproxy-controller','get','configmaps').get('items',[])
             if item['metadata']['name'].startswith('hakopod-tcp-port-') and item['metadata']['name'].rsplit('-',1)[1].isdigit()}
    blocked=sorted((current-set(ports))&claimed)
    if blocked:
        raise ValueError('Ports still claimed by an application: '+', '.join(map(str,blocked))+'. Remove their public_tcp listeners and retire the claim first; see docs/public-tcp.md.')
    refuse_harmful_annotations(read_json)
    # From here on everything finishes, also after a Ctrl-C.
    stops.install()
    settle_ingress(read_json,run_command,output)
    # An interrupted change may have opened a port that config.json does not list yet.
    pod=read_json('-n','haproxy-controller','get','deployment',INGRESS)['spec'].get('template',{}).get('spec',{})
    opened={port.get('hostPort') for container in pod.get('containers',[]) for port in container.get('ports',[])}
    busy=[port for port in sorted(set(ports)-current-opened) if not port_free(port)]
    if busy:
        raise ValueError('Ports already in use on this host: '+', '.join(map(str,busy)))
    if ports==sorted(current):
        print('Public TCP ports are already '+(', '.join(map(str,ports)) or 'empty')+'. Nothing changed.')
        return
    if not (chart/'Chart.yaml').is_file():
        raise ValueError('Run this from the installer kit of the installed release: its deploy/charts directory is missing')
    values,live=ingress_values(read_json,output)
    values['kubernetes-ingress']['controller'].setdefault('service',{})['tcpPorts']=[{'name':'tcp-'+str(port),'port':port,'targetPort':port} for port in ports]
    with tempfile.TemporaryDirectory(prefix='hakopod-tcp-') as tmp:
        path=Path(tmp)/'haproxy.json';path.write_text(json.dumps(values))
        succeeded=False
        try:
            run_command(*HELM,'upgrade','hakopod-ingress',str(chart),'--namespace','haproxy-controller','--values',str(path),'--wait','--timeout','3m')
            succeeded=True
        finally:keep_ingress_config(live,read_json,run_command,succeeded)
    listed=','.join(map(str,ports))
    lines=[line for line in api_env.read_text().splitlines() if not line.startswith('HAKOPOD_PUBLIC_TCP_PORTS=')]
    host.write(api_env,'\n'.join(lines+['HAKOPOD_PUBLIC_TCP_PORTS='+json.dumps(listed)])+'\n')
    config['public_tcp_ports']=ports
    host.write(config_path,json.dumps(config,indent=2)+'\n')
    run_command('systemctl','restart','hakopod-api')
    print('Public TCP ports: '+(listed or 'none')+'. Open the same ports in your cloud firewall and host firewall; Hakopod does not change them. '
          'config.json now records these ports, so installer --resume no longer applies; use maintenance for upgrades.')

def main(module, workspace_profile=None, *, engines=None, plan_path=None, review_path=None, runtime_class_only=False, adopt_node=None, ports=None):
    if os.geteuid()!=0:raise ValueError('Run module setup as root')
    os.umask(0o077)
    # This broader lock also covers the ordinary qualification probe, after
    # runtime installation hands off its separate local maintenance lock.
    global LOCK_FILES
    with locks.acquire() as lock:
        LOCK_FILES=tuple(getattr(lock,'descriptors',()))
        options = {key: value for key, value in {'engines': engines, 'plan_path': plan_path, 'review_path': review_path, 'runtime_class_only': runtime_class_only or None, 'adopt_node': adopt_node, 'ports': ports}.items() if value is not None}
        try:return apply_module(module, workspace_profile, **options)
        finally:LOCK_FILES=()

def apply_module(module, workspace_profile=None, *, engines=None, plan_path=None, review_path=None, runtime_class_only=False, adopt_node=None, ports=None):
    if (workspace_profile is not None or runtime_class_only or adopt_node) and module != 'managed-actions':
        raise ValueError('Workspace profiles, --runtime-class-only and --adopt-node apply only to Managed Actions')
    if sum((workspace_profile is not None, runtime_class_only, adopt_node is not None)) > 1:
        raise ValueError('Choose one of --workspace-profile, --runtime-class-only or --adopt-node')
    if any(value is not None for value in (engines, plan_path, review_path)) and module != 'managed-databases':
        raise ValueError('Engine selection and reviewed plans apply only to Managed Databases')
    if (ports is None) != (module != 'public-tcp'):
        raise ValueError('public-tcp requires --ports, and --ports applies only to public-tcp')
    if os.geteuid()!=0:raise ValueError('Run module setup as root')
    os.umask(0o077)
    config=json.loads(Path('/etc/hakopod/config.json').read_text())
    marker=json.loads(Path('/etc/hakopod/installation.json').read_text())
    if config.get('deployment_mode','self-hosted')!='self-hosted' or not marker.get('completed'):
        raise ValueError('A completed self-hosted installer installation is required')
    root=Path(__file__).resolve().parent/'modules'
    if not root.is_dir():root=Path(__file__).resolve().parents[1]/'deploy'
    ident=marker['id']
    if module=='public-tcp':
        set_public_tcp_ports(ports)
        return
    if module=='managed-databases':
        from database_controllers import make_plan, apply_plan, write_plan
        if bool(plan_path)==bool(review_path) or not engines:
            raise ValueError('Select engines and either --plan or --apply-reviewed-plan')
        bundle=root/'database-controllers'
        if plan_path:
            write_plan(Path(plan_path),make_plan(bundle,engines,ident,KUBE))
            print('Review the saved controller resources and allocations before applying.')
            return
        review=json.loads(Path(review_path).read_text())
        if review.get('installation')!=ident or review.get('engines')!=sorted(engines):
            raise ValueError('The reviewed controller selection differs')
        result=apply_plan(bundle,review,KUBE)
        record=Path('/etc/hakopod/database-controllers.json')
        record.write_text(json.dumps(result)+'\n');record.chmod(0o600)
        print('Selected controllers are ready. Database workloads and runtime settings were not changed.')
        return

    def owned(kind,name,namespace=''):
        args=['get',kind,name,'--ignore-not-found']
        if namespace:args+=['-n',namespace]
        item=read(*args)
        if item and item.get('metadata',{}).get('labels',{}).get('hakopod.com/installation')!=ident:
            raise ValueError('Refusing an unowned resource: '+kind+'/'+name)
    with tempfile.TemporaryDirectory(prefix='hakopod-module-') as tmp:
        if module=='managed-actions':
            from actions_runtime import adopt_node as adopt, install, publish_runtime_class
            if adopt_node:
                adopt(adopt_node, ident, KUBE, read)
                return
            if runtime_class_only:
                publish_runtime_class(marker, KUBE, read)
            else:
                install(config, marker, KUBE, read, workspace_profile)
        elif module=='private-access':
            install_vpn_agent()
        elif module=='storage':
            for item in read('get','storageclasses')['items']:
                if item['metadata']['name']!='hakopod-local-path' and item['metadata'].get('annotations',{}).get('storageclass.kubernetes.io/is-default-class')=='true':
                    raise ValueError('Another default storage class is configured; no changes made')
            value=documents(subprocess.check_output([*KUBE,'create','--dry-run=client','-f',str(root/'storage/local-path.yaml'),'-o','json'],timeout=20,text=True))
            for item in value['items']:
                meta=item['metadata'];owned(item['kind'],meta['name'],meta.get('namespace',''))
                meta.setdefault('labels',{})['hakopod.com/installation']=ident
                if item['kind']=='ConfigMap':item['data']['config.json']=item['data']['config.json'].replace('/opt/local-path-provisioner','/var/lib/hakopod/application-volumes')
            path=Path(tmp)/'storage.json';path.write_text(json.dumps(value))
            run(*KUBE,'apply','--server-side','--field-manager=hakopod-installer','-f',str(path))
            run(*KUBE,'-n','hakopod-storage','rollout','status','deployment/local-path-provisioner','--timeout=180s')
        else:
            owned('namespace','cert-manager')
            ns=Path(tmp)/'namespace.json';ns.write_text(json.dumps({'apiVersion':'v1','kind':'Namespace','metadata':{'name':'cert-manager','labels':{'hakopod.com/installation':ident}}}))
            run(*KUBE,'apply','--server-side','--field-manager=hakopod-installer','-f',str(ns))
            env=dict(os.environ,PATH='/opt/hakopod/tools:'+os.environ['PATH'])
            context=subprocess.check_output([*KUBE,'config','current-context'],text=True,timeout=15).strip()
            subprocess.run(['bash',str(root/'cert-manager/install.sh'),'/etc/hakopod/admin-kubeconfig',context],env=env,check=True,timeout=240,start_new_session=True,pass_fds=LOCK_FILES)
        record=Path('/etc/hakopod/modules.json')
        value=json.loads(record.read_text()) if record.exists() else {}
        value[module]=True
        record.write_text(json.dumps(value)+'\n');record.chmod(0o600)
    print(module+' module is ready. Original installer resume inputs are unchanged.')

def cli(argv=None):
    parser=argparse.ArgumentParser();parser.add_argument('module',choices=['storage','cert-manager','managed-actions','managed-databases','private-access','public-tcp'])
    parser.add_argument('--workspace-profile', choices=['vfs', 'shared-overlay2-v1'])
    parser.add_argument('--adopt-node', metavar='NODE', help='Managed Actions: mark a joined K3s agent as part of this installation')
    parser.add_argument('--runtime-class-only', action='store_true', help='Managed Actions: publish the RuntimeClass for adopted agents without preparing or restarting this server')
    parser.add_argument('--engines', nargs='+', choices=ENGINES)
    parser.add_argument('--plan'); parser.add_argument('--apply-reviewed-plan')
    parser.add_argument('--ports', help='public-tcp: the complete comma-separated list of public TCP ports, such as 587,465; an empty value removes all')
    args=parser.parse_args(argv)
    ports=None
    if args.ports is not None:
        try: ports=[int(value) for value in args.ports.split(',') if value.strip()]
        except ValueError: parser.error('--ports takes comma-separated port numbers')
    main(args.module, args.workspace_profile, engines=args.engines, plan_path=args.plan, review_path=args.apply_reviewed_plan,
         **({'runtime_class_only': True} if args.runtime_class_only else {}),
         **({'adopt_node': args.adopt_node} if args.adopt_node else {}),
         **({'ports': ports} if ports is not None else {}))

if __name__=='__main__':
    try:cli()
    except BlockingIOError:raise SystemExit('Another Hakopod installer, module or upgrade is running; retry when it finishes') from None
    except ValueError as error:raise SystemExit('Hakopod module: '+str(error)) from None
