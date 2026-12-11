'use strict';
const { $, value: v, bind, run, show } = Panel;
const api = (path, method, body) => Panel.api('/v1/fleet/' + path, method, body);
let fileHash = '',
  fileTarget = '';
const { follow, statusText } = Panel;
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
// Jobs page: 50 per page from the Panel, filtered there (status, action, VM in the URL). The live
// stream only updates the status of rows on screen and offers new jobs, so pages never shift.
let jobList = [];
const jobFilters = ['jobStatus', 'jobAction', 'jobHost'],
  jobParam = { jobStatus: 'status', jobAction: 'action', jobHost: 'host' };
let jobUpto = '';
const jobPages =
  $('jobRows') &&
  Panel.pager($('jobRows').closest('.scroll'), async (page, upto) => {
    const q = new URLSearchParams({ page });
    if (upto) q.set('upto', upto);
    for (const id of jobFilters) if (v(id)) q.set(jobParam[id], v(id));
    const data = await Panel.api('/v1/fleet/jobs?' + q);
    jobList = data.items;
    if (page === 1 || !upto) jobUpto = data.upto;
    const picked = v('jobAction');
    $('jobAction').replaceChildren(new Option('ทั้งหมด', ''), ...data.actions.map((a) => new Option(a, a)));
    $('jobAction').value = picked;
    $('jobsNew').hidden = true;
    renderJobs();
    return data;
  });
function renderJobs() {
  if (!$('jobRows')) return;
  const rows = jobList;
  $('jobRows').replaceChildren(
    ...rows.map((j) => {
      const tr = document.createElement('tr');
      for (const value of [(j.host || 'Panel') + ' / ' + j.action, j.status, new Date(j.created).toLocaleString()]) {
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
      b.onclick = run(async () => show(await api('jobs/' + j.id)));
      l.textContent = 'ดู log';
      l.onclick = () => follow(j.id, (j.host || 'Panel') + ' / ' + j.action, undefined, true);
      td.append(b, ' ', l);
      tr.append(td);
      return tr;
    })
  );
}
async function jobs() {
  if (jobPages) await jobPages.go(1);
}
async function job(action, input = {}, wait = false) {
  const cloud = Panel.panelJobs.includes(action);
  if (!cloud && !v('host')) throw Error('เลือก VM ก่อน');
  const j = await api('jobs', 'POST', { host: cloud ? '' : v('host'), action, input });
  show(j);
  follow(j.id, (j.host || 'Panel') + ' / ' + action);
  if (!wait) return j;
  const result = await Panel.waitJob(j.id);
  show(result);
  return result;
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
// Release pickers: newest first from the Panel's cached upstream list. If the Panel cannot reach
// the platform API, the picker turns into a text box so a release can still be typed. `min` keeps
// only releases at or above it (a world never moves to an older release).
const releaseParts = (r) => r.split('.').map(Number);
const releaseCmp = (a, b) => {
  const x = releaseParts(a),
    y = releaseParts(b);
  for (let i = 0; i < Math.max(x.length, y.length); i++) if ((x[i] || 0) !== (y[i] || 0)) return (x[i] || 0) - (y[i] || 0);
  return 0;
};
const versionSeq = {};
async function fillVersions(id, platform, min = '') {
  if (!$(id)) return;
  const seq = (versionSeq[id] = (versionSeq[id] || 0) + 1);
  let list;
  try {
    list = (await api('versions?platform=' + platform)).versions;
  } catch {
    if (seq !== versionSeq[id] || $(id).tagName === 'INPUT') return;
    const input = document.createElement('input');
    input.id = id;
    input.placeholder = 'โหลดรายการไม่ได้ พิมพ์เอง เช่น 1.21.11';
    $(id).replaceWith(input);
    return;
  }
  if (seq !== versionSeq[id]) return;
  let picker = $(id);
  if (picker.tagName !== 'SELECT') {
    picker = document.createElement('select');
    picker.id = id;
    $(id).replaceWith(picker);
  }
  const keep = picker.value;
  if (min) list = list.filter((r) => releaseCmp(r, min) >= 0);
  picker.replaceChildren(...list.map((r, i) => new Option(r + (i ? '' : ' (ล่าสุด)') + (r === min ? ' (ปัจจุบัน · อัปเดต build)' : ''), r)));
  if (list.includes(keep)) picker.value = keep;
}
const loadVersions = () => $('platform') && fillVersions('version', v('platform'));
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
    {
      server: sid,
      platform: v('platform'),
      version: v('version'),
      ram_mb: Number(v('ram')),
      port: Number(v('gamePort')),
      eula: true,
      ...(v('deployZone') ? { dns_zone: v('deployZone'), dns_name: v('deploySub') } : {})
    },
    true
  );
  pickAfterUpdate = sid;
});
// Live view of the selected VM: its agent, metrics and installed servers, pushed by the Panel
// as the agent reports them. Until a VM has a connected agent, every VM action is disabled.
let statusByHost = {},
  pickAfterUpdate = '',
  serverList = [];
const serverUnit = (sid) => 'mcm-' + sid + '.service';
const verbText = { start: 'เริ่ม', restart: 'รีสตาร์ต', stop: 'หยุด', status: 'สถานะ' };
// serverAction runs a service verb on one server of the selected VM, after confirmation.
async function serverAction(sv, verb) {
  const unit = serverUnit(sv.server);
  if (verb !== 'status' && !(await Panel.ask(verbText[verb] + ' ' + sv.server + ' บน ' + v('host') + '?'))) return;
  return job('service', { service: unit, verb, confirm: unit }, true);
}
// Migrate dialog for one server. Platform moves mirror remote.py's PLATFORM_MOVES.
const platformMoves = { vanilla: ['vanilla', 'paper', 'purpur'], paper: ['paper', 'purpur'], purpur: ['purpur', 'paper'], fabric: ['fabric'] };
let migrating = null;
function openMigrate(sv) {
  migrating = sv;
  $('migrateFrom').textContent = sv.server + ' ใช้ ' + sv.platform + ' ' + sv.version + (sv.build ? ' (build ' + sv.build + ')' : '');
  $('migratePlatform').replaceChildren(...(platformMoves[sv.platform] || [sv.platform]).map((p) => new Option(p === sv.platform ? p + ' (เดิม)' : p, p)));
  fillVersions('migrateVersion', sv.platform, sv.version);
  $('migrateDialog').showModal();
}
$('migratePlatform')?.addEventListener('change', () => migrating && fillVersions('migrateVersion', v('migratePlatform'), migrating.version));
bind('migrate', async () => {
  const sv = migrating;
  if (!sv || !v('migrateVersion')) return;
  const to = v('migratePlatform') + ' ' + v('migrateVersion');
  const msg = 'เปลี่ยน ' + sv.server + ' จาก ' + sv.platform + ' ' + sv.version + ' เป็น ' + to + '\nระบบจะสำรองทั้ง server ก่อน และหยุด server ระหว่างเปลี่ยน\nพิมพ์ Server ID เพื่อยืนยัน';
  const input = { server: sv.server, platform: v('migratePlatform'), version: v('migrateVersion'), confirm: sv.server };
  $('migrateDialog').close();
  if ((await Panel.askText(msg)) !== sv.server) return;
  await job('migrate', input, true);
});
async function rollback(sv) {
  const prev = sv.previous;
  const msg = 'ย้อน ' + sv.server + ' กลับเป็น ' + prev.platform + ' ' + prev.version + ' ด้วย backup ' + prev.backup + '\nสิ่งที่เกิดหลัง migrate (เช่น สิ่งก่อสร้างใหม่) จะไม่อยู่ใน world ที่กู้คืน แต่ระบบเก็บ server ที่ migrate แล้วไว้ให้\nพิมพ์ Server ID เพื่อยืนยัน';
  if ((await Panel.askText(msg)) !== sv.server) return;
  await job('migrate', { server: sv.server, rollback: true, confirm: sv.server }, true);
}
// Server settings: eula.txt and the server.properties keys remote.py allows, as a form.
const settingFields = [
  ['motd', 'ข้อความใต้ชื่อ server (MOTD)', 'text'],
  ['max-players', 'ผู้เล่นสูงสุด', 'number', 1, 1000],
  ['difficulty', 'ความยาก', ['peaceful', 'easy', 'normal', 'hard']],
  ['gamemode', 'โหมดเริ่มต้น', ['survival', 'creative', 'adventure', 'spectator']],
  ['view-distance', 'View distance (chunk)', 'number', 2, 32],
  ['simulation-distance', 'Simulation distance (chunk)', 'number', 2, 32],
  ['spawn-protection', 'Spawn protection (บล็อก)', 'number', 0, 1000],
  ['level-seed', 'Seed (มีผลกับโลกใหม่เท่านั้น)', 'text'],
  ['online-mode', 'Online mode (บัญชีแท้เท่านั้น)', 'bool'],
  ['white-list', 'เปิด whitelist', 'bool'],
  ['enforce-whitelist', 'เตะผู้เล่นที่ไม่อยู่ใน whitelist', 'bool'],
  ['pvp', 'PvP', 'bool'],
  ['allow-flight', 'อนุญาตการบิน', 'bool'],
  ['allow-nether', 'เปิด Nether', 'bool'],
  ['hardcore', 'Hardcore', 'bool'],
  ['force-gamemode', 'บังคับโหมดเริ่มต้นทุกครั้งที่เข้า', 'bool'],
  ['enable-command-block', 'Command block', 'bool']
];
let editing = null,
  loadedSettings = null;
const settingInput = (key) => $('set-' + key);
function buildSettingsForm() {
  if (!$('settingsFields') || $('settingsFields').children.length) return;
  for (const [key, label, kind, min, max] of settingFields) {
    const l = document.createElement('label');
    let input;
    if (Array.isArray(kind)) {
      input = document.createElement('select');
      input.append(...kind.map((o) => new Option(o, o)));
    } else {
      input = document.createElement('input');
      input.type = kind === 'bool' ? 'checkbox' : kind;
      if (kind === 'number') Object.assign(input, { min, max, required: true });
      if (kind === 'text') input.maxLength = key === 'motd' ? 200 : 64;
    }
    input.id = 'set-' + key;
    if (kind === 'bool') {
      l.className = 'check';
      l.append(input, ' ' + label);
    } else l.append(label, input);
    $('settingsFields').append(l);
  }
  settingInput('online-mode').addEventListener('change', () => ($('onlineWarn').hidden = settingInput('online-mode').checked));
}
// quietJob runs a job without opening the job console (reads such as loading a form).
async function quietJob(action, input) {
  const j = await Panel.api('/v1/fleet/jobs', 'POST', { host: v('host'), action, input });
  return Panel.waitJob(j.id);
}
const unknownAction = (e) => (/unknown action/.test(e.message) ? Error('agent บน VM นี้เก่าเกินไป: กด "ติดตั้ง Agent ใหม่ / อัปเดต" ที่หน้าเครื่อง VM ก่อน') : e);
async function openSettings(sv) {
  buildSettingsForm();
  editing = sv;
  loadedSettings = null;
  $('settingsFrom').textContent = 'กำลังอ่านค่าของ ' + sv.server + '…';
  $('saveSettings').disabled = true;
  $('settingsDialog').showModal();
  let cur;
  try {
    cur = await quietJob('settings', { server: sv.server });
  } catch (e) {
    $('settingsDialog').close();
    throw unknownAction(e);
  }
  if (editing !== sv) return;
  loadedSettings = cur;
  $('set-eula').checked = cur.eula;
  for (const [key, , kind] of settingFields) {
    const input = settingInput(key),
      value = cur.properties[key];
    if (kind === 'bool') input.checked = value === true;
    else input.value = value ?? '';
  }
  $('onlineWarn').hidden = cur.properties['online-mode'] !== false;
  $('settingsFrom').textContent = sv.server + ' · พอร์ต ' + (cur.port || sv.port) + (cur.eula ? '' : ' · ยังไม่ยอมรับ EULA');
  $('saveSettings').disabled = false;
}
bind('saveSettings', async () => {
  const sv = editing,
    cur = loadedSettings;
  if (!sv || !cur) return;
  if (!$('settingsDialog').querySelector('form').reportValidity()) return;
  const set = {};
  if ($('set-eula').checked !== cur.eula) set.eula = $('set-eula').checked;
  for (const [key, , kind] of settingFields) {
    const input = settingInput(key);
    const value = kind === 'bool' ? input.checked : kind === 'number' ? Number(input.value) : input.value;
    const before = cur.properties[key];
    if (before === undefined ? (kind === 'bool' ? value : value !== '') : value !== before) set[key] = value;
  }
  if (!Object.keys(set).length) return $('settingsDialog').close();
  if (set.eula === false && !(await Panel.ask('ยกเลิกการยอมรับ EULA แล้ว ' + sv.server + ' จะเริ่มไม่ได้จนกว่าจะยอมรับอีกครั้ง ต่อไหม?'))) return;
  $('settingsDialog').close();
  const out = await job('settings', { server: sv.server, set }, true);
  Panel.message(
    out.restart_required?.length ? 'บันทึกแล้ว · restart ' + sv.server + ' เพื่อใช้ค่า: ' + out.restart_required.join(', ') : 'บันทึกแล้ว'
  );
});
// Rows are rebuilt only when their data changed, and never under an open row menu: the redraw
// waits until the menu closes, so a status push every few seconds cannot close it mid-click.
let serversKey = '',
  serversPending = null;
document.addEventListener(
  'toggle',
  (e) => {
    if (serversPending && e.target.matches?.('#serverRows details.menu') && !e.target.open) {
      const st = serversPending;
      serversPending = null;
      renderServers(st);
    }
  },
  true
);
function renderServers(st) {
  if (!$('serverRows')) return;
  const list = st?.servers || [];
  const key = JSON.stringify([st?.host?.id, st?.agent?.connected, list, pickAfterUpdate]);
  if (key === serversKey) return;
  if ($('serverRows').querySelector('details.menu[open]')) {
    serversPending = st;
    return;
  }
  serversKey = key;
  serverList = list;
  $('serverRows').replaceChildren(
    ...list.map((sv) => {
      const tr = document.createElement('tr'),
        logs = document.createElement('button');
      tr.dataset.server = sv.server;
      if (sv.server === pickAfterUpdate) tr.setAttribute('aria-selected', 'true');
      for (const text of [sv.server, sv.platform + ' ' + sv.version, sv.port, sv.ram_mb + ' MiB']) {
        const td = document.createElement('td');
        td.textContent = text;
        tr.append(td);
      }
      const state = document.createElement('td');
      state.className = 'server-state';
      state.dataset.active = String(sv.active);
      state.textContent = sv.active ? 'รันอยู่' : sv.unit_state === 'activating' ? 'กำลังเริ่ม' : 'หยุดอยู่';
      logs.type = 'button';
      logs.textContent = 'Live log';
      logs.className = 'ghost';
      logs.onclick = () => Panel.tail(st.host.id, sv.server);
      const actions = document.createElement('span');
      actions.className = 'row-actions';
      actions.append(
        logs,
        Panel.menu('จัดการ', [
          { text: 'เริ่ม', onclick: () => serverAction(sv, 'start'), disabled: sv.active },
          { text: 'รีสตาร์ต', onclick: () => serverAction(sv, 'restart'), disabled: !sv.active },
          { text: 'หยุด', onclick: () => serverAction(sv, 'stop'), disabled: !sv.active, danger: true },
          { text: 'สถานะ service', onclick: () => serverAction(sv, 'status') },
          { text: 'ตั้งค่า server / EULA…', onclick: () => run(() => openSettings(sv))() },
          { text: 'คอนโซล RCON…', onclick: () => location.assign('/nodes/console?node=' + encodeURIComponent(st.host.id + '-' + sv.server)) },
          { text: 'Whitelist…', onclick: () => location.assign('/nodes/whitelist?node=' + encodeURIComponent(st.host.id + '-' + sv.server)) },
          { text: 'เปลี่ยนเวอร์ชัน…', onclick: () => openMigrate(sv) },
          sv.previous && { text: 'ย้อนกลับเป็น ' + sv.previous.platform + ' ' + sv.previous.version + '…', onclick: () => rollback(sv), danger: true }
        ])
      );
      const td = document.createElement('td');
      td.append(actions);
      tr.append(state, td);
      return tr;
    })
  );
  $('serversEmpty').hidden = !st?.servers_seen || list.length > 0;
  $('serversSeen').textContent = st?.agent?.connected ? 'สดจาก agent' : st?.servers_seen ? 'ข้อมูลเมื่อ ' + new Date(st.servers_seen).toLocaleTimeString() : '';
  if (list.some((sv) => sv.server === pickAfterUpdate)) pickAfterUpdate = '';
  gate();
}
function agentBanner() {
  let b = $('agentBanner');
  if (!b) {
    b = document.createElement('div');
    b.id = 'agentBanner';
    b.className = 'callout warn';
    document.querySelector('.page-head')?.after(b);
  }
  return b;
}
// Buttons that run on a VM are disabled without a connected agent (the API refuses them too).
const ungated = '#hosts details.fold button, #agentCard button, #jobConsole button, #modal button, #refreshJobs, .vm-head button, #migrateDialog button[value=cancel], #settingsDialog button[value=cancel]';
function gate() {
  const page = document.body.dataset.page;
  if (!$('host') || ['cloud', 'jobs', 'updates'].includes(page)) return;
  const st = statusByHost[v('host')],
    ok = !!st?.agent?.connected,
    banner = agentBanner();
  banner.hidden = ok || !v('host');
  banner.replaceChildren(
    !st?.agent ? 'VM นี้ยังไม่มี Agent · ติดตั้ง Agent ก่อนจึงจะดูสถานะ, log และสั่งงานได้ ' : 'Agent ของ VM นี้ออฟไลน์ · งานจะทำได้เมื่อ agent ต่อกลับมา ',
    Object.assign(document.createElement('a'), { href: '/fleet', textContent: 'ไปหน้าเครื่อง VM →' })
  );
  for (const b of document.querySelectorAll('main section button')) {
    if (b.matches(ungated)) continue;
    if (!ok) {
      if (!b.disabled) b.dataset.gated = '1';
      b.disabled = true;
      b.title = 'ติดตั้ง / เชื่อม Agent ก่อน';
    } else if (b.dataset.gated) {
      delete b.dataset.gated;
      b.disabled = false;
      b.title = '';
    }
  }
}
function renderAgentCard(st) {
  const card = $('agentCard');
  if (!card) return;
  const a = st?.agent,
    state = $('agentState');
  state.className = 'status-badge';
  state.dataset.status = a?.connected ? 'succeeded' : a ? 'failed' : 'queued';
  state.textContent = a?.connected ? 'ออนไลน์' : a ? 'ออฟไลน์' : 'ยังไม่ติดตั้ง';
  $('agentInfo').textContent = a?.connected
    ? 'mcm-vm-agent ' + a.version + ' · ' + a.arch + ' · ต่อเมื่อ ' + new Date(a.connected_at).toLocaleTimeString() + (a.bridge ? ' · Paper bridge' : '') + Panel.agentBehind(a.version)
    : a
      ? 'ติดตั้งเมื่อ ' + new Date(a.installed).toLocaleString() + ' · กำลังรอ agent ต่อกลับมา'
      : 'ติดตั้งผ่าน SSH ครั้งเดียว จากนั้นทุกอย่างทำผ่าน agent (root) ที่ต่อออกมาหา Panel แบบ realtime';
  $('installAgent').textContent = a ? 'ติดตั้ง Agent ใหม่ / อัปเดต' : 'ติดตั้ง Agent';
  if (a?.connected && st.metrics) renderMetrics(st.metrics);
  else $('metricsView')?.replaceChildren();
}
function renderLive() {
  if (!$('host')) return;
  const st = statusByHost[v('host')];
  renderAgentCard(st);
  renderServers(st);
  gate();
}
if ($('host') && !['cloud', 'jobs', 'updates'].includes(document.body.dataset.page))
  Panel.live('status', (list) => {
    statusByHost = Object.fromEntries(list.map((s) => [s.host.id, s]));
    renderLive();
  });
$('host')?.addEventListener('change', renderLive);
bind('installAgent', async () => {
  const host = v('host');
  if (!host) throw Error('เลือก VM ก่อน');
  if (!(await Panel.ask('ติดตั้ง mcm-vm-agent บน ' + host + '? agent รันเป็น root และทำงานแทน SSH ทุกอย่าง (Panel = root ของ VM นี้) ส่วน Paper bridge จะมีผลเมื่อรีสตาร์ต server'))) return;
  await job('vm-agent-install', {}, true);
});
bind('refreshServers', () => renderLive());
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
// With a Cloudflare account connected, the deploy form offers a game domain and backups name the
// configured storage.
if ($('deployZone') || $('storageName'))
  api('cloud')
    .then(async (c) => {
      if ($('storageName') && c.storage?.ready) $('storageName').textContent = '(' + c.storage.provider_name + ' · ' + c.storage.bucket + ')';
      if (!$('deployZone') || !c.connected) return;
      const { zones } = await api('zones');
      for (const z of zones) $('deployZone').append(new Option(z.name, z.id));
      $('deployDomain').hidden = !zones.length;
    })
    .catch(() => {});
bind('refreshJobs', jobs);
for (const id of jobFilters)
  $(id)?.addEventListener(
    'change',
    run(() => {
      Panel.query.set({ [jobParam[id]]: v(id) });
      return jobPages.go(1);
    })
  );
bind('jobsNew', jobs);
if ($('jobRows'))
  Panel.live('jobs', (list) => {
    let changed = false;
    for (const j of jobList) {
      const now = list.find((x) => x.id === j.id);
      if (now && (now.status !== j.status || now.error !== j.error)) Object.assign(j, now), (changed = true);
    }
    if (changed) renderJobs();
    const at = list.findIndex((x) => x.id === jobUpto);
    const fresh = jobUpto ? (at < 0 ? list.length + '+' : at) : list.length;
    $('jobsNew').hidden = !fresh;
    $('jobsNew').textContent = 'มีงานใหม่ ' + fresh + ' รายการ · แสดงล่าสุด';
  });
run(async () => {
  await hosts();
  renderLive();
  if ($('jobRows')) {
    const hosts = await api('hosts');
    $('jobHost').append(...hosts.map((h) => new Option(h.id, h.id)));
    for (const id of jobFilters) {
      const want = Panel.query.get(jobParam[id]);
      if (want && id === 'jobAction') $(id).append(new Option(want, want));
      if (want) $(id).value = want;
    }
    Panel.query.set(Object.fromEntries(jobFilters.map((id) => [jobParam[id], v(id)])));
    await jobPages.go(jobPages.page, true);
  }
  if ($('updateTarget')) await loadReleaseTargets();
})();
