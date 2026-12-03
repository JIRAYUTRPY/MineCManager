#!/usr/bin/env python3
"""Exercise the shipped remote program in isolated directories; never mutate the host OS."""
import base64, importlib.util, json, pathlib, pwd, tempfile, unittest, io, zipfile, hashlib
from unittest.mock import patch
ROOT=pathlib.Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location('remote',ROOT/'internal/fleet/remote.py');remote=importlib.util.module_from_spec(spec);spec.loader.exec_module(remote)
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
  self.assertIn('-Xmx2048M', (units/'mcm-survival.service').read_text());self.assertEqual(calls[-1],('systemctl','enable','--now','mcm-survival.service'))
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
