import io
import json
from pathlib import Path
import tempfile
import unittest
import os
from unittest.mock import patch

import maintenance as m

class MaintenanceTests(unittest.TestCase):
    def test_cleanup_rechecks_exact_owned_old_file_and_reports_bytes(self):
        with tempfile.TemporaryDirectory() as tmp:
            state=Path(tmp); root=state/'downloads'; root.mkdir(mode=0o700)
            removable=root/'old.tar';removable.write_bytes(b'x'*4096);os.utime(removable,(1,1))
            fresh=root/'fresh.tar';fresh.write_bytes(b'x');
            with patch.object(m,'STATE',state),patch.object(m,'INSTALL_LOCK',state/'install.lock'),patch.object(m,'CLEANUP_OWNER_UID',os.getuid()),patch.object(m.shutil,'disk_usage',return_value=type('D',(),{'total':10000,'free':5000})()):
                review=m.cleanup_preview();self.assertEqual([i['path'] for i in review['items']],[str(removable)])
                changed=dict(review['items'][0]);changed['id']='0'*64
                receipt=m.cleanup_execute({'schema_version':1,'operation_id':'a'*32,'items':[changed]})
                self.assertTrue(removable.exists());self.assertEqual(len(receipt['skipped']),1)
                receipt=m.cleanup_execute({'schema_version':1,'operation_id':'b'*32,'items':review['items']})
                self.assertFalse(removable.exists());self.assertEqual(receipt['removed_bytes'],review['planned_bytes'])

    def cleanup_fixture(self, tmp):
        import contextlib
        stack=contextlib.ExitStack(); self.addCleanup(stack.close)
        state=Path(tmp); root=state/'downloads'; root.mkdir(mode=0o700)
        for name in ['one.tar','two.tar']:
            path=root/name;path.write_bytes(b'x'*4096);os.utime(path,(1,1))
        for name,value in {'STATE':state,'INSTALL_LOCK':state/'install.lock','CLEANUP_OWNER_UID':os.getuid()}.items():
            stack.enter_context(patch.object(m,name,value))
        stack.enter_context(patch.object(m.shutil,'disk_usage',return_value=type('D',(),{'total':100000,'free':50000})()))
        return root,{'schema_version':1,'operation_id':'c'*32,'items':m.cleanup_preview()['items']}

    def test_cleanup_replay_retains_receipt_and_rejects_different_request(self):
        with tempfile.TemporaryDirectory() as tmp:
            root,body=self.cleanup_fixture(tmp)
            first=m.cleanup_execute(body);self.assertEqual(first,m.cleanup_execute(body))
            self.assertEqual(len(first['removed']),2);self.assertEqual(first['reclaimed_bytes'],0)
            with self.assertRaises(ValueError):m.cleanup_execute(dict(body,items=[]))
            self.assertEqual(m.cleanup_status(body['operation_id'])['status'],'succeeded')
            self.assertFalse(m.LOCK.locked())

    def test_cleanup_interruption_preserves_progress_and_resumes_remaining_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            root,body=self.cleanup_fixture(tmp);unlink=Path.unlink;calls=[]
            def interrupted(path,*args,**kwargs):
                if path.parent==root:
                    calls.append(path)
                    if len(calls)==2:raise OSError('fixture interrupt')
                return unlink(path,*args,**kwargs)
            with patch.object(Path,'unlink',interrupted),self.assertRaises(OSError):m.cleanup_execute(body)
            receipt=m.cleanup_status(body['operation_id']);self.assertEqual(receipt['status'],'interrupted')
            self.assertEqual(len(receipt['removed']),1);self.assertGreater(receipt['removed_bytes'],0)
            self.assertFalse(m.LOCK.locked())
            receipt=m.cleanup_execute(body);self.assertEqual(len(receipt['removed']),2);self.assertEqual(receipt['status'],'succeeded')

    def test_cleanup_crash_after_unlink_keeps_uncertain_bytes_separate(self):
        with tempfile.TemporaryDirectory() as tmp:
            root,body=self.cleanup_fixture(tmp);save=m.cleanup_save
            def crash(path,value):
                if len(value['removed'])==1 and value['status']=='running':raise SystemExit('fixture process crash')
                save(path,value)
            with patch.object(m,'cleanup_save',crash),self.assertRaises(SystemExit):m.cleanup_execute(body)
            self.assertEqual(m.cleanup_status(body['operation_id'])['status'],'interrupted')
            receipt=m.cleanup_execute(body)
            self.assertEqual(len(receipt['uncertain']),1);self.assertEqual(len(receipt['removed']),1)
            self.assertEqual(receipt['removed_bytes'],body['items'][1]['bytes'])

    def test_cleanup_cannot_unlink_symlinks_hardlinks_or_files_outside_cache(self):
        with tempfile.TemporaryDirectory() as tmp:
            root,body=self.cleanup_fixture(tmp)
            outside=Path(tmp)/'database';outside.write_bytes(b'keep')
            Path(body['items'][0]['path']).unlink();Path(body['items'][0]['path']).symlink_to(outside)
            os.link(Path(body['items'][1]['path']),root/'linked')
            receipt=m.cleanup_execute(body)
            self.assertEqual(receipt['removed'],[]);self.assertEqual(len(receipt['skipped']),2)
            self.assertEqual(outside.read_bytes(),b'keep')

    def test_cleanup_releases_lock_when_lock_file_open_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            root,body=self.cleanup_fixture(tmp)
            with patch.object(m,'INSTALL_LOCK',Path(tmp)/'missing'/'directory'/'lock'),self.assertRaises(FileNotFoundError):m.cleanup_execute(body)
            self.assertFalse(m.LOCK.locked())

    def test_versions_channels_and_order(self):
        self.assertLess(m.version_key('0.1.0-alpha.4'),m.version_key('0.1.0-alpha.10'))
        self.assertLess(m.version_key('0.1.0-alpha.10'),m.version_key('0.1.0'))
        for bad in ['../../x','1.2','1.2.3-01','v1.2.3','1.2.3-','1.2.3-foo..x']:
            with self.assertRaises(ValueError):m.version_key(bad)
        def release(v,pre=False):return dict(tag_name='v'+v,prerelease=pre,assets=[{'name':'upgrade.json'},{'name':'SHA256SUMS'}])
        self.assertIsNone(m.eligible([release('0.2.0'),release('0.1.1-alpha.1',True)],'0.1.0'))
        self.assertEqual(m.eligible([release('0.1.0-alpha.5',True)],'0.1.0-alpha.4')['tag_name'],'v0.1.0-alpha.5')

    def test_checksum_and_asset_authority(self):
        digest='a'*64
        self.assertEqual(m.checksum_map((digest+'  upgrade.json\n').encode()),{'upgrade.json':digest})
        for data in [digest+'  ../x',digest+'  x\n'+digest+'  x','bad']:
            with self.assertRaises(ValueError):m.checksum_map(data.encode())
        with self.assertRaises(ValueError):m.asset_url({'tag_name':'v1.0.0','assets':[{'name':'upgrade.json','browser_download_url':'https://evil.test/upgrade.json'}]},'upgrade.json')

    def test_manifest_requires_explicit_compatible_source_and_pins(self):
        manifest={'schema_version':1,'version':'0.1.0-alpha.5','from_versions':['0.1.0-alpha.4'],'runtime_pins_sha256':m.host.digest(Path(m.__file__).with_name('pins.json'))}
        m.validate_manifest(manifest,'0.1.0-alpha.4','0.1.0-alpha.5')
        for update in [{'from_versions':[]},{'runtime_pins_sha256':'wrong'},{'schema_version':2}]:
            with self.assertRaises(ValueError):m.validate_manifest(dict(manifest,**update),'0.1.0-alpha.4','0.1.0-alpha.5')
        with self.assertRaisesRegex(ValueError,'installed already.*--update runtime'):m.validate_manifest(manifest,'0.1.0-alpha.5','0.1.0-alpha.5')

    def test_accepted_preflight_failure_is_terminal(self):
        with tempfile.TemporaryDirectory() as tmp,patch.object(m,'STATE',Path(tmp)),patch.object(m,'INSTALL_LOCK',Path(tmp)/'install.lock'),patch.object(m,'perform_upgrade',side_effect=ValueError('unsupported source')):
            m.save_state({'status':'queued','version':'0.1.0-alpha.5'})
            with self.assertRaises(ValueError):m.upgrade('0.1.0-alpha.5')
            state=json.loads((Path(tmp)/'status.json').read_text())
            self.assertEqual(state['status'],'failed')
            self.assertFalse(m.LOCK.locked())

    def test_concurrent_dispatch_is_rejected(self):
        m.LOCK.acquire()
        try:
            with self.assertRaises(ValueError):m.upgrade('0.1.0-alpha.5')
        finally:m.LOCK.release()


class UpgradeLifecycleTests(unittest.TestCase):
    def run_upgrade(self, failure=None, stop_at=None, killed=False):
        import contextlib
        from types import SimpleNamespace
        with tempfile.TemporaryDirectory() as tmp, contextlib.ExitStack() as stack:
            root=Path(tmp).resolve(); releases=root/'releases';releases.mkdir()
            old=releases/'0.1.0-alpha.4';old.mkdir()
            current=root/'current';current.symlink_to('releases/'+old.name)
            config=root/'config.json';config.write_text(json.dumps({'dashboard_origin':'http://localhost:3000','dashboard_port':3000,'dashboard_mode':'ssh'}))
            marker=root/'installation.json';marker.write_text(json.dumps({'completed': True, 'id': 'a'*32}))
            for key,value in {'STATE':root/'state','CONFIG':config,'MARKER':marker,'CURRENT':current,'RELEASE_DIR':releases,'INSTALL_LOCK':root/'lock'}.items():stack.enter_context(patch.object(m,key,value))
            m.STATE.mkdir(); events=[]
            stack.enter_context(patch.object(m.stops,'requested',''));stack.enter_context(patch.object(m.stops,'say'))
            target='0.1.0-alpha.5'
            leftover=m.STATE/'staging/stage-old'
            if killed:
                (releases/target).mkdir();(releases/target/'half').write_text('x')
                leftover.mkdir(parents=True);(root/'current.next').symlink_to('releases/'+target)
            manifest={'schema_version':1,'version':target,'from_versions':[old.name],'runtime_pins_sha256':m.host.digest(Path(m.__file__).with_name('pins.json'))}
            release={'tag_name':'v'+target,'assets':[{'name':'SHA256SUMS','browser_download_url':'https://github.com/hakopod/hakopod/releases/download/v'+target+'/SHA256SUMS'}]}
            def fetch(url,limit):return json.dumps(release).encode() if '/tags/' in url else b'a'*64+b'  upgrade.json\n'
            stack.enter_context(patch.object(m,'fetch',side_effect=fetch))
            def download(release,name,hashes,stage,limit):
                path=stage/name;path.write_text(json.dumps(manifest) if name=='upgrade.json' else 'fixture');return path
            stack.enter_context(patch.object(m,'download',side_effect=download))
            def unpack(source,destination,name):
                path=destination/name;path.mkdir(parents=True)
                if 'dashboard' in name:(path/'dist/server').mkdir(parents=True);(path/'dist/server/server.js').write_text('fixture');(path/'serve.mjs').write_text('fixture')
                else:(path/'hakopod').write_text('fixture')
            stack.enter_context(patch.object(m.host,'unpack',side_effect=unpack))
            stack.enter_context(patch.object(m,'validate_installed_runtime'))
            stack.enter_context(patch.object(m.os,'uname',return_value=SimpleNamespace(machine='aarch64')))
            stack.enter_context(patch.object(m.shutil,'disk_usage',return_value=SimpleNamespace(free=20<<30)))
            stack.enter_context(patch.object(m.subprocess,'check_output',return_value=target.encode()))
            def command(args,**kwargs):
                events.append(args)
                if failure=='stop' and args[1]=='stop':raise RuntimeError('partial stop')
                if stop_at=='start' and args[1]=='start':m.stops.note(m.stops.signal.SIGINT)
            stack.enter_context(patch.object(m,'command',side_effect=command))
            def backup(c,d):
                events.append(['backup'])
                if failure=='backup':raise RuntimeError('backup failed')
                if stop_at=='backup':m.stops.note(m.stops.signal.SIGINT)
            stack.enter_context(patch.object(m,'backup',side_effect=backup))
            stack.enter_context(patch.object(m,'enable'))
            stack.enter_context(patch.object(m.host,'upgrade_historic_logs'))
            stack.enter_context(patch.object(m.host,'prompt_node_reports'))
            def repair(installation):
                self.assertEqual(installation, 'a'*32)
                events.append(['repair-credentials'])
            stack.enter_context(patch.object(m.credentials,'repair_namespace',side_effect=repair))
            stack.enter_context(patch.object(m,'api_health',return_value=True))
            stack.enter_context(patch.object(m,'dashboard_health',return_value=failure!='health'))
            stack.enter_context(patch.object(m.time,'sleep'))
            if failure:
                with self.assertRaises((ValueError,RuntimeError)):m.upgrade(target)
            else:m.upgrade(target)
            state=json.loads((m.STATE/'status.json').read_text())
            self.assertFalse((releases/target/'half').exists() or leftover.exists() or (root/'current.next').is_symlink())
            self.assertEqual((releases/target).exists(), not failure or failure=='health')
            return state,current.resolve().name,events

    def test_success_switches_only_after_backup(self):
        state,current,events=self.run_upgrade()
        self.assertEqual(state['status'],'succeeded');self.assertEqual(current,'0.1.0-alpha.5')
        self.assertLess(events.index(['backup']),events.index(['systemctl','start','hakopod-api','hakopod-dashboard']))
        self.assertLess(events.index(['backup']),events.index(['repair-credentials']))
        self.assertLess(events.index(['repair-credentials']),events.index(['systemctl','start','hakopod-api','hakopod-dashboard']))

    def test_the_same_command_finishes_a_killed_upgrade(self):
        state,current,_=self.run_upgrade(killed=True)
        self.assertEqual((state['status'],current),('succeeded','0.1.0-alpha.5'))

    def test_partial_stop_and_backup_failure_restart_old_version(self):
        for failure in ['stop','backup']:
            state,current,events=self.run_upgrade(failure)
            self.assertEqual(state['status'],'failed');self.assertEqual(current,'0.1.0-alpha.4')
            self.assertIn(['systemctl','start','hakopod-api','hakopod-dashboard'],events)

    def test_ctrl_c_stops_an_upgrade_only_where_the_old_release_can_start_again(self):
        state,current,events=self.run_upgrade('interrupted',stop_at='backup')
        self.assertEqual((state['status'],state['message'],current),('failed','Interrupted by SIGINT','0.1.0-alpha.4'))
        self.assertEqual(events[-1],['systemctl','start','hakopod-api','hakopod-dashboard'])
        state,current,_=self.run_upgrade(stop_at='start')
        self.assertEqual((state['status'],current),('succeeded','0.1.0-alpha.5'))

    def test_helper_digest_covers_code_and_pins(self):
        with tempfile.TemporaryDirectory() as tmp:
            for name in ('a.py','pins.json'):(Path(tmp)/name).write_text(name)
            digests={m.helper_digest(tmp)}
            for name in ('a.py','pins.json','b.py'):(Path(tmp)/name).write_text('changed');digests.add(m.helper_digest(tmp))
            self.assertEqual(len(digests),4)

    def test_failure_after_switch_does_not_restore_older_binary(self):
        state,current,events=self.run_upgrade('health')
        self.assertEqual(state['status'],'failed');self.assertEqual(current,'0.1.0-alpha.5')
        self.assertIn('administrator recovery',state['message'])
        self.assertIn('API: ready; Dashboard: readiness check failed',state['message'])

    def test_sensitive_log_entries_are_omitted(self):
        for value in ['{"token":"sample-token-value"}','{"client_secret": "sample-secret-value"}','Authorization: Bearer private','password=private']:
            self.assertNotIn('private',m.redact_log(value));self.assertNotIn('sample-',m.redact_log(value))
        self.assertEqual(m.redact_log('API ready'),'API ready')

class MaintenanceRegressionTests(unittest.TestCase):
    def test_unsupported_upgrade_suggests_only_a_verified_intermediate(self):
        manifest = {'schema_version': 1, 'version': '0.1.0-alpha.38',
                    'from_versions': ['0.1.0-alpha.36', '0.1.0-alpha.37'],
                    'runtime_pins_sha256': m.host.digest(Path(m.__file__).with_name('pins.json'))}
        for candidate, available, expected in [('0.1.0-alpha.36', True, True),
                                                ('0.1.0-alpha.34', False, False),
                                                ('0.1.0-alpha.39', True, False), ('', False, False)]:
            with patch.object(m, 'current', return_value='0.1.0-alpha.34'), patch.object(m, 'release_check', return_value={
                    'current_version': '0.1.0-alpha.34', 'latest_version': candidate, 'update_available': available}):
                with self.assertRaises(m.UnsupportedUpgradeError) as caught:
                    m.check_upgrade(manifest, '0.1.0-alpha.38')
                message = str(caught.exception)
                self.assertIn('Supported source versions: 0.1.0-alpha.36, 0.1.0-alpha.37', message)
                self.assertEqual('Next supported step:' in message, expected)
                if expected:
                    self.assertIn('sudo sh installer.sh --upgrade --version 0.1.0-alpha.36', message)
                    self.assertIn('retry: sudo sh installer.sh --upgrade --version 0.1.0-alpha.38', message)

    def test_release_check_finds_intermediate_beyond_the_three_newest(self):
        import hashlib
        releases = []
        manifests = {}
        for number in range(39, 30, -1):
            target = f'0.1.0-alpha.{number}'
            base = f'https://github.com/hakopod/hakopod/releases/download/v{target}/'
            raw = json.dumps({'schema_version': 1, 'version': target,
                              'from_versions': [f'0.1.0-alpha.{number-2}', f'0.1.0-alpha.{number-1}'],
                              'runtime_pins_sha256': m.host.digest(Path(m.__file__).with_name('pins.json'))}).encode()
            manifests[base + 'upgrade.json'] = raw
            manifests[base + 'SHA256SUMS'] = (hashlib.sha256(raw).hexdigest() + '  upgrade.json\n').encode()
            releases.append({'tag_name': 'v' + target, 'draft': False, 'prerelease': True,
                             'assets': [{'name': name, 'browser_download_url': base + name} for name in ('upgrade.json', 'SHA256SUMS')]})
        def fetch(url, limit):
            return json.dumps(releases).encode() if '/releases?' in url else manifests[url]
        with patch.object(m, 'current', return_value='0.1.0-alpha.34'), patch.object(m, 'CACHE', None), patch.object(m, 'CACHE_AT', 0), patch.object(m, 'fetch', side_effect=fetch) as mocked:
            result = m.release_check()
            self.assertTrue(result['update_available'])
            self.assertEqual(result['latest_version'], '0.1.0-alpha.36')
            self.assertEqual(mocked.call_count, 9)
        # Even with many incompatible candidates the lookup stays bounded.
        with patch.object(m, 'current', return_value='0.1.0-alpha.1'), patch.object(m, 'CACHE', None), patch.object(m, 'CACHE_AT', 0), patch.object(m, 'fetch', side_effect=fetch) as mocked:
            self.assertFalse(m.release_check()['update_available'])
            self.assertEqual(mocked.call_count, 1 + 2*m.MAX_UPGRADE_CANDIDATES)

    def test_malformed_manifest_cannot_supply_upgrade_commands(self):
        for sources in ['0.1.0-alpha.36', [None], ['0.1.0-alpha.36;id'], ['1.0.0'] * 3]:
            with self.assertRaises(ValueError):
                m.validate_manifest({'schema_version': 1, 'version': '0.1.0-alpha.38', 'from_versions': sources},
                                    '0.1.0-alpha.34', '0.1.0-alpha.38')

    def test_a_backup_that_was_cut_off_is_ended_before_the_next_one(self):
        from types import SimpleNamespace
        calls = []
        def command(argv, **kwargs):
            calls.append(argv)
            if 'pg_dump' in argv: kwargs['stdout'].write(b'PGDMPfixture')
        with tempfile.TemporaryDirectory() as tmp, patch.object(m.tarfile, 'open'), patch.object(m, 'command', side_effect=command), \
                patch.object(m.shutil, 'disk_usage', return_value=SimpleNamespace(free=20<<30)):
            m.backup({}, Path(tmp))
        self.assertEqual(['psql' in call for call in calls], [True, False])
        self.assertIn('pg_terminate_backend', calls[0][-1])

    def test_existing_database_backup_uses_explicit_libpq_fields(self):
        from types import SimpleNamespace
        for mode, host in [('local', '127.0.0.1'), ('external', 'database.example.test')]:
            sslmode = 'disable' if mode=='local' else 'verify-full'
            url = f'postgresql://backup:private%3Apassword@{host}:55432/hakopod?sslmode={sslmode}'
            with tempfile.TemporaryDirectory() as tmp, patch.object(m.tarfile, 'open'), \
                    patch.object(m.shutil, 'disk_usage', return_value=SimpleNamespace(free=20<<30)), \
                    patch.object(m.host.database, 'read_url_file', return_value=url), \
                    patch.dict(m.os.environ, {'PGHOST':'wrong-host', 'PGSERVICE':'wrong-service', 'PGOPTIONS':'-c role=other'}):
                def command(argv, **kwargs):
                    env = kwargs['env']
                    self.assertEqual(env['PGDATABASE'], 'hakopod')
                    self.assertEqual(env['PGHOST'], host)
                    self.assertEqual(env['PGPORT'], '55432')
                    self.assertEqual(env['PGUSER'], 'backup')
                    self.assertEqual(env['PGPASSWORD'], 'private:password')
                    self.assertEqual(env['PGSSLMODE'], sslmode)
                    self.assertNotIn('PGSERVICE', env)
                    self.assertNotIn('PGOPTIONS', env)
                    self.assertNotIn('private', str(argv))
                    if mode == 'external': self.assertTrue(env['PGSSLROOTCERT'])
                    kwargs['stdout'].write(b'PGDMPfixture')
                with patch.object(m, 'command', side_effect=command):
                    m.backup({'database_mode': mode}, Path(tmp))

    def test_installed_runtime_mismatch_blocks_new_bootstrap(self):
        with tempfile.TemporaryDirectory() as tmp:
            helper=Path(tmp);(helper/'pins.json').write_text('{"an": "unknown runtime"}')
            manifest={'schema_version':1,'version':'0.1.0-alpha.5','from_versions':['0.1.0-alpha.4'],
                      'runtime_pins_sha256':'a'*64,'runtime':{'accepted_pins_sha256':['a'*64,'b'*64]}}
            with patch.object(m,'HELPER',helper):
                with self.assertRaisesRegex(m.RuntimeChangedError,'does not support the installed runtime.*--update runtime'):m.validate_manifest(manifest,'0.1.0-alpha.4','0.1.0-alpha.5')
                manifest['runtime']['accepted_pins_sha256'].append(m.host.digest(helper/'pins.json'))
                m.validate_manifest(manifest,'0.1.0-alpha.4','0.1.0-alpha.5')
                for broken in ({'accepted_pins_sha256':'x'},{'accepted_pins_sha256':[1]},{'accepted_pins_sha256':['a']*65},'x'):
                    with self.assertRaisesRegex(ValueError,'Invalid runtime'):m.validate_manifest(dict(manifest,runtime=broken),'0.1.0-alpha.4','0.1.0-alpha.5')

    def runtime_fixture(self, tmp):
        import contextlib
        root=Path(tmp);helper=root/'maintenance';downloads=root/'downloads';helper.mkdir();downloads.mkdir()
        digest=lambda data:__import__('hashlib').sha256(data).hexdigest()
        pins={'k3s':{'version':'v2','arm64':{'sha256':digest(b'k3s 2')},'also_accepted':[{'version':'v1','arm64':digest(b'k3s 1')}]},
              'helm':{'version':'v3','arm64':{'sha256':digest(b'helm')}},'node':{'version':'v24','arm64':{'sha256':digest(b'node')}}}
        (helper/'pins.json').write_text(json.dumps(pins))
        stack=contextlib.ExitStack();self.addCleanup(stack.close)
        for name,value in {'HELPER':helper,'DOWNLOADS':downloads}.items():stack.enter_context(patch.object(m,name,value))
        return pins,downloads,root/'k3s'

    def test_installed_tools_are_checked_against_the_installed_pins(self):
        with tempfile.TemporaryDirectory() as tmp:
            pins,downloads,k3s=self.runtime_fixture(tmp)
            for data,accepted in ((b'k3s 2',True),(b'k3s 1',True),(b'k3s 0',False)):
                k3s.write_bytes(data);self.assertEqual(m.accepted_k3s(pins,'arm64',k3s),accepted)
            self.assertIsNone(m.cached_tool('node',pins,'arm64'))
            # The installer's name has no version; an update keeps that file for a return to the old runtime.
            (downloads/'node-arm64.tar.gz').write_bytes(b'older node');self.assertIsNone(m.cached_tool('node',pins,'arm64'))
            (downloads/'node-v24-arm64.tar.gz').write_bytes(b'node');self.assertEqual(m.cached_tool('node',pins,'arm64').name,'node-v24-arm64.tar.gz')
            (downloads/'helm-arm64.tar.gz').write_bytes(b'helm');self.assertEqual(m.cached_tool('helm',pins,'arm64').name,'helm-arm64.tar.gz')

    def test_a_release_that_needs_a_newer_runtime_is_named_in_the_status(self):
        import hashlib
        target='0.1.0-alpha.5';base='https://github.com/hakopod/hakopod/releases/download/v'+target+'/'
        raw=json.dumps({'schema_version':1,'version':target,'from_versions':['0.1.0-alpha.4'],'runtime_pins_sha256':'a'*64}).encode()
        release={'tag_name':'v'+target,'draft':False,'prerelease':True,'assets':[{'name':n,'browser_download_url':base+n} for n in ('upgrade.json','SHA256SUMS')]}
        answers={base+'upgrade.json':raw,base+'SHA256SUMS':(hashlib.sha256(raw).hexdigest()+'  upgrade.json\n').encode()}
        with patch.object(m,'current',return_value='0.1.0-alpha.4'),patch.object(m,'CACHE',None),patch.object(m,'CACHE_AT',0),patch.object(m,'fetch',side_effect=lambda url,limit:json.dumps([release]).encode() if '/releases?' in url else answers[url]):
            result=m.release_check()
        self.assertFalse(result['update_available']);self.assertIn('--update runtime',result['check_error'])

    def test_host_system_exit_becomes_terminal_failure(self):
        with tempfile.TemporaryDirectory() as tmp,patch.object(m,'STATE',Path(tmp)),patch.object(m,'INSTALL_LOCK',Path(tmp)/'install.lock'),patch.object(m,'perform_upgrade',side_effect=SystemExit('archive rejected')):
            m.save_state({'status':'downloading','version':'0.1.0-alpha.5'})
            with self.assertRaises(SystemExit):m.upgrade('0.1.0-alpha.5')
            self.assertEqual(json.loads((Path(tmp)/'status.json').read_text())['status'],'failed')
            self.assertFalse(m.LOCK.locked())

    def test_unpack_permissions_allow_service_users_to_traverse(self):
        import tarfile
        import os
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);archive=root/'bundle.tar.gz'
            with tarfile.open(archive,'w:gz') as tar:
                file=tarfile.TarInfo('release/nested/file');file.size=7;file.mode=0o644;tar.addfile(file,io.BytesIO(b'fixture'))
            old=os.umask(0o077)
            try:m.host.unpack(archive,root/'out','release')
            finally:os.umask(old)
            for path in [root/'out/release',root/'out/release/nested']:
                self.assertEqual(path.stat().st_mode & 0o777,0o755)

    def test_kubectl_multi_document_output(self):
        import modules
        obj={'kind':'Namespace','metadata':{'name':'one'}}
        self.assertEqual(len(modules.documents(json.dumps(obj)+'\n'+json.dumps(obj))['items']),2)
        self.assertEqual(len(modules.documents(json.dumps({'kind':'List','items':[obj]}))['items']),1)

class CrossProcessLockTests(unittest.TestCase):
    def test_busy_file_lock_never_overwrites_running_status(self):
        import fcntl
        with tempfile.TemporaryDirectory() as tmp,patch.object(m,'STATE',Path(tmp)),patch.object(m,'INSTALL_LOCK',Path(tmp)/'install.lock'):
            original={'status':'downloading','version':'0.1.0-alpha.5','message':'First upgrade running'}
            m.save_state(original)
            with m.INSTALL_LOCK.open('a') as lock:
                fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
                with self.assertRaises(BlockingIOError):m.upgrade('0.1.0-alpha.5')
            self.assertEqual(json.loads((m.STATE/'status.json').read_text()),original)
            self.assertFalse(m.LOCK.locked())

    def test_a_cut_off_upgrade_is_closed_once_its_release_is_in_use(self):
        with tempfile.TemporaryDirectory() as tmp,patch.object(m,'STATE',Path(tmp)):
            (Path(tmp)/'staging/stage-x').mkdir(parents=True)
            for version,before,after,message in (('0.1.0-alpha.5','restarting','succeeded','x'),('0.1.0-alpha.5','failed','succeeded',m.INTERRUPTED),('0.1.0-alpha.5','failed','failed','x'),('0.1.0-alpha.6','downloading','downloading','x')):
                m.save_state({'status':before,'version':version,'message':message})
                with patch.object(m,'current',return_value='0.1.0-alpha.5'):m.settle_state()
                self.assertEqual(json.loads((m.STATE/'status.json').read_text())['status'],after)
            self.assertFalse((Path(tmp)/'staging/stage-x').exists())

if __name__=='__main__':unittest.main()
