#!/usr/bin/env python3
"""Build and verify the real mobile SDK -> HTTP -> Turso -> local SQLite path.
Uses an isolated temporary database and does not modify developer data.
"""
import argparse, uuid, json, os, pathlib, secrets, shutil, socket, socketserver, subprocess, tempfile, threading, time, urllib.request, re, quopri

parser = argparse.ArgumentParser()
mode = parser.add_mutually_exclusive_group()
mode.add_argument("--flutter", action="store_true", help="run the Flutter SDK instead of Swift")
mode.add_argument("--flutter-swift", action="store_true", help="test Flutter/Swift interoperability")
mode.add_argument("--flutter-kotlin", action="store_true", help="test Flutter/Kotlin on the Android target selected by ANDROID_SERIAL")
args = parser.parse_args()

root = pathlib.Path(__file__).resolve().parent.parent
if args.flutter_kotlin:
    serial = os.environ.get('ANDROID_SERIAL')
    sdk = os.environ.get('ANDROID_HOME') or os.environ.get('ANDROID_SDK_ROOT')
    adb_path = shutil.which('adb') or (str(pathlib.Path(sdk) / 'platform-tools' / 'adb') if sdk else None)
    if not serial or not serial.startswith('emulator-') or not adb_path:
        parser.error('Set ANDROID_SERIAL to the test emulator and put adb on PATH or set ANDROID_HOME')
    adb = [adb_path, '-s', serial]
    android = root / 'dome/android'
    subprocess.run(['./gradlew', 'assembleDebug', 'assembleDebugAndroidTest'], cwd=android, check=True)
    for apk in ('apk/debug/dome-debug.apk', 'apk/androidTest/debug/dome-debug-androidTest.apk'):
        subprocess.run(adb + ['install', '-r', str(android / 'build/outputs' / apk)], check=True)

captured_mail = []
class SMTPHandler(socketserver.StreamRequestHandler):
    def sendline(self, value): self.wfile.write((value + "\r\n").encode())
    def handle(self):
        self.sendline("220 sync-e2e.local ESMTP")
        while True:
            raw = self.rfile.readline()
            if not raw: return
            command = raw.decode(errors="replace").strip()
            verb = command.split(" ", 1)[0].upper()
            if verb in ("EHLO", "HELO"):
                self.sendline("250-sync-e2e.local")
                self.sendline("250 SIZE 10485760")
            elif verb in ("MAIL", "RCPT", "RSET", "NOOP"):
                self.sendline("250 OK")
            elif verb == "DATA":
                self.sendline("354 End data with <CR><LF>.<CR><LF>")
                rows = []
                while True:
                    row = self.rfile.readline()
                    if row in (b".\r\n", b".\n", b""): break
                    rows.append(row[1:] if row.startswith(b"..") else row)
                captured_mail.append(b"".join(rows).decode(errors="replace"))
                self.sendline("250 queued")
            elif verb == "QUIT":
                self.sendline("221 Bye"); return
            else:
                self.sendline("250 OK")
class SMTPServer(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True
with tempfile.TemporaryDirectory(prefix='pebble-e2e-') as data:
    binary = pathlib.Path(data)/'pebble'
    if not (args.flutter or args.flutter_kotlin):
        subprocess.run(['make', 'build-sync-apple'], cwd=root, check=True)
    subprocess.run(['go', 'build', '-tags', 'no_default_driver', '-o', str(binary), './server/cmd/pebble'], cwd=root, check=True)
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        port = s.getsockname()[1]
    base = f'http://127.0.0.1:{port}'
    smtp_server = SMTPServer(('127.0.0.1', 0), SMTPHandler)
    smtp_port = smtp_server.server_address[1]
    threading.Thread(target=smtp_server.serve_forever, daemon=True).start()
    admin_password = secrets.token_urlsafe(24)
    user_password = secrets.token_urlsafe(24)
    env = dict(os.environ, PEBBLE_DATA_DIR=data, PEBBLE_HTTP_ADDR='127.0.0.1:'+str(port), PEBBLE_PUBLIC_URL=base)
    for name in ('PEBBLE_SYNC_STREAMS', 'PEBBLE_SYNC_STREAMS_DEVELOPMENT', 'PEBBLE_SYNC_STREAMS_PRODUCTION'):
        env.pop(name, None)
    with open(pathlib.Path(data)/'server.log','w+') as log:
        process = subprocess.Popen([str(binary)], env=env, stdout=log, stderr=log)
        def api(path, body=None, token=None, environment='development', method=None):
            req = urllib.request.Request(base+path, data=json.dumps(body).encode() if body is not None else None, method=method, headers={'Content-Type':'application/json','X-Sync-Environment':environment, **({'Authorization': token} if token else {})})
            try:
                with urllib.request.urlopen(req, timeout=10) as r: return json.load(r)
            except urllib.error.HTTPError as error:
                raise RuntimeError(f'API {path} failed: {error.code} {error.read().decode(errors="replace")}')
        try:
            for _ in range(100):
                try:
                    api('/api/sync/v1/status'); break
                except OSError:
                    if process.poll() is not None: raise RuntimeError('server failed to start')
                    time.sleep(.1)
            assert api('/api/sync/v1/system/status')['admin_initialized'] is False
            api('/api/sync/v1/system/first-admin', {'email':'admin@example.test','password':admin_password,'passwordConfirm':admin_password}, method='POST')
            assert api('/api/sync/v1/system/status')['admin_initialized'] is True
            # Client-side status can be edited in a browser; the server must still reject another unauthenticated bootstrap.
            try:
                api('/api/sync/v1/system/first-admin', {'email':'attacker@example.test','password':admin_password,'passwordConfirm':admin_password}, method='POST')
                raise AssertionError('first-admin endpoint accepted a second administrator')
            except RuntimeError as error:
                assert '超级管理员已创建' in str(error), error
            admin = api('/api/collections/_superusers/auth-with-password', {'identity':'admin@example.test','password':admin_password})['token']
            # Shared system database tables are available through the new public system table browser.
            shared_tables = api('/api/sync/v1/system/public-tables', token=admin)
            assert any(row['name'] == '_superusers' for row in shared_tables), shared_tables
            shared_superusers = api('/api/sync/v1/system/public-tables/_superusers', token=admin)
            assert any(row['email'] == 'admin@example.test' for row in shared_superusers['rows']), shared_superusers
            assert all(row.get('password') == '[已隐藏]' for row in shared_superusers['rows']), shared_superusers
            # Superuser collection record management is also routed to the shared system database.
            all_collections = api('/api/collections', token=admin, environment='development')
            superusers = next(c for c in all_collections['items'] if c['name'] == '_superusers')
            admin_records = api('/api/collections/'+superusers['id']+'/records', token=admin, environment='production')
            assert any(record['email'] == 'admin@example.test' for record in admin_records['items'])
            # The shared admin token must authorize both environment databases.
            assert api('/api/sync/v1/status', token=admin, environment='development')['mode'] == 'development'
            assert api('/api/sync/v1/status', token=admin, environment='production')['mode'] == 'production'
            assert api('/api/settings', token=admin, environment='production')['meta']['appName']
            settings = api('/api/settings', token=admin)
            settings['smtpServers'] = [{'id':'e2e-smtp','name':'E2E local SMTP','enabled':True,'host':'127.0.0.1','port':smtp_port,'username':'','password':'','authMethod':'PLAIN','tls':False}]
            api('/api/settings', settings, admin, method='PATCH')
            signed_in = "@request.auth.id != '' && @request.auth.collectionName = 'users'"
            owned = signed_in + " && _created_by = @request.auth.id"
            notes = api('/api/collections', {
                'name': 'notes', 'type': 'base',
                'fields': [{'name': 'title', 'type': 'text', 'required': args.flutter}, {'name': 'done', 'type': 'bool'}],
                'listRule': signed_in, 'viewRule': signed_in, 'createRule': signed_in,
                'updateRule': owned + ' && @request.body._created_by:changed = false',
                'deleteRule': owned,
            }, admin)
            api('/api/collections/'+notes['id'], {'fields': notes['fields'] + [
                {'name': 'tags', 'type': 'json'},
                {'name': 'labels', 'type': 'select', 'maxSelect': 2, 'values': ['work', 'home'],
                 'valueType': 'text', 'options': [{'code': 'work'}, {'code': 'home'}]},
                {'name': 'location', 'type': 'geoPoint'},
                {'name': 'attachments', 'type': 'file', 'maxSelect': 2}
            ]}, admin, method='PATCH')
            env_diff = api('/api/sync/v1/admin/environment/schema-diff', token=admin)
            assert any(change['object'] == 'notes' and change['change'] == '新增集合' for change in env_diff['changes'])
            api('/api/sync/v1/admin/environment/schema-deploy', {'token':env_diff['token']}, admin)
            assert api('/api/sync/v1/status', environment='production')['mode'] == 'production'
            notes = api('/api/collections/notes', token=admin)
            api('/api/collections/'+notes['id'], {'fields': notes['fields'] + [
                {'name': 'related', 'type': 'relation', 'collectionId': notes['id'], 'maxSelect': 2}
            ]}, admin, method='PATCH')
            rules_path = '/api/sync-rules/v1/collections/' + notes['id']
            assert api(rules_path, token=admin)['enabled'] is False
            api(rules_path, {'enabled': True, 'query': 'SELECT * FROM notes WHERE _created_by = auth.user_id()',
                             'auto_subscribe': True, 'priority': 3}, admin, method='PUT')
            for _ in range(50):
                rules = api(rules_path, token=admin)
                if rules['active'] and not rules['pending']:
                    break
                assert not rules.get('error'), rules
                time.sleep(.1)
            else:
                raise RuntimeError('collection sync rule did not become active')
            def register(target):
                received = len(captured_mail)
                challenge = api('/api/auth/v1/challenges', {'channel':'email','target':target,'purpose':'register','locale':'zh-CN'})
                assert len(captured_mail) > received, '验证码邮件未送达本地 SMTP 测试服务器'
                decoded_mail = quopri.decodestring(captured_mail[-1].encode()).decode(errors='replace')
                code_match = re.search(r'验证码.{0,16}?(\d{6})', decoded_mail)
                assert code_match, '测试邮件中未找到验证码'
                return api('/api/auth/v1/verify', {'challenge_id':challenge['challenge_id'],'channel':'email','target':target,'purpose':'register','code':code_match.group(1),'password':user_password,'device_id':str(uuid.uuid4()),'device_platform':'iOS','device_model':'iPhone','device_os_version':'17','app_version':'1','app_build':'1'})

            auth = register('swift@example.test')
            events_auth = api('/api/auth/v1/password/login', {
                'channel': 'email', 'target': 'swift@example.test', 'password': user_password,
                'device_id': str(uuid.uuid4()), 'device_platform': 'iOS', 'device_model': 'iPhone',
                'device_os_version': '17', 'app_version': '1', 'app_build': '1',
            })
            methods = api('/api/auth/v1/methods')
            assert methods['methods'][0]['enabled'] and methods['methods'][0]['ready']
            config = api('/api/auth/v1/admin/config', token=admin)
            assert config['mode'] == 'development'
            test_env = dict(os.environ, SYNC_E2E_URL=base, SYNC_E2E_PASSWORD=user_password, SYNC_E2E_CREDENTIALS=json.dumps(auth), SYNC_E2E_EVENTS_CREDENTIALS=json.dumps(events_auth), SYNC_E2E_PRINCIPAL=auth['record']['collectionId']+':'+auth['record']['id'], SYNC_E2E_ADMIN=admin, CLANG_MODULE_CACHE_PATH='/private/tmp/sync-clang-cache')
            if args.flutter_swift:
                swift_test = ['swift', 'test', '--package-path', 'sdk/ios', '--filter',
                              'FlutterInteropTests.testExchangesChangesWithFlutter']
                subprocess.run(['swift', 'build', '--build-tests', '--package-path', 'sdk/ios'],
                               cwd=root, env=test_env, check=True)
                test_env['PEBBLE_FLUTTER_INTEROP'] = 'interop-' + uuid.uuid4().hex
                with subprocess.Popen(swift_test + ['--skip-build'], cwd=root, env=test_env) as swift:
                    try:
                        subprocess.run(['flutter', 'test', 'test/native_interop_test.dart'],
                                       cwd=root / 'sdk/flutter', env=test_env, check=True)
                        if swift.wait(timeout=60) != 0:
                            raise RuntimeError('Swift Flutter interoperability test failed')
                    finally:
                        if swift.poll() is None:
                            swift.terminate()
            elif args.flutter_kotlin:
                marker = 'interop-' + uuid.uuid4().hex
                test_env.update(PEBBLE_FLUTTER_INTEROP=marker, PEBBLE_NATIVE_PEER='Kotlin')
                kotlin = adb + ['shell', 'am', 'instrument', '-w', '-r',
                                '-e', 'class', 'com.pebble.demo.PebbleSyncTest#interoperatesWithFlutterSdk',
                                '-e', 'server', f'http://10.0.2.2:{port}', '-e', 'email', 'swift@example.test',
                                '-e', 'password', user_password, '-e', 'flutterInterop', marker,
                                'com.pebble.demo.test/androidx.test.runner.AndroidJUnitRunner']
                with tempfile.TemporaryFile(mode='w+') as output:
                    with subprocess.Popen(kotlin, stdout=output, stderr=subprocess.STDOUT) as peer:
                        try:
                            subprocess.run(['flutter', 'test', 'test/native_interop_test.dart'],
                                           cwd=root / 'sdk/flutter', env=test_env, check=True)
                            peer.wait(timeout=65)
                        finally:
                            if peer.poll() is None:
                                peer.terminate()
                                peer.wait(timeout=10)
                            output.seek(0)
                            report = output.read()
                            print(report)
                        if peer.returncode or 'OK (1 test)' not in report:
                            raise RuntimeError('Kotlin Flutter interoperability test failed')
            elif args.flutter:
                register('flutter-alt@example.test')
                subprocess.run(
                    ['flutter', 'test', 'test/real_server_test.dart'],
                    cwd=root / 'sdk/flutter', env=test_env, check=True,
                )
            else:
                subprocess.run(['swift','test','--package-path','sdk/ios','--filter',os.environ.get('PEBBLE_SWIFT_TEST_FILTER','testRealServer'),'--skip','HabitTests.testRealServerHabitApp'],cwd=root,env=test_env,check=True)
        except Exception:
            log.seek(0)
            # Avoid printing bearer tokens from installer logs.
            print('E2E failed; server exited:', process.poll())
            log.flush(); log.seek(0)
            safe_log = re.sub(r'(#/pbinstall/)[^\s]+', r'\1<redacted>', log.read())
            print('Server log tail:\n' + '\n'.join(safe_log.splitlines()[-60:]))
            raise
        finally:
            process.terminate()
            smtp_server.shutdown(); smtp_server.server_close()
            try: process.wait(timeout=10)
            except subprocess.TimeoutExpired: process.kill(); process.wait()
