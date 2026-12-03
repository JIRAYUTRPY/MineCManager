'use strict';
const { $, value: v, bind, run, show } = Panel;
const api = (path, method, body) => Panel.api('/v1/fleet/' + path, method, body);
let fileHash = '',
  fileTarget = '';
// Live console (Jenkins-style progressive text): polls /v1/fleet/logs/<id>?since=N.
let consoleSeq = 0;
const statusText = {
  queued: 'รอคิว',
  waiting: 'รอเริ่ม',
  running: 'กำลังทำงาน',
  succeeded: 'สำเร็จ',
  failed: 'ล้มเหลว',
  interrupted: 'ถูกขัดจังหวะ'
};
function consoleBox() {
  let box = $('jobConsole');
  if (!box) {
    box = document.createElement('section');
    box.id = 'jobConsole';
    box.className = 'console';
    box.innerHTML =
      '<header><h2></h2><span class="state"></span><label><input type="checkbox" checked> เลื่อนตาม</label><button type="button">ปิด</button></header><pre aria-live="polite"></pre>';
    box.querySelector('button').onclick = () => {
      consoleSeq++;
      box.hidden = true;
    };
    const anchor = document.querySelector('main > .output');
    anchor ? anchor.before(box) : document.querySelector('main')?.append(box);
  }
  box.hidden = false;
  return box;
}
async function follow(id, title, settled) {
  const seq = ++consoleSeq,
    box = consoleBox(),
    pre = box.querySelector('pre'),
    state = box.querySelector('.state'),
    auto = box.querySelector('input');
  box.querySelector('h2').textContent = title;
  pre.replaceChildren();
  let since = 0,
    finished = false,
    extra = 0;
  settled?.finally(() => (finished = true));
  while (seq === consoleSeq) {
    let r;
    try {
      r = await api('logs/' + id + '?since=' + since);
    } catch (e) {
      state.textContent = 'อ่าน log ไม่ได้: ' + e.message;
      return;
    }
    if (seq !== consoleSeq) return;
    if (r.lines.length) {
      if (r.lines[0].n > since) pre.append('… ข้าม ' + (r.lines[0].n - since) + ' บรรทัดเก่า …\n');
      pre.append(
        r.lines.map((l) => '[' + new Date(l.t).toLocaleTimeString() + '] ' + l.text).join('\n') + '\n'
      );
      if (auto.checked) pre.scrollTop = pre.scrollHeight;
    }
    since = r.next;
    state.textContent = statusText[r.status] || r.status;
    state.dataset.status = r.status;
    if (r.done || (finished && extra++ > 0)) return;
    await new Promise((res) => setTimeout(res, 1000));
  }
}
async function hosts() {
  if (!$('host')) return;
  const rows = await api('hosts');
  $('host').replaceChildren(
    ...rows.map((h) => {
      const o = document.createElement('option');
      o.value = h.id;
      o.textContent = h.id + ' · ' + (h.private_ip || h.public_ip || h.address);
      return o;
    })
  );
  Panel.restore('host');
}
async function jobs() {
  if (!$('jobRows')) return;
  const all = await api('jobs');
  const rows = all.filter((j) => !v('jobStatus') || j.status === v('jobStatus'));
  $('jobRows').replaceChildren(
    ...rows.map((j) => {
      const tr = document.createElement('tr');
      for (const value of [(j.host || 'Cloudflare') + ' / ' + j.action, j.status, new Date(j.created).toLocaleString()]) {
        const td = document.createElement('td');
        if (value === j.status) {
          const badge = document.createElement('span');
          badge.className = 'status-badge';
          badge.dataset.status = j.status;
          badge.textContent = statusText[j.status] || j.status;
          td.append(badge);
        } else td.textContent = value;
        tr.append(td);
      }
      const td = document.createElement('td'),
        b = document.createElement('button'),
        l = document.createElement('button');
      b.textContent = 'ดู';
      b.onclick = () => show(j);
      l.textContent = 'Console';
      l.onclick = () => follow(j.id, (j.host || 'Cloudflare') + ' / ' + j.action);
      td.append(b, ' ', l);
      tr.append(td);
      return tr;
    })
  );
}
async function job(action, input = {}, wait = false) {
  const cloud = ['dns', 'r2-list', 'r2-download'].includes(action);
  if (!cloud && !v('host')) throw Error('เลือก VM ก่อน');
  const j = await api('jobs', 'POST', { host: cloud ? '' : v('host'), action, input });
  show(j);
  follow(j.id, (j.host || 'Cloudflare') + ' / ' + action);
  await jobs();
  if (!wait) return j;
  for (let i = 0; i < 600; i++) {
    await new Promise((r) => setTimeout(r, 1000));
    const s = await api('jobs/' + j.id);
    if (s.status === 'succeeded') {
      show(s.result);
      await jobs();
      return s.result;
    }
    if (['failed', 'interrupted'].includes(s.status)) throw Error(s.error);
  }
  throw Error('งานยังทำอยู่ ดูสถานะในรายการงาน');
}
let shownRelease = null,
  updateTimer,
  releaseSequence = 0;
function clearRelease() {
  ++releaseSequence;
  clearTimeout(updateTimer);
  shownRelease = null;
  $('composeUpdate').hidden = true;
  $('managedUpdate').hidden = false;
  $('releaseInfo').textContent = 'กำลังโหลดสถานะ';
  $('applyRelease').disabled = true;
}
function updatePath() {
  const id = v('updateTarget');
  return 'updates' + (id ? '?node=' + encodeURIComponent(id) : '');
}
async function refreshRelease(data, reportError = false) {
  const path = updatePath(),
    seq = ++releaseSequence;
  const waiting = shownRelease && ['queued', 'applying'].includes(shownRelease.phase);
  clearTimeout(updateTimer);
  try {
    const s = await api(path, data ? 'POST' : 'GET', data);
    if (seq !== releaseSequence || path !== updatePath()) return;
    shownRelease = s;
    const compose = !v('updateTarget') && s.update_method === 'compose';
    $('composeUpdate').hidden = !compose;
    $('managedUpdate').hidden = compose;
    if (compose) {
      $('releaseInfo').textContent = 'Panel นี้อัปเดตผ่าน Docker Compose บน Panel VM';
      $('applyRelease').disabled = true;
      return;
    }
    const labels = {
      installed: 'ติดตั้งแล้ว',
      queued: 'รอดำเนินการ',
      applying: 'กำลังอัปเดต',
      succeeded: 'อัปเดตสำเร็จ',
      failed: 'อัปเดตไม่สำเร็จ',
      rollback_failed: 'ต้องตรวจการกู้คืน'
    };
    const busy = ['queued', 'applying'].includes(s.phase);
    $('releaseInfo').textContent = [
      'ติดตั้ง ' + s.installed,
      'GitHub Latest ' +
        (s.latest || (s.check_error ? 'ตรวจไม่สำเร็จ' : s.checked ? 'ยังไม่มี stable release' : 'ยังไม่ได้ตรวจ')),
      s.checked ? 'ตรวจเมื่อ ' + new Date(s.checked).toLocaleString('th-TH') : '',
      labels[s.phase] || s.phase,
      s.check_error || s.message
    ]
      .filter(Boolean)
      .join(' · ');
    $('applyRelease').disabled = !s.available || busy || s.phase === 'rollback_failed';
    if (busy) updateTimer = setTimeout(() => refreshRelease(), 3000);
  } catch (e) {
    if (seq !== releaseSequence) return;
    $('releaseInfo').textContent = e.message;
    $('applyRelease').disabled = true;
    if (waiting) updateTimer = setTimeout(() => refreshRelease(), 5000);
    if (reportError) throw e;
  }
}
async function loadReleaseTargets() {
  clearRelease();
  const seq = releaseSequence;
  try {
    const nodes = await api('update-targets');
    if (seq !== releaseSequence) return;
    $('updateTarget').replaceChildren(
      new Option('Panel', ''),
      ...nodes.map((id) => new Option('เครื่องเกม · ' + id, id))
    );
    Panel.restore('updateTarget');
    await refreshRelease();
  } catch (e) {
    if (seq === releaseSequence) $('releaseInfo').textContent = e.message;
  }
}
$('updateTarget')?.addEventListener('change', () => {
  clearRelease();
  refreshRelease();
});
bind('checkRelease', () => refreshRelease({ action: 'check' }, true));
bind('releaseStatus', () => refreshRelease(undefined, true));
bind('applyRelease', async () => {
  const target = shownRelease && shownRelease.latest;
  if (!target || $('applyRelease').disabled) return;
  const name = v('updateTarget');
  const effect = name
    ? 'เกมที่เปิดอยู่จะรีสตาร์ต'
    : 'Panel จะรีสตาร์ตและอาจขัดจังหวะงาน Fleet ที่กำลังทำอยู่';
  if (!await Panel.ask('อัปเดต ' + (name || 'Panel') + ' เป็น ' + target + '? ' + effect)) return;
  $('applyRelease').disabled = true;
  await refreshRelease({ action: 'apply', version: target }, true);
});

for (const field of ['privateIP', 'publicIP', 'port', 'fingerprint']) {
  $(field)?.addEventListener('input', () => {
    $('trust').checked = false;
  });
}
// Credentials and the host action menu appear once a fingerprint is present (discovered or pasted).
function syncCredentials() {
  const ready = /^SHA256:[A-Za-z0-9+/]{43}$/.test(v('fingerprint'));
  $('credentials').hidden = !ready;
  $('credentialsHint').hidden = ready;
  if (!ready) $('hostMenu').open = false;
}
if ($('credentials')) {
  $('fingerprint').addEventListener('input', syncCredentials);
  $('hostMenu').addEventListener('click', (e) => {
    if (e.target.closest('[role=menuitem]')) $('hostMenu').open = false;
  });
  document.addEventListener('click', (e) => {
    if ($('hostMenu').open && !$('hostMenu').contains(e.target)) $('hostMenu').open = false;
  });
  syncCredentials();
}
bind('discover', async () => {
  const target = { private_ip: v('privateIP'), public_ip: v('publicIP'), port: Number(v('port')) };
  if (!target.private_ip && !target.public_ip) throw Error('ใส่ Private IP หรือ Public IP');
  $('trust').checked = false;
  const result = await consoled('discover', 'POST', target, 'ดึง SSH fingerprint');
  if (target.private_ip !== v('privateIP') || target.public_ip !== v('publicIP') || target.port !== Number(v('port')))
    return;
  $('fingerprint').value = result.fingerprint;
  $('trust').checked = false;
  syncCredentials();
  show({ fingerprint: result.fingerprint, answered_from: result.address });
});

function hostInput() {
  if (!$('trust').checked) throw Error('ตรวจสอบ SSH fingerprint กับ VM console ก่อน');
  return {
    id: v('hostID'),
    public_ip: v('publicIP'),
    private_ip: v('privateIP'),
    port: Number(v('port')),
    user: v('user'),
    fingerprint: v('fingerprint'),
    password: $('password').value,
    private_key: $('privateKey').value
  };
}
// Discovery and enrollment are synchronous requests; their console is keyed by a client-chosen random ID.
function consoled(path, method, input, title) {
  const id = [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, '0')).join(''),
    request = api(path + '?log=' + id, method, input);
  follow('enroll-' + id, title, request);
  return request;
}
const enroll = (path, method, input) => consoled(path, method, input, 'เชื่อมต่อ VM ' + input.id);
bind('testHost', async () => {
  const input = hostInput();
  const result = await enroll('hosts/test', 'POST', input);
  show({ vm: result.id, private_ip: result.private_ip, public_ip: result.public_ip, metrics: result.metrics });
});
async function saveHost(method) {
  const input = hostInput();
  const result = await enroll('hosts', method, input);
  $('password').value = '';
  $('privateKey').value = '';
  await hosts();
  $('host').value = result.id;
  await Panel.remember('host');
  renderMetrics(result.metrics);
  show({ vm: result.id, private_ip: result.private_ip, public_ip: result.public_ip, metrics: result.metrics });
}
bind('addHost', () => saveHost('POST'));
bind('replaceHost', async () => {
  if (await Panel.ask('เปลี่ยนข้อมูลการเชื่อมต่อของ ' + v('hostID') + '?')) return saveHost('PUT');
});
bind('deleteHost', async () => {
  if (await Panel.ask('นำ ' + v('host') + ' ออกจาก Panel?')) {
    await api('hosts/' + v('host'), 'DELETE');
    await hosts();
    await Panel.remember('host');
    $('metricsView').replaceChildren();
  }
});
$('host')?.addEventListener('change', () => $('metricsView')?.replaceChildren());
function renderMetrics(m) {
  const usedGiB = (total, available) =>
    ((total - available) / 2 ** 30).toFixed(1) + ' / ' + (total / 2 ** 30).toFixed(1) + ' GiB';
  const rows = [
    ['CPU', m.cpu_count + ' cores · ' + m.cpu_percent + '%'],
    ['RAM', usedGiB(m.ram_total, m.ram_available)],
    ['Disk', usedGiB(m.disk_total, m.disk_free)],
    ['Uptime', (m.uptime_seconds / 3600).toFixed(1) + ' h']
  ];
  $('metricsView').replaceChildren(
    ...rows.map(([title, value]) => {
      const card = document.createElement('div');
      card.className = 'badge';
      card.textContent = title + ': ' + value;
      return card;
    })
  );
}
// Release picker: newest first from the Panel's cached upstream list. If the Panel cannot reach
// the platform API, the picker turns into a text box so a release can still be typed.
let versionSeq = 0;
async function loadVersions() {
  if (!$('version')) return;
  const seq = ++versionSeq;
  let list;
  try {
    list = (await api('versions?platform=' + v('platform'))).versions;
  } catch {
    if (seq !== versionSeq || $('version').tagName === 'INPUT') return;
    const input = document.createElement('input');
    input.id = 'version';
    input.placeholder = 'โหลดรายการไม่ได้ พิมพ์เอง เช่น 1.21.11';
    $('version').replaceWith(input);
    return;
  }
  if (seq !== versionSeq) return;
  let picker = $('version');
  if (picker.tagName !== 'SELECT') {
    picker = document.createElement('select');
    picker.id = 'version';
    $('version').replaceWith(picker);
  }
  const keep = picker.value;
  picker.replaceChildren(...list.map((r, i) => new Option(i ? r : r + ' (ล่าสุด)', r)));
  if (list.includes(keep)) picker.value = keep;
}
$('platform')?.addEventListener('change', loadVersions);
loadVersions();
async function displayMetrics() {
  const id = v('host');
  const result = await job('metrics', {}, true);
  if (id === v('host')) renderMetrics(result);
}
bind('metrics', displayMetrics);
bind('hostServers', () => job('servers', {}, true));
bind('deploy', async () => {
  if (!$('eula').checked) throw Error('ต้องยอมรับ EULA');
  if (!(await Panel.ask('ติดตั้ง Minecraft บน ' + v('host') + '?'))) return;
  const sid = v('serverID');
  await job(
    'deploy',
    { server: sid, platform: v('platform'), version: v('version'), ram_mb: Number(v('ram')), port: Number(v('gamePort')), eula: true },
    true
  );
  await loadServers(true, sid);
});
document.querySelectorAll('[data-verb]').forEach(
  (b) =>
    (b.onclick = run(async () => {
      const verb = b.dataset.verb;
      if (!['logs', 'status'].includes(verb) && !(await Panel.ask(verb + ' ' + v('service') + '?'))) return;
      const result = await job('service', { service: v('service'), verb, confirm: v('service') }, true);
      if (!['logs', 'status'].includes(verb)) await loadServers(true);
      return result;
    }))
);
// Installed servers: shown from the Panel's last reading (GET /status), refreshed from the VM
// with a read-only "servers" job when older than a minute or on request.
const serverUnit = (sid) => 'mcm-' + sid + '.service';
function pickServer(sid) {
  $('service').value = serverUnit(sid);
  for (const tr of $('serverRows').children) tr.setAttribute('aria-selected', String(tr.dataset.server === sid));
}
function renderServers(st) {
  const list = st?.servers || [];
  $('serverRows').replaceChildren(
    ...list.map((sv) => {
      const tr = document.createElement('tr'),
        pick = document.createElement('button');
      tr.dataset.server = sv.server;
      for (const text of [sv.server, sv.platform + ' ' + sv.version, sv.port, sv.ram_mb + ' MiB']) {
        const td = document.createElement('td');
        td.textContent = text;
        tr.append(td);
      }
      const state = document.createElement('td');
      state.className = 'server-state';
      state.dataset.active = String(sv.active);
      state.textContent = sv.active ? 'รันอยู่' : 'หยุดอยู่';
      pick.type = 'button';
      pick.textContent = 'เลือก';
      pick.onclick = () => pickServer(sv.server);
      const td = document.createElement('td');
      td.append(pick);
      tr.append(state, Panel.agentCell(st, sv, () => connectAgent(sv)), td);
      return tr;
    })
  );
  $('serversEmpty').hidden = !st?.servers_seen || list.length > 0;
  $('serversSeen').textContent = st?.servers_seen ? 'อ่านจาก VM ' + new Date(st.servers_seen).toLocaleTimeString() : '';
  // Point the controls at an installed server unless one is already chosen.
  if (list.length && !list.some((sv) => serverUnit(sv.server) === v('service'))) pickServer(list[0].server);
  else if (list.some((sv) => serverUnit(sv.server) === v('service'))) pickServer(v('service').slice(4, -8));
}
let serversSeq = 0;
async function loadServers(refresh = false, select) {
  if (!$('serverRows') || !v('host')) return;
  const seq = ++serversSeq,
    host = v('host'),
    current = async () => (await api('status')).find((s) => s.host.id === host);
  let st = await current();
  if (seq !== serversSeq) return;
  renderServers(st);
  if (!refresh && st?.servers_seen && Date.now() - new Date(st.servers_seen) < 60e3) return;
  $('serversSeen').textContent = 'กำลังอ่านรายการจาก VM…';
  const j = await api('jobs', 'POST', { host, action: 'servers', input: {} });
  for (let i = 0; i < 300; i++) {
    await new Promise((r) => setTimeout(r, 1000));
    const s = await api('jobs/' + j.id);
    if (['failed', 'interrupted'].includes(s.status)) throw Error(s.error);
    if (s.status === 'succeeded') break;
  }
  if (seq !== serversSeq) return;
  st = await current();
  renderServers(st);
  if (select && st?.servers?.some((sv) => sv.server === select)) pickServer(select);
}
// Agent for a Fleet server: the Panel installs mcm-agent over SSH and registers the node.
async function connectAgent(sv) {
  const host = v('host');
  if (!(await Panel.ask('ติดตั้ง Agent ให้ ' + sv.server + ' บน ' + host + '? Panel จะติดตั้ง mcm-agent ผ่าน SSH (ฟังเฉพาะ 127.0.0.1) แล้วลงทะเบียน node ' + host + '-' + sv.server))) return;
  const restart = Panel.bridgeFits(sv) && sv.active && (await Panel.ask('รีสตาร์ต ' + sv.server + ' หลังติดตั้งเพื่อโหลด Paper bridge (ใช้กับหน้าผู้เล่นและ inventory)? ผู้เล่นจะหลุดชั่วคราว'));
  await job('agent-install', { server: sv.server, restart }, true);
  await loadServers(true);
}
bind('refreshServers', () => loadServers(true));
$('serverRows') && $('host').addEventListener('change', run(() => loadServers()));
bind('listFiles', () => job('files', { path: v('path') }, true));
bind('readFile', async () => {
  const target = v('host') + ':' + v('path');
  const x = await job('read', { path: v('path') }, true);
  $('fileContent').value = new TextDecoder('utf-8', { fatal: true }).decode(
    Uint8Array.from(atob(x.content), (c) => c.charCodeAt(0))
  );
  fileHash = x.sha256;
  fileTarget = target;
});
bind('saveFile', async () => {
  if (!fileHash || fileTarget !== v('host') + ':' + v('path')) throw Error('อ่านไฟล์นี้ก่อน');
  if (!await Panel.ask('บันทึก ' + v('path') + '?')) return;
  let str = '';
  for (const b of new TextEncoder().encode($('fileContent').value)) str += String.fromCharCode(b);
  const x = await job(
    'write',
    { path: v('path'), confirm: v('path'), sha256: fileHash, content: btoa(str) },
    true
  );
  fileHash = x.sha256;
});
bind('runCommand', async () => {
  if (await Panel.askText('คำสั่งนี้รันระดับ root บน ' + v('host') + ' พิมพ์ ROOT เพื่อยืนยัน') === 'ROOT')
    return job('command', { command: $('command').value, confirm: 'ROOT' }, true);
});
bind('saveCloud', async () => {
  await api('cloud', 'PUT', {
    token: v('cfToken'),
    account: v('account'),
    bucket: v('bucket'),
    access_key: v('accessKey'),
    secret_key: v('secretKey')
  });
  for (const id of ['cfToken', 'accessKey', 'secretKey']) $(id).value = '';
  show(await api('cloud'));
});
bind('cloudStatus', async () => show(await api('cloud')));
bind('zones', async () => show(await api('zones')));
bind('saveDNS', async () => {
  if (!await Panel.ask('เปลี่ยน Cloudflare DNS ของ ' + v('dnsName') + '?')) return;
  return job(
    'dns',
    {
      zone: v('zone'),
      name: v('dnsName'),
      type: v('dnsType'),
      content: v('dnsContent'),
      record_id: v('recordID'),
      web: $('webProxy').checked,
      ...(v('dnsType') === 'SRV' ? { data: JSON.parse($('srv').value) } : {})
    },
    true
  );
});
bind('backupNow', async () => {
  if (await Panel.ask('หยุด server ชั่วคราวเพื่อสำรอง แล้วเริ่มกลับ?'))
    return job('backup', { server: v('serverID'), retain: Number(v('retain')), r2: $('r2').checked });
});
bind('saveSchedule', async () => {
  if (await Panel.ask('เปิด schedule ที่หยุด server ชั่วคราวตามเวลา?'))
    show(
      await api('schedules', 'PUT', {
        id: v('scheduleID'),
        host: v('host'),
        server: v('serverID'),
        every_hours: Number(v('hours')),
        retain: Number(v('retain')),
        r2: $('r2').checked,
        enabled: true
      })
    );
});
bind('schedules', async () => show(await api('schedules')));
bind('removeSchedule', async () => {
  if (await Panel.ask('ลบ schedule นี้?')) show(await api('schedules/' + v('scheduleID'), 'DELETE'));
});
bind('backups', () => job('backups', { server: v('serverID') }, true));
bind('restore', async () => {
  const sid = v('serverID');
  if (await Panel.askText('พิมพ์ Server ID เพื่อยืนยัน restore (ต้องหยุด server ก่อน)') === sid)
    return job('restore', { server: sid, backup: v('backupName'), confirm: sid });
});
bind('r2List', () => job('r2-list', {}, true));
bind('r2Download', () => job('r2-download', { key: v('r2Key') }, true));
bind('r2Restore', async () => {
  const sid = v('serverID');
  if (await Panel.askText('พิมพ์ Server ID เพื่อยืนยัน restore จาก R2') === sid)
    return job('r2-restore', { server: sid, key: v('r2Key'), sha256: v('r2SHA'), confirm: sid });
});
bind('refreshJobs', jobs);
$('jobStatus')?.addEventListener('change', run(jobs));
run(async () => {
  await hosts();
  await loadServers();
  if ($('jobRows')) {
    await jobs();
    setInterval(() => jobs().catch(() => {}), 5000);
  }
  if ($('updateTarget')) await loadReleaseTargets();
})();
