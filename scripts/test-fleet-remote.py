#!/usr/bin/env python3
"""Exercise the shipped remote program in isolated directories; never mutate the host OS."""
import base64, stat, importlib.util, json, pathlib, pwd, tempfile, unittest, io, zipfile, hashlib
from unittest.mock import patch
ROOT=pathlib.Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location('remote',ROOT/'internal/remote/remote.py');remote=importlib.util.module_from_spec(spec);spec.loader.exec_module(remote)
class RemoteTests(unittest.TestCase):
 def setUp(self):
  self.temp=tempfile.TemporaryDirectory();self.addCleanup(self.temp.cleanup);self.base=pathlib.Path(self.temp.name)
  self.patches=[patch.object(remote,'BASE',self.base/'servers'),patch.object(remote,'STATE',self.base/'state')]
  for p in self.patches:p.start();self.addCleanup(p.stop)
  remote.BASE.mkdir();remote.STATE.mkdir()
  for d in ['servers','file-history','backups']:(remote.STATE/d).mkdir()
 def test_file_stale_write_and_rollback_copy(self):
  p=self.base/'config';p.write_text('before');r=remote.file_action({'action':'read','path':str(p)})
  q={'action':'write','path':str(p),'confirm':str(p),'sha256':r['sha256'],'content':base64.b64encode(b'after').decode()}
  out=remote.file_action(q);self.assertEqual(p.read_text(),'after');self.assertEqual(pathlib.Path(out['previous_copy']).read_text(),'before')
  with self.assertRaises(ValueError):remote.file_action(q)
 def test_symlink_write_rejected(self):
  p=self.base/'file';p.write_text('original');link=self.base/'link';link.symlink_to(p)
  with self.assertRaises(ValueError):remote.file_action({'action':'write','path':str(link),'confirm':str(link)})
 def test_service_action_reports_missing_unit(self):
  q={'service':'mcm-survival.service','verb':'start','confirm':'mcm-survival.service'}
  with patch.object(remote,'run',return_value='LoadState=not-found\n'):
   with self.assertRaisesRegex(ValueError,'not installed on this VM'):remote.service_action(q)
  calls=[]
  loaded=lambda *a,**k:calls.append((a,k)) or 'LoadState=loaded\n'
  with patch.object(remote,'run',side_effect=loaded),patch.object(remote,'run_done',return_value=False),patch.object(remote,'follow_journal',return_value=True) as follow:
   self.assertTrue(remote.service_action(q)['ready'])
  self.assertEqual(calls[-1],(('systemctl','start','mcm-survival.service'),{'live':True}));follow.assert_called_once_with('survival')
  # Stopping or restarting a server that has not reached Done yet is refused; it would crash Paper.
  for verb in ('stop','restart'):
   with patch.object(remote,'run',side_effect=loaded),patch.object(remote,'still_starting',return_value=True):
    with self.assertRaisesRegex(ValueError,'still starting'):remote.service_action(q|{'verb':verb})
  calls.clear()
  with patch.object(remote,'run',side_effect=loaded),patch.object(remote,'run_done',return_value=True):
   self.assertEqual(remote.service_action(q),{'output':'already running'})
  self.assertEqual(len(calls),1)
  with self.assertRaisesRegex(ValueError,'confirm'):remote.service_action(q|{'confirm':''})
 def test_run_done_ignores_a_stopped_run(self):
  shown={'ActiveState':'inactive','InvocationID':'abc'}
  journal=type('R',(),{'stdout':b'[INFO]: Done (18.2s)! For help, type "help"'})()
  with patch.object(remote,'unit_show',side_effect=lambda u,p:shown[p]),patch.object(remote.subprocess,'run',return_value=journal):
   self.assertFalse(remote.run_done('mcm-survival.service'))
   shown['ActiveState']='active';self.assertTrue(remote.run_done('mcm-survival.service'))
 def test_vm_agent_install_writes_private_files_and_never_logs_secrets(self):
  root=remote.BASE/'survival';(root/'world').mkdir(parents=True);(root/'server.properties').write_text('x')
  (remote.STATE/'servers'/'survival.json').write_text(json.dumps({'server':'survival','platform':'paper','version':'1.21.6','path':str(root)}))
  # The bridge also goes to Paper 26.x (year-numbered releases), never to an unsupported release.
  for sid,version in (('modern','26.3'),('legacy','1.20.6')):
   r=remote.BASE/sid;(r/'world').mkdir(parents=True)
   (remote.STATE/'servers'/(sid+'.json')).write_text(json.dumps({'server':sid,'platform':'paper','version':version,'path':str(r)}))
  binary=b'agent-binary';token='a'*64;jar=b'bridge'
  q={'host':'game','panel_url':'https://127.0.0.1:47811','agent':base64.b64encode(binary).decode(),'agent_sha256':hashlib.sha256(binary).hexdigest(),'token':token,
     'ca_pem':'-----BEGIN CERTIFICATE-----\nCA','cert_pem':'-----BEGIN CERTIFICATE-----\nC','key_pem':'-----BEGIN PRIVATE KEY-----\nSECRETKEY',
     'bridge':base64.b64encode(jar).decode(),'bridge_sha256':hashlib.sha256(jar).hexdigest()}
  me=pwd.getpwuid(remote.os.getuid())
  dirs={k:self.base/k for k in ('home','etc','units')}
  for d in dirs.values():d.mkdir()
  (dirs['units']/'mcm-agent.service').write_text('old')
  logs=[];calls=[]
  with patch.object(remote,'AGENT_HOME',dirs['home']),patch.object(remote,'AGENT_ETC',dirs['etc']),patch.object(remote,'UNITS',dirs['units']),\
       patch.object(remote,'POLKIT',self.base/'polkit'),patch.object(remote,'log',side_effect=logs.append),\
       patch.object(remote,'run',side_effect=lambda *a,**k:calls.append(a)),patch.object(remote.subprocess,'run'),patch.object(remote.pwd,'getpwnam',return_value=me),\
       patch.object(remote.os,'chown'):
   out=remote.vm_agent_install(q)
   self.assertEqual(out,{'agent':'started','host':'game','servers':['legacy','modern','survival'],'bridge':True})
   self.assertEqual((remote.BASE/'modern'/'plugins'/'MineCManagerBridge.jar').read_bytes(),jar)
   self.assertFalse((remote.BASE/'legacy'/'plugins'/'MineCManagerBridge.jar').exists())
   cfg=json.loads((dirs['etc']/'agent.json').read_text())
   self.assertEqual((cfg['panel_url'],cfg['host'],cfg['token']),('https://127.0.0.1:47811','game',token))
   self.assertEqual(stat.S_IMODE((dirs['etc']/'agent.json').stat().st_mode),0o600)
   self.assertEqual(stat.S_IMODE((dirs['etc']/'tls'/'key.pem').stat().st_mode),0o600)
   self.assertEqual((dirs['home']/'mcm-vm-agent').read_bytes(),binary)
   self.assertIn('Restart=always',(dirs['units']/'mcm-vm-agent.service').read_text())
   self.assertFalse((dirs['units']/'mcm-agent.service').exists())
   self.assertEqual((root/'plugins'/'MineCManagerBridge.jar').read_bytes(),jar)
   self.assertTrue(stat.S_IMODE(root.stat().st_mode)&0o2070==0o2070)
   self.assertIn('UMask=0007',(dirs['units']/'mcm-survival.service.d'/'50-mcm-bridge.conf').read_text())
   self.assertIn(('systemctl','restart','mcm-vm-agent.service'),calls)
   self.assertFalse(any(token in l or 'SECRETKEY' in l for l in logs))
   with self.assertRaisesRegex(ValueError,'checksum'):remote.vm_agent_install(q|{'agent_sha256':'0'*64})
   with self.assertRaisesRegex(ValueError,'Panel URL'):remote.vm_agent_install(q|{'panel_url':'http://x'})
 def test_backup_restore_and_restart(self):
  root=remote.BASE/'survival';root.mkdir();(root/'world').mkdir();(root/'world'/'level.dat').write_bytes(b'world snapshot')
  (remote.STATE/'servers'/'survival.json').write_text(json.dumps({'path':str(root)}))
  calls=[]
  with patch.object(remote,'snapshot_active',side_effect=[True,False]),patch.object(remote,'run',side_effect=lambda *a,**k:calls.append(a)):
   result=remote.backup({'server':'survival','retain':2})
  self.assertEqual(calls,[('systemctl','stop','mcm-survival.service'),('systemctl','start','mcm-survival.service')])
  (root/'world'/'level.dat').write_bytes(b'changed')
  with patch.object(remote,'snapshot_active',return_value=False),patch.object(remote.pwd,'getpwnam',return_value=pwd.getpwuid(remote.os.getuid())),patch.object(remote.os,'chown'):
   restored=remote.restore({'server':'survival','backup':result['backup'],'confirm':'survival'})
  self.assertEqual((root/'world'/'level.dat').read_bytes(),b'world snapshot');self.assertTrue(pathlib.Path(restored['previous_root']).exists())
  target=remote.STATE/'backups'/'survival'/result['backup'];target.write_bytes(b'corrupt')
  with patch.object(remote,'snapshot_active',return_value=False),self.assertRaisesRegex(ValueError,'checksum'):remote.restore({'server':'survival','backup':result['backup'],'confirm':'survival'})
 def test_snapshot_requires_a_loaded_stable_unit(self):
  for status in ['LoadState=not-found\nActiveState=inactive', 'LoadState=loaded\nActiveState=activating', 'LoadState=loaded\nActiveState=deactivating', '']:
   with self.subTest(status=status),patch.object(remote,'run',return_value=status),self.assertRaises(ValueError):
    remote.snapshot_active('survival')
  with patch.object(remote,'run',return_value='ActiveState=inactive\nLoadState=loaded\n'):
   self.assertFalse(remote.snapshot_active('survival'))
 def test_metric_probe_leaves_vm_state_untouched(self):
  unused=self.base/'empty-state'
  with patch.object(remote,'STATE',unused),patch.object(remote.os,'geteuid',return_value=0):
   self.assertGreater(remote.main({'action':'metrics'})['ram_total'],0)
  self.assertFalse(unused.exists())
 def test_backup_failure_restarts_server(self):
  root=remote.BASE/'survival';root.mkdir();(root/'link').symlink_to('/etc/passwd');(remote.STATE/'servers'/'survival.json').write_text(json.dumps({'path':str(root)}));calls=[]
  with patch.object(remote,'snapshot_active',side_effect=[True,False]),patch.object(remote,'run',side_effect=lambda *a,**k:calls.append(a)),self.assertRaises(ValueError):remote.backup({'server':'survival'})
  self.assertEqual(calls[-1],('systemctl','start','mcm-survival.service'))
 def game_fixture(self, properties):
  root=remote.BASE/'survival';root.mkdir();(root/'server.properties').write_text(properties,encoding='latin-1')
  (remote.STATE/'servers'/'survival.json').write_text(json.dumps({'server':'survival','port':25565,'path':str(root)}))
  units=self.base/'units';units.mkdir()
  for x in (patch.object(remote,'UNITS',units),patch.object(remote.pwd,'getpwnam',return_value=pwd.getpwuid(remote.os.getuid())),patch.object(remote.os,'chown'),patch.object(remote,'run')):
   x.start();self.addCleanup(x.stop)
  return root,units
 def fake_rcon(self, password):
  """A one-connection-at-a-time RCON server on loopback that records the commands it gets."""
  import socket,struct,threading
  srv=socket.socket();srv.bind(('127.0.0.1',0));srv.listen();self.addCleanup(srv.close);got=[]
  def serve():
   while True:
    try:c,_=srv.accept()
    except OSError:return
    with c:
     try:
      while True:
       n,=struct.unpack('<i',c.recv(4));data=b''
       while len(data)<n:data+=c.recv(n-len(data))
       rid,kind=struct.unpack('<ii',data[:8]);body=data[8:-2].decode()
       if kind==3:c.sendall(remote.rcon_packet(rid if body==password else -1,2,''))
       else:got.append(body);c.sendall(remote.rcon_packet(rid,0,'ok'))
     except (struct.error,OSError):pass
  threading.Thread(target=serve,daemon=True).start()
  return srv.getsockname()[1],got
 def test_settings_form_changes_only_allowed_keys(self):
  root,units=self.game_fixture('#Minecraft server properties\nserver-port=25565\nmotd=A Minecraft Server\npvp=true\nmax-players=20\n')
  with patch.object(remote,'active',return_value=False):
   before=remote.settings({'server':'survival'})
   self.assertEqual((before['eula'],before['properties']['pvp'],before['properties']['max-players'],before['rcon']),(False,True,20,False))
   out=remote.settings({'server':'survival','set':{'eula':True,'motd':'สวัสดี: hi=1','max-players':50,'pvp':False,'difficulty':'hard'}})
   for bad in ({'server-port':1},{'rcon.password':'x'},{'max-players':0},{'motd':'a\nb'},{'difficulty':'insane'},{'pvp':'no'}):
    with self.subTest(bad=bad),self.assertRaises(ValueError):remote.settings({'server':'survival','set':bad})
  text=(root/'server.properties').read_text(encoding='latin-1')
  self.assertTrue(text.startswith('#Minecraft server properties\nserver-port=25565\n'));self.assertIn('pvp=false',text);self.assertIn('\\u0e2a',text)
  self.assertEqual(out['properties']['motd'],'สวัสดี: hi=1');self.assertEqual(out['properties']['max-players'],50);self.assertTrue(out['eula'])
  self.assertRegex((root/'eula.txt').read_text(),'(?m)^eula=true$')
  # The form also prepares RCON so whitelist changes reach a running server.
  self.assertTrue(out['rcon']);self.assertIn('! -i lo -j DROP',(units/'mcm-survival.service.d'/'40-mcm-rcon.conf').read_text())
  self.assertNotIn('rcon.password',json.dumps(out))
 def test_whitelist_add_remove_reload_over_rcon(self):
  password='p'*43;port,got=self.fake_rcon(password)
  root,_=self.game_fixture('server-port=25565\nwhite-list=true\nenforce-whitelist=true\nenable-rcon=true\nrcon.port='+str(port)+'\nrcon.password='+password+'\n')
  a={'uuid':'069a79f4-44e9-4726-a5be-fca90e38aaf5','name':'Notch'};b={'uuid':'853c80ef-3c37-49fd-aa49-938b674adae6','name':'jeb_'}
  with patch.object(remote,'active',return_value=True):
   with self.assertRaisesRegex(ValueError,'verified'):remote.whitelist({'server':'survival','op':'add','players':['Notch']})
   out=remote.whitelist({'server':'survival','op':'add','players':[a,b]})
   self.assertEqual((out['applied'],out['enabled'],out['players']),('live',True,[a,b]))
   self.assertEqual(json.loads((root/'whitelist.json').read_text()),[a,b])
   out=remote.whitelist({'server':'survival','op':'remove','players':['NOTCH']})
   self.assertEqual(out['players'],[b])
   with self.assertRaisesRegex(ValueError,'not on the whitelist'):remote.whitelist({'server':'survival','op':'remove','players':['nobody']})
   self.assertEqual(remote.whitelist({'server':'survival'})['players'],[b])
  self.assertEqual(got,['whitelist reload','whitelist reload','kick Notch Removed from the whitelist'])
 def test_rcon_action_runs_one_command(self):
  password='q'*43;port,got=self.fake_rcon(password)
  self.game_fixture('server-port=25565\nenable-rcon=true\nrcon.port='+str(port)+'\nrcon.password='+password+'\n')
  with patch.object(remote,'active',return_value=True):
   self.assertEqual(remote.rcon_action({'server':'survival','command':'/list'}),{'command':'list','output':'ok'})
   for bad in ('','say a\nop me','x'*1001):
    with self.subTest(bad=bad),self.assertRaisesRegex(ValueError,'one line'):remote.rcon_action({'server':'survival','command':bad})
  with patch.object(remote,'active',return_value=False),self.assertRaisesRegex(ValueError,'not running'):remote.rcon_action({'server':'survival','command':'list'})
  self.assertEqual(got,['list'])
 def test_rank_builds_lp_commands_from_validated_parts(self):
  password='r'*43;port,got=self.fake_rcon(password)
  self.game_fixture('server-port=25565\nenable-rcon=true\nrcon.port='+str(port)+'\nrcon.password='+password+'\n')
  uid='069a79f4-44e9-4726-a5be-fca90e38aaf5'
  with patch.object(remote,'active',return_value=True):
   out=remote.rank({'server':'survival','uuid':uid,'name':'Notch','group':'vip','op':'set'})
   self.assertEqual((out['op'],out['group'],out['output']),('set','vip','ok'))
   remote.rank({'server':'survival','uuid':uid,'op':'info'})
   for bad in ({'group':'vip; op me','op':'set'},{'group':'VIP','op':'add'},{'group':'vip','op':'permission'},{'uuid':'Notch','group':'vip','op':'set'}):
    with self.subTest(bad=bad),self.assertRaises(ValueError):remote.rank({'server':'survival','uuid':uid}|bad)
  self.assertEqual(got,['lp user '+uid+' parent set vip','lp user '+uid+' parent info'])
 def test_whitelist_on_a_server_without_rcon_sets_it_up(self):
  root,units=self.game_fixture('server-port=25565\n')
  with patch.object(remote,'active',return_value=True):
   out=remote.whitelist({'server':'survival','op':'add','players':[{'uuid':'069a79f4-44e9-4726-a5be-fca90e38aaf5','name':'Notch'}]})
  self.assertEqual(out['applied'],'restart')
  props=remote.read_properties(root)
  self.assertEqual(props['enable-rcon'],'true');self.assertGreaterEqual(len(props['rcon.password']),32);self.assertNotEqual(props['rcon.port'],'25565')
  self.assertIn('--dport '+props['rcon.port']+' ! -i lo -j DROP',(units/'mcm-survival.service.d'/'40-mcm-rcon.conf').read_text())
  with self.assertRaisesRegex(ValueError,'unknown server'):remote.whitelist({'server':'creative'})
 def test_invalid_deploy_has_no_os_side_effects(self):
  with patch.object(remote,'run') as run,self.assertRaises(ValueError):remote.deploy({'server':'bad;id','port':25565,'ram_mb':2048,'eula':True})
  run.assert_not_called()
 def test_deploy_writes_systemd_and_metadata_without_shell_interpolation(self):
  units=self.base/'units';units.mkdir();jvms=self.base/'jvms';java=jvms/'java-21-openjdk-amd64'/'bin';java.mkdir(parents=True);(java/'java').touch()
  jar=io.BytesIO()
  with zipfile.ZipFile(jar,'w') as z:z.writestr('META-INF/MANIFEST.MF','Manifest-Version: 1.0\n')
  payload=jar.getvalue();calls=[];original_read=pathlib.Path.read_text
  def read_text(path,*a,**k):
   if str(path)=='/etc/os-release':return 'ID=ubuntu\n'
   return original_read(path,*a,**k)
  with patch.object(remote,'UNITS',units),patch.object(remote,'JVMS',jvms),patch.object(remote,'metrics',return_value={'ram_total':8<<30}),patch.object(remote,'resolve',return_value=('https://official.invalid/server.jar',hashlib.sha256(payload).hexdigest(),'sha256',21,'1')),patch.object(remote.urllib.request,'urlopen',return_value=io.BytesIO(payload)),patch.object(remote,'run',side_effect=lambda *a,**k:calls.append(a)),patch.object(remote.pwd,'getpwnam',return_value=pwd.getpwuid(remote.os.getuid())),patch.object(remote.os,'chown'),patch.object(pathlib.Path,'read_text',read_text),patch.object(remote,'follow_journal',return_value=True):
   result=remote.deploy({'server':'survival','platform':'paper','version':'1.21.11','port':25565,'ram_mb':2048,'eula':True})
  self.assertEqual(result['java'],21);self.assertEqual((remote.BASE/'survival'/'server.jar').read_bytes(),payload)
  self.assertIn('-Xmx2048M', (units/'mcm-survival.service').read_text());self.assertIn('enable-rcon=true',(remote.BASE/'survival'/'server.properties').read_text());self.assertTrue((units/'mcm-survival.service.d'/'40-mcm-rcon.conf').exists())
  self.assertTrue((remote.BASE/'survival'/'eula.txt').read_text().endswith('eula=true\n'));self.assertEqual(calls[-1],('systemctl','enable','--now','mcm-survival.service'))
 def migrate_fixture(self):
  root=remote.BASE/'survival';root.mkdir();(root/'world').mkdir();(root/'world'/'level.dat').write_bytes(b'old world');(root/'server.jar').write_bytes(b'old jar')
  units=self.base/'units';units.mkdir();jvms=self.base/'jvms'
  for v in ('21','25'):(jvms/('java-'+v+'-openjdk-amd64')/'bin').mkdir(parents=True);(jvms/('java-'+v+'-openjdk-amd64')/'bin'/'java').touch()
  (units/'mcm-survival.service').write_text('[Service]\nExecStart='+str(jvms/'java-21-openjdk-amd64'/'bin'/'java')+' -Xms512M -Xmx2048M -jar server.jar nogui\n')
  (remote.STATE/'servers'/'survival.json').write_text(json.dumps({'server':'survival','platform':'paper','version':'1.21.4','build':'100','java':21,'port':25565,'ram_mb':2048,'path':str(root),'sha256':'x'}))
  jar=io.BytesIO()
  with zipfile.ZipFile(jar,'w') as z:z.writestr('META-INF/MANIFEST.MF','Manifest-Version: 1.0\n')
  for x in (patch.object(remote,'UNITS',units),patch.object(remote,'JVMS',jvms),patch.object(remote.pwd,'getpwnam',return_value=pwd.getpwuid(remote.os.getuid())),patch.object(remote.os,'chown'),patch.object(remote,'still_starting',return_value=False),patch.object(remote,'follow_journal',return_value=True)):
   x.start();self.addCleanup(x.stop)
  return root,units,jar.getvalue()
 def test_migrate_refuses_downgrade_bad_moves_and_missing_confirm(self):
  root,units,_=self.migrate_fixture()
  for q,msg in (({'version':'1.21.11'},'confirm'),({'version':'1.20.6','confirm':'survival'},'downgrade'),({'platform':'fabric','version':'1.21.11','confirm':'survival'},'cannot migrate'),({'platform':'vanilla','version':'1.21.11','confirm':'survival'},'cannot migrate'),({'server':'survival','rollback':True,'confirm':'survival'},'no migration')):
   with self.subTest(q=q),patch.object(remote,'run') as run,patch.object(remote,'resolve') as resolve,self.assertRaisesRegex(ValueError,msg):remote.migrate({'server':'survival'}|q)
   run.assert_not_called();resolve.assert_not_called()
  self.assertEqual((root/'server.jar').read_bytes(),b'old jar')
 def test_migrate_swaps_jar_and_java_then_rolls_back(self):
  root,units,payload=self.migrate_fixture();calls=[]
  with patch.object(remote,'resolve',return_value=('https://official.invalid/server.jar',hashlib.sha256(payload).hexdigest(),'sha256',25,'7')),patch.object(remote.urllib.request,'urlopen',return_value=io.BytesIO(payload)),patch.object(remote,'snapshot_active',side_effect=[True,False]),patch.object(remote,'run',side_effect=lambda *a,**k:calls.append(a)):
   result=remote.migrate({'server':'survival','platform':'purpur','version':'26.1','confirm':'survival'})
  self.assertEqual((root/'server.jar').read_bytes(),payload);self.assertFalse((root/remote.STAGED).exists())
  self.assertIn('java-25-openjdk',(units/'mcm-survival.service').read_text());self.assertIn('-Xmx2048M',(units/'mcm-survival.service').read_text())
  record=json.loads((remote.STATE/'servers'/'survival.json').read_text())
  self.assertEqual((record['platform'],record['version'],record['java'],record['previous']['version'],record['previous']['backup']),('purpur','26.1',25,'1.21.4',result['backup']))
  self.assertEqual([c for c in calls if c[0]=='systemctl' and c[1] in ('stop','start')],[('systemctl','stop','mcm-survival.service'),('systemctl','start','mcm-survival.service')])
  self.assertTrue(result['ready'])
  with remote.tarfile.open(remote.STATE/'backups'/'survival'/result['backup']) as tar:
   names=tar.getnames();self.assertIn('server/server.jar',names);self.assertNotIn('server/'+remote.STAGED,names)
  (root/'world'/'level.dat').write_bytes(b'upgraded world');calls.clear()
  with patch.object(remote,'snapshot_active',side_effect=[True,False,False]),patch.object(remote,'run',side_effect=lambda *a,**k:calls.append(a)):
   back=remote.migrate({'server':'survival','rollback':True,'confirm':'survival'})
  self.assertEqual((root/'server.jar').read_bytes(),b'old jar');self.assertEqual((root/'world'/'level.dat').read_bytes(),b'old world')
  self.assertIn('java-21-openjdk',(units/'mcm-survival.service').read_text());self.assertTrue(pathlib.Path(back['migrated_root']).exists())
  record=json.loads((remote.STATE/'servers'/'survival.json').read_text())
  self.assertEqual((record['platform'],record['version'],record['java']),('paper','1.21.4',21));self.assertNotIn('previous',record)
  self.assertEqual([c for c in calls if c[0]=='systemctl' and c[1] in ('stop','start')],[('systemctl','stop','mcm-survival.service'),('systemctl','start','mcm-survival.service')])
 def test_migrate_failure_before_swap_restarts_old_release(self):
  root,units,payload=self.migrate_fixture();(root/'link').symlink_to('/etc/passwd');calls=[]
  with patch.object(remote,'resolve',return_value=('https://official.invalid/server.jar',hashlib.sha256(payload).hexdigest(),'sha256',21,'101')),patch.object(remote.urllib.request,'urlopen',return_value=io.BytesIO(payload)),patch.object(remote,'snapshot_active',side_effect=[True,False]),patch.object(remote,'run',side_effect=lambda *a,**k:calls.append(a)),self.assertRaisesRegex(ValueError,'link'):
   remote.migrate({'server':'survival','version':'1.21.4','confirm':'survival'})
  self.assertEqual(calls[-1],('systemctl','start','mcm-survival.service'));self.assertEqual((root/'server.jar').read_bytes(),b'old jar');self.assertFalse((root/remote.STAGED).exists())
  self.assertNotIn('previous',json.loads((remote.STATE/'servers'/'survival.json').read_text()))
 def test_base_stays_traversable_under_agent_umask(self):
  old=remote.os.umask(0o027)
  try:
   remote.BASE.rmdir()
   with patch.object(remote.pwd,'getpwnam',return_value=pwd.getpwuid(remote.os.getuid())),patch.object(remote.os,'chown') as chown:
    remote.ensure_base()
    self.assertEqual(stat.S_IMODE(remote.BASE.stat().st_mode),0o775);chown.assert_called_once()
   remote.os.chmod(remote.BASE,0o750)
   with patch.object(remote.pwd,'getpwnam',side_effect=KeyError('mcm-game')):remote.ensure_base()
   self.assertEqual(stat.S_IMODE(remote.BASE.stat().st_mode),0o755)
  finally:remote.os.umask(old)
 def test_live_run_streams_log_frames(self):
  out=io.StringIO()
  with patch.object(remote.sys,'stdout',out):
   result=remote.run('sh','-c','echo first; echo second >&2; printf tail',live=True)
  frames=[json.loads(l[len('MCM_LOG '):]) for l in out.getvalue().splitlines()]
  self.assertTrue(all(l.startswith('MCM_LOG ') for l in out.getvalue().splitlines()))
  self.assertEqual(frames[1:],['first','second','tail']);self.assertIn('first',result)
 def test_quiet_run_emits_no_log_frames(self):
  out=io.StringIO()
  with patch.object(remote.sys,'stdout',out):remote.run('sh','-c','echo secret >&2; echo ok')
  self.assertEqual(out.getvalue(),'')
 def test_command_output_limit(self):
  with self.assertRaisesRegex(ValueError,'output exceeds'):remote.run('python3','-c','print("x"*1100000)')
 def test_explicit_root_confirmation(self):
  with patch.object(remote.os,'geteuid',return_value=0),self.assertRaises(ValueError):remote.main({'action':'command','command':'id'})
if __name__=='__main__':unittest.main()
