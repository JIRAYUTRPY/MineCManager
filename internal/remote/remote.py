"""Fixed SSH control program. User data arrives on stdin, never in shell code.
All actions require root/sudo and are serialized on the target VM.
"""
import base64, fcntl, grp, hashlib, http.client, json, os, pathlib, platform, pwd, re, shutil
import socket, stat, subprocess, sys, tarfile, tempfile, time, urllib.parse, urllib.request, uuid, selectors, signal

BASE = pathlib.Path('/srv/minecmanager')
STATE = pathlib.Path('/var/lib/minecmanager')
UNITS = pathlib.Path('/etc/systemd/system')
JVMS = pathlib.Path('/usr/lib/jvm')
AGENT_HOME = pathlib.Path('/opt/minecmanager-agent')
AGENT_ETC = pathlib.Path('/etc/mcm-agent')
AGENT_STATE = pathlib.Path('/var/lib/mcm-agent')
POLKIT = pathlib.Path('/etc/polkit-1/rules.d/50-mcm-fleet-agent.rules')
UA = 'MineCManager/0.3 (https://github.com/JIRAYUTRPY/MineCManager)'

def log(msg):
    """Live console line for the Panel (MCM_LOG frame on stdout). Never pass secrets."""
    sys.stdout.write('MCM_LOG '+json.dumps(str(msg)[:1000])+'\n'); sys.stdout.flush()

def run(*args, timeout=1800, live=False):
    """live=True streams stdout+stderr lines to the console; use only for commands without secrets."""
    if live: log('$ '+' '.join(args))
    p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT if live else subprocess.DEVNULL, start_new_session=True)
    selector=selectors.DefaultSelector();selector.register(p.stdout,selectors.EVENT_READ)
    output=bytearray();deadline=time.monotonic()+timeout;pending=b''
    try:
        while selector.get_map():
            if time.monotonic()>deadline: raise ValueError('command timeout; inspect VM state')
            for key,_ in selector.select(.2):
                chunk=os.read(key.fileobj.fileno(),65536)
                if not chunk:
                    selector.unregister(key.fileobj)
                    if live and pending.strip(): log(pending.decode(errors='replace'))
                    continue
                output.extend(chunk)
                if live:
                    *lines,pending=(pending+chunk).replace(b'\r',b'\n').split(b'\n')
                    for line in lines:
                        if line.strip(): log(line.decode(errors='replace'))
                if len(output)>1048576: raise ValueError('command output exceeds 1 MiB; redirect or filter output')
        code=p.wait(timeout=max(.1,deadline-time.monotonic()))
        if code: raise ValueError('command failed: '+args[0]+' (exit '+str(code)+')')
        return output.decode(errors='replace')
    finally:
        selector.close()
        if p.poll() is None: os.killpg(p.pid,signal.SIGKILL);p.wait()
        p.stdout.close()

def ident(s):
    if not isinstance(s, str) or not re.fullmatch(r'[a-z][a-z0-9-]{0,31}', s):
        raise ValueError('ID must be lowercase letters/digits/hyphens, starting with a letter, max 32')
    return s

def atomic(path, data, mode=0o600):
    path = pathlib.Path(path)
    fd, tmp = tempfile.mkstemp(prefix='.mcm-', dir=path.parent)
    try:
        with os.fdopen(fd, 'wb') as f:
            f.write(data); f.flush(); os.fchmod(f.fileno(), mode); os.fsync(f.fileno())
        os.replace(tmp, path)
        d = os.open(path.parent, os.O_DIRECTORY); os.fsync(d); os.close(d)
    finally:
        if os.path.exists(tmp): os.unlink(tmp)

def metadata(sid):
    return json.loads((STATE / 'servers' / (ident(sid) + '.json')).read_text())

def unit(sid): return 'mcm-' + ident(sid) + '.service'

def active(sid):
    return subprocess.run(['systemctl', 'is-active', '--quiet', unit(sid)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0

def snapshot_active(sid):
    """A missing unit, lost system bus or transitioning unit cannot prove a stopped world."""
    output = run('systemctl', 'show', '--property=LoadState,ActiveState', unit(sid), timeout=20)
    fields = dict(line.split('=', 1) for line in output.splitlines() if '=' in line)
    if fields.get('LoadState') != 'loaded':
        raise ValueError('cannot verify the managed service; check that its systemd unit is loaded')
    state = fields.get('ActiveState')
    if state not in ('active', 'inactive'):
        raise ValueError('service must reach a stable active or inactive state before backup or restore')
    return state == 'active'

def fetch_json(url):
    with urllib.request.urlopen(urllib.request.Request(url, headers={'User-Agent': UA}), timeout=30) as r:
        return json.loads(r.read(4*1024*1024))

def resolve(platform, version):
    if not re.fullmatch(r'[0-9]+\.[0-9]+(?:\.[0-9]+)?', version): raise ValueError('release version required')
    manifest = fetch_json('https://piston-meta.mojang.com/mc/game/version_manifest_v2.json')
    item = next((v for v in manifest['versions'] if v['id'] == version and v['type'] == 'release'), None)
    if not item: raise ValueError('unknown Minecraft release')
    details = fetch_json(item['url']); java = details.get('javaVersion', {}).get('majorVersion', 8)
    if java not in (17,21,25): raise ValueError('supported Java versions: 17, 21, 25; choose a modern release')
    checksum = None; algorithm = 'sha256'; build = version
    if platform == 'vanilla':
        artifact = details['downloads']['server']; url = artifact['url']; checksum = artifact['sha1']; algorithm = 'sha1'
    elif platform == 'paper':
        builds = fetch_json('https://fill.papermc.io/v3/projects/paper/versions/' + version + '/builds')
        b = next((b for b in builds if b.get('channel') == 'STABLE'), None)
        if not b: raise ValueError('no stable Paper build for this version')
        artifact = b['downloads']['server:default']; url = artifact['url']; checksum = artifact['checksums']['sha256']; build = str(b['id'])
    elif platform == 'purpur':
        b = fetch_json('https://api.purpurmc.org/v2/purpur/' + version + '/latest')
        build = str(b['build']); url = 'https://api.purpurmc.org/v2/purpur/' + version + '/' + build + '/download'
        checksum = b.get('md5'); algorithm = 'md5'
    elif platform == 'fabric':
        loaders = fetch_json('https://meta.fabricmc.net/v2/versions/loader/' + version)
        loader = next(x['loader']['version'] for x in loaders if x['loader']['stable'])
        installer = next(x['version'] for x in fetch_json('https://meta.fabricmc.net/v2/versions/installer') if x['stable'])
        url = 'https://meta.fabricmc.net/v2/versions/loader/' + version + '/' + loader + '/' + installer + '/server/jar'; build = loader + '/' + installer
    else: raise ValueError('unsupported platform')
    return url, checksum, algorithm, java, build

def service_action(q):
    service=q['service'];verb=q['verb']
    if not re.fullmatch(r'[a-zA-Z0-9@_.-]+\.service',service) or service.startswith('-'):raise ValueError('invalid service name')
    if verb not in ('start','stop','restart','status','logs'):raise ValueError('invalid service action')
    if verb=='logs':return {'output':run('journalctl','-u',service,'-n','200','--no-pager',timeout=30)}
    if verb=='status':return {'output':run('systemctl','show',service,'--property=ActiveState,SubState,MainPID,LoadState',timeout=30)}
    if q.get('confirm')!=service:raise ValueError('confirm service name')
    # systemctl exits 5 for a unit that does not exist; say so instead of a bare exit code.
    load=run('systemctl','show',service,'--property=LoadState',timeout=30).strip().removeprefix('LoadState=')
    if load!='loaded':raise ValueError(service+' is not installed on this VM (LoadState='+(load or 'unknown')+'); deploy the server first or check the service name')
    managed=re.fullmatch(r'mcm-([a-z][a-z0-9-]{0,31})\.service',service)
    # Paper crashes and hangs until the stop timeout when told to stop before it is Done.
    if managed and verb in ('stop','restart') and still_starting(service):
        raise ValueError(service+' is still starting; wait until Minecraft logs Done, then try again')
    if managed and verb=='start' and run_done(service):
        log(service+' ทำงานอยู่แล้วและพร้อมใช้งาน');return {'output':'already running'}
    output=run('systemctl',verb,service,live=True)
    if managed and verb in ('start','restart'):
        ready=follow_journal(managed.group(1))
        log('Minecraft พร้อมใช้งาน' if ready else 'ยังไม่พบข้อความ Done; ตรวจ logs ของ service ต่อ')
        return {'output':output,'ready':ready}
    return {'output':output}

def metrics():
    mem = {x.split(':')[0]: int(x.split()[1])*1024 for x in pathlib.Path('/proc/meminfo').read_text().splitlines()}
    disk = shutil.disk_usage('/')
    def cpu():
        v = list(map(int, pathlib.Path('/proc/stat').read_text().splitlines()[0].split()[1:9])); return sum(v), v[3]+v[4]
    a, idle = cpu(); time.sleep(.2); b, idle2 = cpu()
    return dict(os=pathlib.Path('/etc/os-release').read_text(), cpu_count=os.cpu_count(), cpu_percent=round(100*(1-(idle2-idle)/max(1,b-a)),1), ram_total=mem['MemTotal'], ram_available=mem['MemAvailable'], disk_total=disk.total, disk_free=disk.free, uptime_seconds=float(pathlib.Path('/proc/uptime').read_text().split()[0]), arch=platform.machine())

def server_list():
    """Managed servers recorded at deploy, sorted by ID, with whether each unit is active now."""
    d=STATE/'servers'
    return [json.loads(p.read_text())|{'active':active(p.stem)} for p in sorted(d.glob('*.json'))] if d.is_dir() else []

DONE=re.compile(r'Done \([0-9.,]+s\)!')
STARTING_GRACE=300  # a run that has not logged Done after this long is treated as stuck, not starting

def unit_show(u, prop):
    return subprocess.run(['systemctl','show','--property='+prop,'--value',u],stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,timeout=30).stdout.decode(errors='replace').strip()

def run_done(u):
    """True while the unit is active and its current run has logged Minecraft's Done line."""
    # A stopped unit keeps its last InvocationID, whose journal still holds the old Done line.
    if unit_show(u,'ActiveState')!='active': return False
    inv=unit_show(u,'InvocationID')
    if not inv: return False
    out=subprocess.run(['journalctl','_SYSTEMD_INVOCATION_ID='+inv,'-o','cat','--no-pager','--grep',DONE.pattern],stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,timeout=60).stdout
    return bool(DONE.search(out.decode(errors='replace')))

def still_starting(u):
    """An active Minecraft unit that has not reached Done within STARTING_GRACE seconds of starting."""
    if unit_show(u,'ActiveState')!='active' or run_done(u): return False
    since=int(unit_show(u,'ActiveEnterTimestampMonotonic') or 0)/1e6
    return since>0 and time.monotonic()-since<STARTING_GRACE

def follow_journal(sid, timeout=300):
    """Stream the current run's journal until Minecraft reports Done, the unit fails, or timeout."""
    log('รอ Minecraft เริ่มทำงาน (แสดง journal สูงสุด '+str(timeout)+' วินาที)')
    # Follow only this run (invocation), so a Done line from an earlier run never counts.
    inv=unit_show(unit(sid),'InvocationID')
    scope=['_SYSTEMD_INVOCATION_ID='+inv,'-n','all'] if inv else ['-u',unit(sid),'-n','50']
    p=subprocess.Popen(['journalctl',*scope,'-f','-o','cat','--no-pager'],stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,start_new_session=True)
    selector=selectors.DefaultSelector();selector.register(p.stdout,selectors.EVENT_READ)
    deadline=time.monotonic()+timeout;pending=b'';checked=time.monotonic()
    try:
        while time.monotonic()<deadline:
            for key,_ in selector.select(.5):
                chunk=os.read(key.fileobj.fileno(),65536)
                if not chunk: return False
                *lines,pending=(pending+chunk).split(b'\n')
                for line in lines:
                    text=line.decode(errors='replace')
                    if text.strip(): log('['+sid+'] '+text)
                    if DONE.search(text): return True
            if time.monotonic()-checked>5:
                checked=time.monotonic()
                if subprocess.run(['systemctl','is-failed','--quiet',unit(sid)],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL).returncode==0:
                    log('service อยู่ในสถานะ failed');return False
        return False
    finally:
        selector.close()
        if p.poll() is None: os.killpg(p.pid,signal.SIGKILL);p.wait()
        p.stdout.close()

def read_env(path):
    path=pathlib.Path(path)
    return dict(l.split('=',1) for l in path.read_text().splitlines() if '=' in l) if path.exists() else {}

def owned(path, mode, user='root', group='root'):
    os.chown(path, pwd.getpwnam(user).pw_uid, grp.getgrnam(group).gr_gid); os.chmod(path, mode)

def ensure_base():
    """Keep /srv/minecmanager traversable by mcm-game. The VM agent runs with UMask=0027, so a
    directory it creates would be 0750 root:root and every game unit fails at CHDIR."""
    BASE.mkdir(mode=0o755, parents=True, exist_ok=True)
    try: game=pwd.getpwnam('mcm-game')
    except KeyError: os.chmod(BASE,0o755);return
    os.chown(BASE,0,game.pw_gid);os.chmod(BASE,0o775)

def share_server_tree(sid, root):
    """Let the agent (root) and the game user share a server: files the agent creates stay group
    mcm-game (setgid directories), group-writable, and the game unit writes with UMask 0007."""
    game=pwd.getpwnam('mcm-game')
    for dirpath,dirs,files in os.walk(root):
        os.chmod(dirpath,stat.S_IMODE(os.lstat(dirpath).st_mode)|0o2070)
        for f in files:
            fp=os.path.join(dirpath,f)
            if not os.path.islink(fp): os.chmod(fp,stat.S_IMODE(os.lstat(fp).st_mode)|0o060)
    os.chown(BASE,0,game.pw_gid);os.chmod(BASE,0o775)
    drop=UNITS/(unit(sid)+'.d');drop.mkdir(mode=0o755,exist_ok=True)
    atomic(drop/'50-mcm-bridge.conf',('[Service]\nEnvironmentFile='+str(AGENT_ETC/'paper.env')+'\nUMask=0007\n').encode(),0o644)

def vm_agent_install(q):
    """Install mcm-vm-agent: one root agent per VM that dials out to the Panel (mutual TLS + token)
    and replaces SSH for every later operation. Credentials arrive on stdin and are never logged.
    Safe to repeat; replaces the older per-server mcm-agent."""
    host=ident(q.get('host')); panel=str(q.get('panel_url',''))
    if not re.fullmatch(r'https://[A-Za-z0-9.\-\[\]:]+(:[0-9]{1,5})?',panel): raise ValueError('invalid Panel URL for the agent')
    blob=base64.b64decode(q.get('agent',''),validate=True)
    if hashlib.sha256(blob).hexdigest()!=q.get('agent_sha256'): raise ValueError('agent binary checksum mismatch')
    if not re.fullmatch(r'[a-f0-9]{64}',str(q.get('token',''))): raise ValueError('invalid agent token')
    for k in ('ca_pem','cert_pem','key_pem'):
        if not str(q.get(k,'')).startswith('-----BEGIN '): raise ValueError('invalid agent certificate')
    jar=None
    if q.get('bridge'):
        jar=base64.b64decode(q['bridge'],validate=True)
        if hashlib.sha256(jar).hexdigest()!=q.get('bridge_sha256'): raise ValueError('bridge checksum mismatch')
    log('ติดตั้ง mcm-vm-agent ('+str(round(len(blob)/1048576,1))+' MiB · sha256 ตรวจแล้ว) รันเป็น root')
    AGENT_HOME.mkdir(mode=0o755,exist_ok=True);atomic(AGENT_HOME/'mcm-vm-agent',blob,0o755)
    tls=AGENT_ETC/'tls';tls.mkdir(mode=0o700,parents=True,exist_ok=True);os.chmod(AGENT_ETC,0o755);os.chmod(tls,0o700)
    log('เขียน certificate และ token ของ agent (ไม่แสดงค่า)')
    for name,k in (('ca.pem','ca_pem'),('cert.pem','cert_pem'),('key.pem','key_pem')):
        atomic(tls/name,q[k].encode(),0o600)
    paper=read_env(AGENT_ETC/'paper.env').get('MCM_PAPER_TOKEN') or os.urandom(32).hex()
    atomic(AGENT_ETC/'paper.env',('MCM_PAPER_TOKEN='+paper+'\n').encode(),0o600)
    cfg={'panel_url':panel,'host':host,'token':q['token'],'ca':str(tls/'ca.pem'),'cert':str(tls/'cert.pem'),'key':str(tls/'key.pem')}
    atomic(AGENT_ETC/'agent.json',json.dumps(cfg).encode(),0o600)
    servers=[]
    for rec in sorted((STATE/'servers').glob('*.json')) if (STATE/'servers').is_dir() else []:
        meta=json.loads(rec.read_text());sid=ident(meta['server']);root=pathlib.Path(meta['path'])
        if not root.is_dir(): continue
        log('ให้ agent และ '+unit(sid)+' ใช้ไฟล์ของ '+sid+' ร่วมกัน (กลุ่ม mcm-game, setgid)')
        share_server_tree(sid,root);servers.append(sid)
        if jar and meta.get('platform')=='paper' and re.fullmatch(r'1\.21(\.[0-9]+)?',str(meta.get('version'))):
            plugins=root/'plugins';plugins.mkdir(mode=0o2770,exist_ok=True)
            game=pwd.getpwnam('mcm-game');os.chown(plugins,game.pw_uid,game.pw_gid);os.chmod(plugins,0o2770)
            atomic(plugins/'MineCManagerBridge.jar',jar,0o660);os.chown(plugins/'MineCManagerBridge.jar',game.pw_uid,game.pw_gid)
            log('ติดตั้ง Paper bridge ให้ '+sid+' (มีผลเมื่อรีสตาร์ต server)')
    if (UNITS/'mcm-agent.service').exists():
        log('เอา mcm-agent แบบเดิม (ราย server) ออก: mcm-vm-agent ทำหน้าที่แทน')
        subprocess.run(['systemctl','disable','--now','mcm-agent.service'],stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
        (UNITS/'mcm-agent.service').unlink()
        if POLKIT.exists(): POLKIT.unlink()
    service=('[Unit]\nDescription=MineCManager VM agent (dials out to the Panel)\nAfter=network-online.target\nWants=network-online.target\n'
             '[Service]\nExecStart='+str(AGENT_HOME/'mcm-vm-agent')+' -config '+str(AGENT_ETC/'agent.json')+'\n'
             'Restart=always\nRestartSec=3\nUMask=0027\n[Install]\nWantedBy=multi-user.target\n')
    log('เขียน systemd unit mcm-vm-agent.service')
    atomic(UNITS/'mcm-vm-agent.service',service.encode(),0o644)
    run('systemctl','daemon-reload',live=True);run('systemctl','enable','mcm-vm-agent.service',live=True);run('systemctl','restart','mcm-vm-agent.service',live=True)
    log('mcm-vm-agent เริ่มทำงานและกำลังต่อออกไปหา Panel')
    return {'agent':'started','host':host,'servers':servers,'bridge':bool(jar)}

def download_jar(url, checksum, algorithm, dest):
    """Download an upstream server JAR to dest, verifying size, checksum and that it is a JAR."""
    with urllib.request.urlopen(urllib.request.Request(url,headers={'User-Agent':UA}),timeout=120) as response, open(dest,'wb') as f:
        size=0; digest=hashlib.new(algorithm); total=int(getattr(response,'headers',{}).get('Content-Length') or 0); step=0
        log('ดาวน์โหลด server.jar'+(' ('+str(round(total/1048576,1))+' MiB)' if total else ''))
        while True:
            chunk=response.read(1024*1024)
            if not chunk: break
            size+=len(chunk)
            mark=size*10//total if total else size//(16*1048576)
            if mark>step: step=mark;log('ดาวน์โหลดแล้ว '+str(round(size/1048576,1))+' MiB'+(' ('+str(min(100,size*100//total))+'%)' if total else ''))
            if size>512*1024*1024: raise ValueError('JAR exceeds 512 MiB')
            digest.update(chunk); f.write(chunk)
    if checksum and digest.hexdigest()!=checksum: raise ValueError('upstream JAR checksum mismatch')
    log('ตรวจ '+algorithm+' checksum ของ JAR ถูกต้อง' if checksum else 'upstream ไม่มี checksum ให้ตรวจ')
    import zipfile
    with zipfile.ZipFile(dest) as z:
        if 'META-INF/MANIFEST.MF' not in z.namelist(): raise ValueError('invalid JAR')

def deploy(q):
    sid = ident(q['server']); root = BASE / sid; port = int(q['port']); ram = int(q['ram_mb'])
    if q.get('eula') is not True: raise ValueError('explicit Minecraft EULA acceptance required')
    if not 1024 <= port <= 65535 or not 512 <= ram <= 1048576: raise ValueError('invalid port or RAM')
    if root.exists() or (STATE/'servers'/(sid+'.json')).exists(): raise ValueError('server ID/path exists; deploy never overwrites it')
    if (UNITS/unit(sid)).exists(): raise ValueError('service already exists')
    log('ตรวจ RAM และพอร์ต '+str(port)+' สำหรับ '+sid)
    records = list((STATE/'servers').glob('*.json'))
    reserved = sum(json.loads(p.read_text())['ram_mb'] for p in records)
    if ram*1048576 + reserved*1048576 > metrics()['ram_total'] - 512*1048576: raise ValueError('insufficient unreserved RAM (512 MiB OS reserve)')
    if any(json.loads(p.read_text())['port']==port for p in records): raise ValueError('port already reserved')
    with socket.socket() as sock: sock.bind(('0.0.0.0', port))
    log('ค้นหา '+str(q['platform'])+' '+str(q['version'])+' จาก upstream')
    url, checksum, algorithm, java, build = resolve(q['platform'], q['version'])
    log('พบ build '+build+' · ต้องใช้ Java '+str(java))
    os_release = pathlib.Path('/etc/os-release').read_text()
    if 'ID=ubuntu' not in os_release: raise ValueError('automated deployment supports Ubuntu only')
    run('apt-get','update',live=True)
    run('env','DEBIAN_FRONTEND=noninteractive','apt-get','install','-y','openjdk-'+str(java)+'-jre-headless','ca-certificates',live=True)
    try: pwd.getpwnam('mcm-game')
    except KeyError: log('สร้างผู้ใช้ระบบ mcm-game');run('useradd','--system','--user-group','--home-dir',str(BASE),'--shell','/usr/sbin/nologin','mcm-game')
    ensure_base()
    root.mkdir(mode=0o750)
    try:
        download_jar(url, checksum, algorithm, root/'server.jar')
        (root/'eula.txt').write_text('eula=true\n')
        (root/'server.properties').write_text('server-port='+str(port)+'\nonline-mode=true\nenable-rcon=false\n')
        account=pwd.getpwnam('mcm-game')
        for p in [root,*root.iterdir()]: os.chown(p,account.pw_uid,account.pw_gid)
        # Resolve the requested JVM explicitly; do not rely on update-alternatives.
        candidates=list(JVMS.glob('java-'+str(java)+'-openjdk-*/bin/java'))
        if len(candidates)!=1: raise ValueError('unable to locate requested Java runtime')
        service='[Unit]\nDescription=MineCManager '+sid+'\nAfter=network-online.target\n[Service]\nUser=mcm-game\nGroup='+str(account.pw_gid)+'\nWorkingDirectory='+str(root)+'\nExecStart='+str(candidates[0])+' -Xms512M -Xmx'+str(ram)+'M -jar server.jar nogui\nRestart=on-failure\nTimeoutStopSec=180\nKillSignal=SIGINT\nSuccessExitStatus=0 130 143\nUMask=0027\nNoNewPrivileges=true\nProtectSystem=strict\nReadWritePaths='+str(root)+'\nProtectHome=true\nPrivateTmp=true\n[Install]\nWantedBy=multi-user.target\n'
        log('เขียน systemd unit '+unit(sid))
        atomic(UNITS/unit(sid),service.encode(),0o644)
        if (AGENT_ETC/'paper.env').exists(): share_server_tree(sid,root)
        record=dict(server=sid,platform=q['platform'],version=q['version'],build=build,java=java,port=port,ram_mb=ram,path=str(root),sha256=hashlib.sha256((root/'server.jar').read_bytes()).hexdigest())
        atomic(STATE/'servers'/(sid+'.json'),json.dumps(record).encode())
        run('systemctl','daemon-reload',live=True);run('systemctl','enable','--now',unit(sid),live=True)
        if follow_journal(sid):
            log('Minecraft พร้อมใช้งานที่พอร์ต '+str(port));return record | {'note':'Minecraft reported Done; open the game port in the firewall'}
        log('ยังไม่พบข้อความ Done; ตรวจ logs ของ service ต่อ')
        return record | {'note':'service started; inspect logs for Minecraft Done before connecting'}
    except Exception:
        # Retain diagnostics and any partial world. Never overwrite on retry.
        raise

def file_action(q):
    path=pathlib.Path(q['path'])
    if not path.is_absolute() or '\x00' in str(path): raise ValueError('absolute path required')
    if q['action']=='files':
        return {'entries':[{'name':p.name,'directory':p.is_dir(),'symlink':p.is_symlink(),'size':p.lstat().st_size} for p in list(path.iterdir())[:1000]]}
    if q['action']=='read':
        with open(path,'rb') as f: data=f.read(1048577)
        if len(data)>1048576: raise ValueError('file editor limit 1 MiB')
        return {'content':base64.b64encode(data).decode(),'sha256':hashlib.sha256(data).hexdigest()}
    if q.get('confirm') != str(path): raise ValueError('confirm must equal absolute path')
    if path.is_symlink() or not path.is_file(): raise ValueError('write requires existing regular file; symlinks rejected')
    with open(path,'rb') as f: old=f.read(1048577)
    if len(old)>1048576: raise ValueError('file editor limit 1 MiB')
    if q.get('sha256') != hashlib.sha256(old).hexdigest(): raise ValueError('file changed; reload before saving')
    data=base64.b64decode(q['content'],validate=True)
    if len(data)>1048576: raise ValueError('file editor limit 1 MiB')
    oldstat=path.stat(); backup=STATE/'file-history'/uuid.uuid4().hex;atomic(backup,old)
    atomic(path,data,stat.S_IMODE(oldstat.st_mode));os.chown(path,oldstat.st_uid,oldstat.st_gid)
    return {'sha256':hashlib.sha256(data).hexdigest(),'previous_copy':str(backup)}

def archive(root, target, skip=()):
    """Archive a stopped server tree to target (+ .sha256) and return its sha256."""
    # Refuse links/devices so restore has an unambiguous contained tree.
    for p in root.rglob('*'):
        if p.name in skip: continue
        if p.is_symlink() or not (p.is_file() or p.is_dir()): raise ValueError('backup tree contains a link or special file')
    log('สร้าง archive '+target.name)
    with tarfile.open(str(target)+'.partial','w:gz') as tar: tar.add(root,arcname='server',filter=lambda m: None if pathlib.PurePath(m.name).name in skip else m)
    os.replace(str(target)+'.partial',target)
    with open(target,'rb') as f: sha=hashlib.file_digest(f,'sha256').hexdigest()
    log('archive '+str(round(target.stat().st_size/1048576,1))+' MiB · sha256 '+sha)
    atomic(str(target)+'.sha256',sha.encode())
    return sha

def backup(q):
    sid=ident(q['server']);m=metadata(sid);root=pathlib.Path(m['path']);folder=STATE/'backups'/sid;folder.mkdir(parents=True,exist_ok=True)
    name=time.strftime('%Y%m%dT%H%M%SZ',time.gmtime())+'-'+uuid.uuid4().hex[:8]+'.tar.gz';target=folder/name
    was_active=snapshot_active(sid)
    if was_active: log('หยุด '+unit(sid)+' ชั่วคราวเพื่อสำรองข้อมูล');run('systemctl','stop',unit(sid))
    try:
        if snapshot_active(sid): raise ValueError('server did not stop')
        sha=archive(root,target)
    finally:
        if was_active: log('เริ่ม '+unit(sid)+' อีกครั้ง');run('systemctl','start',unit(sid))
    if q.get('upload_url'):
        log('อัปโหลดไป R2: '+q.get('r2_key',''))
        u=urllib.parse.urlsplit(q['upload_url']);conn=http.client.HTTPSConnection(u.hostname,timeout=180)
        conn.putrequest('PUT',u.path+'?'+u.query);conn.putheader('Content-Length',str(target.stat().st_size));conn.endheaders()
        with open(target,'rb') as f:
            while chunk:=f.read(1024*1024): conn.send(chunk)
        response=conn.getresponse();response.read(4096)
        if response.status not in (200,201,204): raise ValueError('R2 upload failed; local backup retained')
        conn.close()
    retain=int(q.get('retain',7))
    if not 1<=retain<=365: raise ValueError('retention must be 1..365')
    for p in sorted(folder.glob('*.tar.gz'))[:-retain]: p.unlink();pathlib.Path(str(p)+'.sha256').unlink(missing_ok=True)
    return {'backup':name,'sha256':sha,'bytes':target.stat().st_size,'r2_key':q.get('r2_key','')}

def import_r2(q):
    sid=ident(q['server']);metadata(sid)
    if snapshot_active(sid) or q.get('confirm')!=sid: raise ValueError('stop server and confirm ID before importing R2 backup')
    expected=q.get('sha256','')
    if not re.fullmatch(r'[a-f0-9]{64}',expected): raise ValueError('expected SHA-256 from backup result required')
    folder=STATE/'backups'/sid;folder.mkdir(parents=True,exist_ok=True)
    name=time.strftime('%Y%m%dT%H%M%SZ',time.gmtime())+'-'+uuid.uuid4().hex[:8]+'.tar.gz'
    path=folder/name;partial=pathlib.Path(str(path)+'.partial');digest=hashlib.sha256();size=0
    try:
        with urllib.request.urlopen(q['download_url'],timeout=120) as response,open(partial,'xb') as f:
            budget=max(0,shutil.disk_usage(folder).free-256*1024*1024)
            while chunk:=response.read(1024*1024):
                size+=len(chunk)
                if size>budget: raise ValueError('insufficient disk space for R2 download')
                digest.update(chunk);f.write(chunk)
            f.flush();os.fsync(f.fileno())
        if digest.hexdigest()!=expected: raise ValueError('R2 archive checksum mismatch')
        os.rename(partial,path);atomic(str(path)+'.sha256',expected.encode())
        return restore({'server':sid,'backup':name,'confirm':sid})
    finally: partial.unlink(missing_ok=True)

def restore(q):
    sid=ident(q['server']);m=metadata(sid);root=pathlib.Path(m['path'])
    name=q['backup']
    if not re.fullmatch(r'[0-9TZ]+-[a-f0-9]{8}\.tar\.gz',name): raise ValueError('invalid backup ID')
    target=STATE/'backups'/sid/name
    if q.get('confirm')!=sid or snapshot_active(sid): raise ValueError('stop server and confirm server ID before restoring')
    log('ตรวจ sha256 ของ '+name)
    with open(target,'rb') as f: digest=hashlib.file_digest(f,'sha256').hexdigest()
    if digest!=pathlib.Path(str(target)+'.sha256').read_text(): raise ValueError('backup checksum mismatch')
    log('แตก archive ไปยัง staging directory')
    stage=pathlib.Path(tempfile.mkdtemp(prefix='.restore-',dir=BASE))
    try:
        with tarfile.open(target) as tar:
            members=tar.getmembers()
            if any(not (m.isfile() or m.isdir()) or not m.name.startswith('server') for m in members): raise ValueError('invalid archive member')
            if sum(m.size for m in members)>shutil.disk_usage(BASE).free: raise ValueError('insufficient restore disk space')
            tar.extractall(stage,filter='data')
        restored=stage/'server';account=pwd.getpwnam('mcm-game')
        for p in [restored,*restored.rglob('*')]:os.chown(p,account.pw_uid,account.pw_gid)
        previous=BASE/(sid+'.before-restore-'+uuid.uuid4().hex)
        if snapshot_active(sid): raise ValueError('server started during restore; stop it before retrying')
        log('สลับ root เดิมไปที่ '+str(previous));os.rename(root,previous)
        try: os.rename(restored,root)
        except Exception: os.rename(previous,root);raise
        return {'restored':name,'previous_root':str(previous),'state':'stopped'}
    finally: shutil.rmtree(stage)

# Platform changes that keep the world and its data: Paper and Purpur read a vanilla world (and split
# the Nether/End into their own folders); Purpur is a Paper fork. Fabric mods and Bukkit plugins do
# not carry over, and vanilla cannot read Paper's split dimensions, so other moves are refused.
PLATFORM_MOVES={('vanilla','paper'),('vanilla','purpur'),('paper','purpur'),('purpur','paper')}
STAGED='.server.jar.mcm-new'

def release(v):
    if not re.fullmatch(r'[0-9]+\.[0-9]+(?:\.[0-9]+)?', str(v)): raise ValueError('release version required')
    return tuple(int(x) for x in str(v).split('.'))

def install_java(java):
    """Path of the requested JVM, installing the Ubuntu package only when it is missing."""
    pattern='java-'+str(java)+'-openjdk-*/bin/java'
    if not list(JVMS.glob(pattern)):
        if 'ID=ubuntu' not in pathlib.Path('/etc/os-release').read_text(): raise ValueError('automated Java install supports Ubuntu only')
        log('ติดตั้ง Java '+str(java))
        run('apt-get','update',live=True)
        run('env','DEBIAN_FRONTEND=noninteractive','apt-get','install','-y','openjdk-'+str(java)+'-jre-headless',live=True)
    candidates=list(JVMS.glob(pattern))
    if len(candidates)!=1: raise ValueError('unable to locate requested Java runtime')
    return candidates[0]

def set_unit_java(sid, java_bin):
    path=UNITS/unit(sid);text=path.read_text()
    new=re.sub(r'(?m)^ExecStart=\S+',lambda _: 'ExecStart='+str(java_bin),text,count=1)
    if new==text and ('ExecStart='+str(java_bin)) not in text: raise ValueError('cannot find ExecStart in '+unit(sid))
    if new!=text: atomic(path,new.encode(),0o644);log('ให้ '+unit(sid)+' ใช้ '+str(java_bin))

def addon_warnings(root, platform, version):
    folder='mods' if platform=='fabric' else 'plugins'
    jars=sorted(p.name for p in (root/folder).glob('*.jar')) if (root/folder).is_dir() else []
    if jars: log('มี '+str(len(jars))+' ไฟล์ใน '+folder+'/ ตรวจว่าทุกตัวรองรับ '+version+' ก่อนให้ผู้เล่นเข้า: '+', '.join(jars[:20]))
    if 'MineCManagerBridge.jar' in jars and not re.fullmatch(r'1\.21(\.[0-9]+)?',version): log('Paper bridge รองรับ 1.21.x เท่านั้น จะไม่ทำงานบน '+version)
    return jars

def start_after(sid, start):
    if not start: log(unit(sid)+' หยุดอยู่ตามเดิม · เริ่มเองเมื่อพร้อม');return None
    run('systemctl','start',unit(sid),live=True);ready=follow_journal(sid)
    log('Minecraft พร้อมใช้งาน' if ready else 'ยังไม่พบข้อความ Done · ตรวจ logs หรือย้อนกลับด้วย backup ก่อน migrate')
    return ready

def migrate(q):
    """Move a server to a newer release (or a compatible platform), keeping its world.
    Order: resolve + download + verify the new JAR while the server still runs; then stop, archive
    the whole tree, swap the JAR (and the unit's Java) and start. The archive is the way back."""
    sid=ident(q['server']);m=metadata(sid);root=pathlib.Path(m['path'])
    if q.get('confirm')!=sid: raise ValueError('confirm server ID before migrating')
    if q.get('rollback') is True: return migrate_rollback(sid,m,root,q)
    old_platform=m.get('platform');old_version=str(m.get('version',''))
    platform=q.get('platform') or old_platform;version=str(q.get('version',''))
    if platform!=old_platform and (old_platform,platform) not in PLATFORM_MOVES:
        raise ValueError('cannot migrate '+str(old_platform)+' to '+str(platform)+': only vanilla→Paper/Purpur and Paper↔Purpur keep the world and add-ons')
    if release(version)<release(old_version):
        raise ValueError('downgrade refused: Minecraft cannot load a world saved by a newer release; restore a backup instead')
    if still_starting(unit(sid)): raise ValueError(unit(sid)+' is still starting; wait until Minecraft logs Done, then try again')
    log('ย้าย '+sid+' จาก '+str(old_platform)+' '+old_version+' ไป '+str(platform)+' '+version)
    url,checksum,algorithm,java,build=resolve(platform,version)
    if (platform,version,build)==(old_platform,old_version,str(m.get('build',''))): raise ValueError('server already runs this platform, release and build')
    log('พบ build '+build+' · ต้องใช้ Java '+str(java)+(' (เดิม '+str(m.get('java'))+')' if java!=m.get('java') else ''))
    java_bin=install_java(java)
    staged=root/STAGED;was_active=False;stopped=False;swapped=False
    try:
        download_jar(url,checksum,algorithm,staged)
        was_active=snapshot_active(sid)
        if was_active: log('หยุด '+unit(sid)+' เพื่อ migrate');run('systemctl','stop',unit(sid),live=True);stopped=True
        if snapshot_active(sid): raise ValueError('server did not stop')
        folder=STATE/'backups'/sid;folder.mkdir(parents=True,exist_ok=True)
        name=time.strftime('%Y%m%dT%H%M%SZ',time.gmtime())+'-'+uuid.uuid4().hex[:8]+'.tar.gz'
        log('สำรองทั้ง server ก่อน migrate (ใช้ย้อนกลับได้)')
        sha=archive(root,folder/name,skip=(STAGED,))
        account=pwd.getpwnam('mcm-game');os.chown(staged,account.pw_uid,account.pw_gid);os.chmod(staged,0o640)
        os.replace(staged,root/'server.jar');swapped=True
        log('เปลี่ยน server.jar เป็น '+str(platform)+' '+version+' build '+build)
        if java!=m.get('java'): set_unit_java(sid,java_bin)
        if old_platform=='vanilla' and platform!='vanilla': log(str(platform)+' จะแยก Nether/End ออกเป็น world_nether และ world_the_end เองตอนเริ่มครั้งแรก')
        jars=addon_warnings(root,platform,version)
        previous={k:m.get(k) for k in ('platform','version','build','java','sha256')}|{'backup':name,'backup_sha256':sha}
        record=m|dict(platform=platform,version=version,build=build,java=java,sha256=hashlib.sha256((root/'server.jar').read_bytes()).hexdigest(),previous=previous)
        atomic(STATE/'servers'/(sid+'.json'),json.dumps(record).encode())
        run('systemctl','daemon-reload',live=True)
    except Exception:
        staged.unlink(missing_ok=True)
        # Nothing changed yet: put the server back the way it was.
        if stopped and not swapped: log('migrate ไม่สำเร็จ เริ่ม '+unit(sid)+' เวอร์ชันเดิมอีกครั้ง');run('systemctl','start',unit(sid))
        raise
    ready=start_after(sid,was_active or q.get('start') is True)
    return record|{'backup':name,'ready':ready,'addons':jars}

def migrate_rollback(sid, m, root, q):
    """Undo the last migration: restore its pre-migration archive and the previous JAR's Java."""
    prev=m.get('previous')
    if not isinstance(prev,dict) or not prev.get('backup'): raise ValueError('no migration to roll back on this server')
    if not (STATE/'backups'/sid/prev['backup']).exists(): raise ValueError('pre-migration backup '+prev['backup']+' no longer exists (pruned by retention); restore another backup instead')
    if still_starting(unit(sid)): raise ValueError(unit(sid)+' is still starting; wait until Minecraft logs Done, then try again')
    java_bin=install_java(prev['java'])
    was_active=snapshot_active(sid)
    if was_active: log('หยุด '+unit(sid)+' เพื่อย้อนกลับ');run('systemctl','stop',unit(sid),live=True)
    log('ย้อน '+sid+' กลับเป็น '+str(prev['platform'])+' '+str(prev['version'])+' จาก '+prev['backup'])
    result=restore({'server':sid,'backup':prev['backup'],'confirm':sid})
    set_unit_java(sid,java_bin)
    record={k:v for k,v in m.items() if k!='previous'}|{k:prev[k] for k in ('platform','version','build','java','sha256')}
    atomic(STATE/'servers'/(sid+'.json'),json.dumps(record).encode())
    run('systemctl','daemon-reload',live=True)
    log('เก็บ server ที่ migrate แล้วไว้ที่ '+result['previous_root']+' (ลบเองเมื่อไม่ต้องการ)')
    ready=start_after(sid,was_active or q.get('start') is True)
    return record|{'rolled_back':prev['backup'],'migrated_root':result['previous_root'],'ready':ready}

def main(q):
    if os.geteuid()!=0: raise ValueError('root or sudo access required')
    log('โปรแกรมควบคุมทำงานบน '+socket.gethostname()+' · action '+str(q.get('action')))
    if q['action'] == 'metrics':
        # Read-only, so no control lock: the dashboard gets usage and installed servers in one call.
        return metrics()|{'servers':server_list()}
    STATE.mkdir(mode=0o700,parents=True,exist_ok=True)
    with open(STATE/'control.lock','a') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        for d in ('servers','file-history','backups'): (STATE/d).mkdir(mode=0o700,exist_ok=True)
        if BASE.is_dir(): ensure_base()
        action=q['action']
        if action=='servers':return {'servers':server_list()}
        if action=='deploy':return deploy(q)
        if action=='vm-agent-install':return vm_agent_install(q)
        if action in ('files','read','write'):return file_action(q)
        if action=='backup':return backup(q)
        if action=='restore':return restore(q)
        if action=='migrate':return migrate(q)
        if action=='r2-restore':return import_r2(q)
        if action=='backups':
            sid=ident(q['server']);return {'backups':[{'name':p.name,'bytes':p.stat().st_size} for p in (STATE/'backups'/sid).glob('*.tar.gz')]}
        if action=='service':return service_action(q)
        if action=='command':
            command=q.get('command','')
            if not command or len(command)>8192 or q.get('confirm')!='ROOT':raise ValueError('explicit ROOT confirmation required')
            # Deliberately privileged, separately authorized OS administrator operation.
            return {'output':run('timeout','120','bash','-lc',command,timeout=130)}
        raise ValueError('unknown action')

if __name__=='__main__':
    try:
        for line in sys.stdin:
            if line.rstrip('\n')=='MCM_INPUT_V1': break
        else: raise ValueError('missing input frame')
        print(json.dumps(main(json.load(sys.stdin))))
    except Exception as e:
        # Avoid leaking file contents, credentials or presigned URLs from exceptions.
        safe = str(e) if isinstance(e,ValueError) else type(e).__name__ + ': remote operation failed'
        print(json.dumps({'error':safe}))
