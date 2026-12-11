'use strict';
const { $, value: val, bind, run, show } = Panel;
let configHash = '',
  loadedPath = '';
async function api(path, method, body, headers) {
  const data = await Panel.api('/v1/' + path, method, body, headers);
  show(data);
  return data;
}
const nodePath = () => {
  if (!val('node')) throw Error('เลือก node ก่อน');
  return 'nodes/' + encodeURIComponent(val('node')) + '/';
};

document.querySelectorAll('[data-action]').forEach(
  (b) =>
    (b.onclick = run(async () => {
      const a = b.dataset.action;
      if (a === 'status') return api(nodePath() + 'status');
      if (await Panel.ask('ยืนยัน ' + a + ' บน ' + val('node') + '?'))
        return api(nodePath() + 'actions', 'POST', { action: a });
    }))
);
bind('plugins', loadPlugins);
// Plugins page: the selected node's plugins as a table, a catalog for its platform and release,
// and the custom JAR tools below.
const human = (n) => (n >= 1 << 20 ? (n / (1 << 20)).toFixed(1) + ' MiB' : Math.ceil(n / 1024) + ' KiB');
async function loadPlugins() {
  if (!$('pluginRows') || !val('node')) return;
  pluginAll = await api(nodePath() + 'plugins');
  $('pluginsEmpty').hidden = pluginAll.length > 0;
  await pluginPages.go(pluginPages.page, true);
}
// Plugins arrive whole from the agent; they are shown 50 per page.
let pluginAll = [];
const pluginPages = $('pluginRows') && Panel.pager($('pluginRows').closest('.scroll'), async (page) => {
  const shown = Panel.pageOf(pluginAll, page);
  $('pluginRows').replaceChildren(
    ...shown.items.map((p) => {
      const tr = document.createElement('tr');
      for (const text of [p.name, human(p.size), p.sha256.slice(0, 12) + '…']) {
        const td = document.createElement('td');
        td.textContent = text;
        tr.append(td);
      }
      const td = document.createElement('td');
      if ($('deletePlugin')) {
        const pick = document.createElement('button'),
          del = document.createElement('button');
        pick.type = del.type = 'button';
        pick.textContent = 'เลือก';
        pick.onclick = () => {
          $('plugin').value = p.name;
          $('pluginHash').value = p.sha256;
        };
        del.textContent = 'ลบ';
        del.className = 'danger';
        del.onclick = run(async () => {
          if (!(await Panel.ask('ลบ ' + p.name + ' และเก็บเวอร์ชันไว้คืนค่าได้? ต้องหยุด server ก่อน'))) return;
          await api(nodePath() + 'plugins/' + encodeURIComponent(p.name), 'DELETE', undefined, { 'If-Match': '"' + p.sha256 + '"' });
          await loadPlugins();
        });
        td.append(pick, ' ', del);
      }
      tr.append(td);
      return tr;
    })
  );
  return shown;
}, 'plugin_page');
let catalogItems = [],
  catalogSeq = 0;
// The catalog shows 50 projects per page; a new search, release filter or node starts at page 1.
const catalogPages = $('catalogList') && Panel.pager($('catalogList').closest('.grid'), catalogPage, 'catalog_page');
async function loadCatalog() {
  if (catalogPages && val('node')) await catalogPages.go(1);
}
async function catalogPage(page) {
  const none = { items: [], total: 0, page: 1, pages: 1 };
  const seq = ++catalogSeq,
    q = val('catalogQuery'),
    line = $('catalogLine').checked;
  $('catalogTarget').textContent = 'กำลังโหลดรายการ…';
  $('catalogCheck').hidden = true;
  let data;
  try {
    data = await Panel.api('/v1/' + nodePath() + 'catalog?page=' + page + '&q=' + encodeURIComponent(q) + (line ? '&line=1' : ''));
  } catch (e) {
    if (seq !== catalogSeq) return none;
    $('catalogTarget').textContent = 'โหลดแคตตาล็อกไม่ได้: ' + e.message;
    $('catalogList').replaceChildren();
    $('catalogInstall').disabled = true;
    return none;
  }
  if (seq !== catalogSeq) return data;
  const t = data.target,
    what = t.kind === 'mod' ? 'mod (Fabric)' : 'ปลั๊กอิน';
  catalogTargetInfo = t;
  $('catalogTarget').textContent =
    what + ' สำหรับ ' + t.platform + (t.version ? ' ' + t.version : '') + (t.known ? '' : ' (ไม่ทราบเวอร์ชันของ node นี้ แสดงทุกเวอร์ชัน)') + (q ? ' · ค้นหา “' + q + '”' : ' · เรียงตามยอดดาวน์โหลด');
  // The release filter can widen to the server's version line only when its release is known.
  $('catalogLineLabel').hidden = !t.version;
  $('catalogLineText').textContent = 'แสดงปลั๊กอินที่ยังไม่ระบุว่ารองรับ ' + (t.version || 'เวอร์ชันนี้');
  catalogItems = data.items;
  $('catalogList').replaceChildren(
    ...catalogItems.map(
      (it) => new Option(it.title + ' · ' + it.downloads.toLocaleString() + ' ดาวน์โหลด' + (it.exact ? '' : ' · ⚠ ระบุล่าสุด ' + (it.listed || '?')), it.slug || it.id)
    )
  );
  $('catalogInstall').disabled = catalogItems.length === 0;
  showCatalogItem();
  return data;
}
let catalogTargetInfo = null;
function showCatalogItem() {
  const it = catalogItems.find((x) => (x.slug || x.id) === $('catalogList').value),
    v = catalogTargetInfo?.version;
  $('catalogCheck').hidden = true;
  if (!it) {
    $('catalogInfo').textContent =
      v && !$('catalogLine').checked
        ? 'ไม่พบรายการที่ระบุว่ารองรับ ' + v + ' · ลองติ๊ก “แสดงปลั๊กอินที่ยังไม่ระบุว่ารองรับ ' + v + '”'
        : 'ไม่พบรายการที่ตรงกับ node นี้';
    return;
  }
  $('catalogInfo').textContent = it.description + (it.exact ? '' : ' · ⚠ ผู้เขียนยังไม่ระบุว่ารองรับ ' + v + ' (ระบุล่าสุด ' + (it.listed || '?') + ')');
}
let catalogTimer;
$('catalogQuery')?.addEventListener('input', () => {
  clearTimeout(catalogTimer);
  catalogTimer = setTimeout(run(loadCatalog), 400);
});
$('catalogLine')?.addEventListener('change', run(loadCatalog));
$('catalogList')?.addEventListener('change', showCatalogItem);
const skippedCheck = {
  old_agent: 'agent ของ node นี้ยังเก่า บอกชื่อปลั๊กอินที่ติดตั้งไม่ได้ · อัปเดต agent เพื่อเปิดการตรวจ',
  fabric: 'mod ของ Fabric ไม่ได้ตรวจ dependency',
  unavailable: 'อ่านรายการปลั๊กอินของ node ไม่ได้'
};
// The install plan (a dry run) is checked before anything stops: a version the author did not
// list, or plugins the JAR needs that are missing, are shown with ติดตั้งต่อ / ยกเลิก.
bind('catalogInstall', async () => {
  const project = $('catalogList').value,
    title = $('catalogList').selectedOptions[0]?.textContent.split(' · ')[0],
    line = $('catalogLine').checked;
  if (!project) throw Error('เลือกปลั๊กอินก่อน');
  $('catalogCheck').hidden = true;
  const plan = await Panel.api('/v1/' + nodePath() + 'catalog', 'POST', { project, line, dry_run: true });
  const first = plan.results[0];
  if (first.status === 'failed') throw Error(title + ': ' + first.error);
  const v = plan.target.version,
    deps = plan.dependencies,
    unlisted = plan.results.filter((r) => r.status === 'planned' && !r.exact),
    skipped = deps.check === 'skipped' ? skippedCheck[deps.reason] || deps.note : '';
  if (!unlisted.length && !deps.missing.length) {
    const note = (deps.optional.length ? '\nใช้ร่วมกับปลั๊กอินเหล่านี้ได้ (ไม่บังคับ): ' + deps.optional.join(', ') : '') + (skipped ? '\nไม่ได้ตรวจ dependency: ' + skipped : '');
    return installFromCatalog(project, line, title, note);
  }
  const box = $('catalogCheck'),
    p = (text, cls) => {
      const el = document.createElement('p');
      el.textContent = text;
      if (cls) el.className = cls;
      return el;
    };
  box.replaceChildren(p('ตรวจก่อนติดตั้ง ' + title, 'strong'));
  for (const r of unlisted) box.append(p('⚠ ผู้เขียนยังไม่ระบุว่า ' + r.file + ' (' + r.version + ') รองรับ ' + v + ' · ระบุล่าสุด ' + (r.listed || '?') + ' · อาจใช้ไม่ได้ ถ้ามีปัญหาลบหรือคืนค่าได้ที่ส่วน “ปลั๊กอินของคุณเอง”'));
  if (deps.missing.length) {
    box.append(p('⚠ ปลั๊กอินนี้ต้องใช้ปลั๊กอินที่ยังไม่ได้ติดตั้ง: ' + deps.missing.join(', ') + ' · ติดตั้งให้ครบก่อน มิฉะนั้นจะไม่ทำงาน'));
    const finds = document.createElement('div');
    finds.className = 'toolbar';
    for (const name of deps.missing) {
      const b = document.createElement('button');
      b.type = 'button';
      b.textContent = 'ค้นหา ' + name;
      b.onclick = run(async () => {
        box.hidden = true;
        $('catalogQuery').value = name;
        await loadCatalog();
      });
      finds.append(b);
    }
    box.append(finds);
  }
  if (deps.optional.length) box.append(p('ใช้ร่วมกับปลั๊กอินเหล่านี้ได้ (ไม่บังคับ): ' + deps.optional.join(', '), 'hint'));
  if (skipped) box.append(p('ไม่ได้ตรวจ dependency: ' + skipped, 'hint'));
  const actions = document.createElement('div'),
    go = document.createElement('button'),
    cancel = document.createElement('button');
  actions.className = 'toolbar';
  go.type = cancel.type = 'button';
  go.className = 'primary';
  go.id = 'catalogProceed';
  go.textContent = 'ติดตั้งต่อ';
  cancel.textContent = 'ยกเลิก';
  go.onclick = run(async () => {
    box.hidden = true;
    await installFromCatalog(project, line, title, '', true);
  });
  cancel.onclick = () => (box.hidden = true);
  actions.append(go, cancel);
  box.append(actions);
  box.hidden = false;
});
async function installFromCatalog(project, line, title, note, confirmed = false) {
  const status = await Panel.api('/v1/' + nodePath() + 'status');
  const running = status.state === 'active';
  if (running && !(await Panel.ask(title + ': ต้องหยุด server ก่อนติดตั้ง · หยุด → ติดตั้ง → เริ่ม server ใหม่ เลยไหม?' + note))) return;
  if (!running && !confirmed && !(await Panel.ask('ติดตั้ง ' + title + ' บน ' + val('node') + '?' + note))) return;
  if (running) await Panel.api('/v1/' + nodePath() + 'actions', 'POST', { action: 'stop' });
  let res;
  try {
    res = await Panel.api('/v1/' + nodePath() + 'catalog', 'POST', { project, line });
  } finally {
    if (running) await Panel.api('/v1/' + nodePath() + 'actions', 'POST', { action: 'start' });
  }
  show(res);
  const word = { installed: 'ติดตั้งแล้ว', present: 'มีอยู่แล้ว', failed: 'ไม่สำเร็จ' };
  Panel.message(res.results.map((r) => r.file + ': ' + word[r.status] + (r.error ? ' (' + r.error + ')' : '')).join(' · '));
  await loadPlugins();
}
// Server health: live tiles (every 30 s) and 24 h / 7 d charts from the Panel's history.
const healthState = (kind, v) =>
  kind === 'mspt' ? (v < 40 ? 'ok' : v <= 50 ? 'warn' : 'bad') : kind === 'tps' ? (v >= 19.5 ? 'ok' : v >= 18 ? 'warn' : 'bad') : '';
const mib = (b) => Math.round(b / 1048576);
let healthRange = '24h',
  healthTimer = null,
  healthSeq = 0;
function healthTile(label, value, sub, state) {
  const d = document.createElement('div'),
    l = document.createElement('span'),
    v = document.createElement('strong'),
    s = document.createElement('small');
  d.className = 'health-tile';
  if (state) d.dataset.state = state;
  l.textContent = label;
  v.textContent = value;
  s.textContent = sub || '';
  d.append(l, v, s);
  return d;
}
// A hidden tab skips the 30 s refresh and refreshes once on return.
const healthTick = () => (document.hidden ? document.addEventListener('visibilitychange', healthTick, { once: true }) : run(loadHealth)());
// The charts keep their points; a refresh asks only for points since the last one (which it
// refetches, since its 7 d bucket may still be filling).
let healthCache = { key: '', points: [] };
async function healthHistory(node) {
  const key = node + '|' + healthRange,
    last = healthCache.key === key ? healthCache.points.at(-1) : null;
  const hist = await Panel.api('/v1/' + node + '/health/history?range=' + healthRange + (last ? '&since=' + (last.at - 1) : ''));
  if (last) {
    const from = hist.points[0]?.at ?? Infinity,
      cutoff = Date.now() / 1000 - (healthRange === '7d' ? 7 * 86400 : 86400);
    hist.points = healthCache.points.filter((p) => p.at < from && p.at >= cutoff).concat(hist.points);
  }
  healthCache = { key, points: hist.points };
  return hist;
}
async function loadHealth() {
  if (!$('healthTiles') || !val('node')) return;
  clearTimeout(healthTimer);
  healthTimer = setTimeout(healthTick, 30000);
  const seq = ++healthSeq,
    node = 'nodes/' + encodeURIComponent(val('node'));
  const [live, hist] = await Promise.all([Panel.api('/v1/' + node + '/health'), healthHistory(node)]);
  if (seq !== healthSeq) return;
  const b = live.bridge,
    tiles = [];
  $('healthBanner').hidden = !!b;
  $('healthBanner').textContent = b ? '' : 'ไม่ได้รับข้อมูลจาก Paper bridge · แสดงเฉพาะข้อมูล VM · ' + (live.bridge_error || '');
  if (b) {
    const chunks = b.worlds.reduce((a, w) => a + w.chunks, 0),
      entities = b.worlds.reduce((a, w) => a + w.entities, 0);
    tiles.push(
      healthTile('TPS', b.tps[0].toFixed(1), '5 นาที ' + b.tps[1].toFixed(1) + ' · 15 นาที ' + b.tps[2].toFixed(1), healthState('tps', b.tps[0])),
      healthTile('MSPT', b.mspt.avg.toFixed(1) + ' ms', 'p95 ' + b.mspt.p95.toFixed(1) + ' · สูงสุด ' + b.mspt.max.toFixed(1), healthState('mspt', b.mspt.avg)),
      healthTile('ผู้เล่น', b.players.online + ' / ' + b.players.max, ''),
      healthTile('RAM', mib(b.heap.used) + ' MiB', 'จาก ' + mib(b.heap.max) + ' MiB'),
      healthTile('Chunks', chunks.toLocaleString(), b.worlds.map((w) => w.name + ' ' + w.chunks).join(' · ')),
      healthTile('Entities', entities.toLocaleString(), b.worlds.map((w) => w.name + ' ' + w.entities).join(' · '))
    );
    $('healthState').textContent = b.version + ' · uptime ' + (b.uptime_seconds / 3600).toFixed(1) + ' ชม. · อัปเดตทุก 30 วินาที';
  } else $('healthState').textContent = 'อัปเดตทุก 30 วินาที';
  const vm = live.vm;
  if (vm) tiles.push(healthTile('VM', vm.logical_cpus + ' CPU', 'load ' + String(vm.loadavg || '').split(' ').slice(0, 3).join(' ')), healthTile('Disk ว่าง', Math.round(vm.disk_available_bytes / 1073741824) + ' GiB', 'จาก ' + Math.round(vm.disk_total_bytes / 1073741824) + ' GiB'));
  $('healthTiles').replaceChildren(...tiles);
  const players = b ? b.players.list : [];
  $('healthPlayers').replaceChildren(
    ...players.map((p) => {
      const tr = document.createElement('tr'),
        n = document.createElement('td'),
        g = document.createElement('td');
      n.textContent = p.name;
      g.textContent = p.ping + ' ms';
      tr.append(n, g);
      return tr;
    })
  );
  $('healthPlayersEmpty').hidden = players.length > 0;
  const pts = hist.points,
    span = healthRange === '7d' ? 7 * 86400 : 86400;
  healthChart($('chartTPS'), pts, span, [{ key: 'tps', cls: 'line' }, ...(healthRange === '7d' ? [{ key: 'tps_min', cls: 'line faint' }] : [])], 0, 20, []);
  const msptMax = Math.max(60, ...pts.filter((p) => p.ok).map((p) => p.mspt_max || p.mspt));
  healthChart($('chartMSPT'), pts, span, [{ key: 'mspt', cls: 'line' }, { key: 'mspt_max', cls: 'line faint' }], 0, msptMax, [40, 50]);
  healthChart($('chartPlayers'), pts, span, [{ key: 'players', cls: 'line' }], 0, Math.max(5, ...pts.map((p) => p.players)), []);
  healthChart($('chartHeap'), pts, span, [{ key: 'heap_used', cls: 'line', f: mib }], 0, Math.max(1, ...pts.map((p) => mib(p.heap_max || 0))), []);
}
// healthChart draws polylines over time (right edge = now); a sample where the bridge was down,
// or a missing minute, breaks the line.
function healthChart(svg, pts, span, series, lo, hi, guides) {
  const W = 600,
    H = 160,
    now = Date.now() / 1000,
    x = (t) => ((t - (now - span)) / span) * W,
    y = (v) => H - 4 - ((v - lo) / (hi - lo || 1)) * (H - 8),
    ns = 'http://www.w3.org/2000/svg',
    gap = healthRange === '7d' ? 900 : 180;
  const kids = [];
  for (const g of guides) {
    const l = document.createElementNS(ns, 'line');
    l.setAttribute('x1', 0);
    l.setAttribute('x2', W);
    l.setAttribute('y1', y(g));
    l.setAttribute('y2', y(g));
    l.setAttribute('class', 'guide');
    kids.push(l);
  }
  for (const s of series) {
    let seg = [],
      last = null;
    const flush = () => {
      if (seg.length > 1) {
        const p = document.createElementNS(ns, 'polyline');
        p.setAttribute('points', seg.join(' '));
        p.setAttribute('class', s.cls);
        kids.push(p);
      }
      seg = [];
    };
    for (const p of pts) {
      if (!p.ok || (last !== null && p.at - last > gap)) flush();
      if (p.ok && p[s.key] !== undefined) seg.push(x(p.at).toFixed(1) + ',' + y(s.f ? s.f(p[s.key]) : p[s.key]).toFixed(1));
      last = p.at;
    }
    flush();
  }
  const t = document.createElementNS(ns, 'text');
  t.setAttribute('x', 4);
  t.setAttribute('y', 14);
  t.setAttribute('class', 'axis');
  t.textContent = pts.length ? 'สูงสุดแกน ' + Math.round(hi) : 'ยังไม่มีข้อมูลย้อนหลัง';
  kids.push(t);
  svg.replaceChildren(...kids);
}
$('healthRange')?.addEventListener('click', (e) => {
  const b = e.target.closest('[data-range]');
  if (!b) return;
  healthRange = b.dataset.range;
  for (const x of $('healthRange').querySelectorAll('[data-range]')) x.setAttribute('aria-pressed', String(x === b));
  run(loadHealth)();
});
function nodeSelected() {
  run(loadPlugins)();
  run(loadCatalog)();
  run(loadWhitelist)();
  run(loadHealth)();
  rconTarget();
  if ($('propsForm') && $('readConfig')) run(readConfig)();
}
// Whitelist page: each read or change is a job on the VM, answered when it finishes.
const applied = {
  live: 'มีผลทันที',
  restart: 'บันทึกแล้ว · restart server 1 ครั้งเพื่อเปิด RCON ให้ Panel แล้วครั้งต่อไปจะมีผลทันที',
  'next-start': 'บันทึกแล้ว · มีผลเมื่อเริ่ม server'
};
let whitelistSeq = 0;
function whitelistPath() {
  return nodePath() + 'whitelist';
}
function renderWhitelist(data) {
  const state = $('whitelistState');
  const badge = (text, kind) => {
    const b = document.createElement('span');
    b.className = 'server-state';
    b.dataset.active = String(kind === 'ok');
    b.textContent = text;
    return b;
  };
  state.replaceChildren(
    badge(data.enabled ? 'whitelist เปิดอยู่' : 'whitelist ปิดอยู่: ใครก็เข้าได้', data.enabled ? 'ok' : 'warn'),
    data.enforce ? badge('เตะผู้เล่นที่ถูกลบทันที', 'ok') : '',
    data.online_mode ? badge('online-mode: บัญชีแท้เท่านั้น', 'ok') : badge('online-mode ปิด: ชื่อปลอมเข้าได้', 'warn')
  );
  if (!data.enabled) state.append(' เปิดได้ที่ ติดตั้ง Minecraft → จัดการ → ตั้งค่า server');
  whitelistAll = data.players;
  whitelistPages.go(whitelistPages.page, true);
  $('whitelistEmpty').hidden = data.players.length > 0;
}
// The whitelist arrives whole from the server; it is shown 50 players per page.
let whitelistAll = [];
const whitelistPages = $('whitelistRows') && Panel.pager($('whitelistRows').closest('.scroll'), async (page) => {
  const shown = Panel.pageOf(whitelistAll, page);
  const canWrite = !!$('whitelistForm');
  $('whitelistRows').replaceChildren(
    ...shown.items.map((p) => {
      const tr = document.createElement('tr'),
        name = document.createElement('td'),
        id = document.createElement('td'),
        actions = document.createElement('td'),
        code = document.createElement('code');
      name.textContent = p.name;
      code.textContent = p.uuid;
      id.append(code);
      if (canWrite) {
        const remove = document.createElement('button');
        remove.type = 'button';
        remove.className = 'ghost danger';
        remove.textContent = 'ลบ';
        remove.onclick = run(async () => {
          if (!(await Panel.ask('ลบ ' + p.name + ' ออกจาก whitelist?'))) return;
          const out = await api(whitelistPath() + '/' + encodeURIComponent(p.uuid), 'DELETE');
          renderWhitelist(out);
          Panel.message('ลบ ' + p.name + ' แล้ว · ' + applied[out.applied]);
        });
        actions.append(remove);
      }
      tr.append(name, id, actions);
      return tr;
    })
  );
  return shown;
}, 'wl_page');
async function loadWhitelist() {
  if (!$('whitelistRows') || !val('node')) return;
  const seq = ++whitelistSeq;
  $('whitelistCurl').textContent =
    'curl -X POST ' + location.origin + '/v1/' + whitelistPath() + ' \\\n  -H "Authorization: Bearer $MCM_KEY" -H "Content-Type: application/json" \\\n  -d \'{"players": ["Notch"]}\'';
  $('whitelistState').textContent = 'กำลังอ่าน whitelist จาก server…';
  $('whitelistRows').replaceChildren();
  $('whitelistEmpty').hidden = true;
  let data;
  try {
    data = await Panel.api('/v1/' + whitelistPath());
  } catch (e) {
    if (seq === whitelistSeq) $('whitelistState').textContent = '';
    throw /unknown action/.test(e.message) ? Error('agent บน VM นี้เก่าเกินไป: อัปเดต Agent ที่หน้าเครื่อง VM ก่อน') : e;
  }
  if (seq !== whitelistSeq) return;
  if (data.job) return ($('whitelistState').textContent = 'VM ยังทำงานไม่เสร็จ · กดรีเฟรชอีกครั้ง');
  renderWhitelist(data);
}
bind('whitelistReload', loadWhitelist);
$('whitelistForm')?.addEventListener(
  'submit',
  run(async (e) => {
    e.preventDefault();
    const players = val('whitelistPlayers').split(/[\s,]+/).filter(Boolean);
    if (!players.length) return;
    $('whitelistAdd').disabled = true;
    try {
      const out = await api(whitelistPath(), 'POST', { players });
      if (out.job) return Panel.message('VM ยังทำงานไม่เสร็จ · กดรีเฟรชอีกครั้งในไม่กี่วินาที');
      renderWhitelist(out);
      $('whitelistPlayers').value = '';
      Panel.message('เพิ่ม ' + players.join(', ') + ' แล้ว · ' + applied[out.applied]);
    } finally {
      $('whitelistAdd').disabled = false;
    }
  })
);
$('node')?.addEventListener('change', nodeSelected);
bind('pluginInfo', async () => {
  const v = await api(nodePath() + 'plugins/' + encodeURIComponent(val('plugin')));
  $('pluginHash').value = v.plugin ? v.plugin.sha256 : '';
});
bind('upload', async () => {
  const f = $('jar').files[0];
  if (!f) throw Error('เลือกไฟล์ JAR');
  if (!val('plugin')) $('plugin').value = f.name;
  if (!await Panel.ask('ยืนยันติดตั้ง ' + val('plugin') + '?')) return;
  await api(nodePath() + 'plugins/' + encodeURIComponent(val('plugin')), 'PUT', f, {
    'Content-Type': 'application/java-archive',
    ...(val('pluginHash') ? { 'If-Match': '"' + val('pluginHash') + '"' } : {})
  });
  await loadPlugins();
});
bind('rollbackPlugin', async () => {
  if (await Panel.ask('คืนค่า plugin?'))
    return api(
      nodePath() + 'plugins/' + encodeURIComponent(val('plugin')),
      'POST',
      { version: val('pluginVersion') },
      val('pluginHash') ? { 'If-Match': '"' + val('pluginHash') + '"' } : { 'If-None-Match': '*' }
    );
});
bind('deletePlugin', async () => {
  if (await Panel.ask('ลบ plugin และเก็บเวอร์ชันสำหรับกู้คืน?'))
    return api(nodePath() + 'plugins/' + encodeURIComponent(val('plugin')), 'DELETE', undefined, {
      'If-Match': '"' + val('pluginHash') + '"'
    });
});
// Config page: server.properties and eula.txt (key=value files) are edited as a form. Each field
// rewrites only its own line, so comments, order and unknown keys stay as they are.
const propGroups = ['ทั่วไป', 'ผู้เล่นและ whitelist', 'โลก', 'ประสิทธิภาพ', 'เครือข่าย'];
const propMeta = {
  eula: ['ยอมรับ Minecraft EULA (ถ้าไม่ยอมรับ server จะไม่เริ่ม)', 'bool', 0],
  motd: ['ข้อความใต้ชื่อ server (MOTD)', 'text', 0],
  'max-players': ['ผู้เล่นสูงสุด', [1, 100000], 0],
  difficulty: ['ความยาก', ['peaceful', 'easy', 'normal', 'hard'], 0],
  gamemode: ['โหมดเริ่มต้น', ['survival', 'creative', 'adventure', 'spectator'], 0],
  'force-gamemode': ['บังคับโหมดเริ่มต้นทุกครั้งที่เข้า', 'bool', 0],
  hardcore: ['Hardcore', 'bool', 0],
  pvp: ['PvP', 'bool', 0],
  'allow-flight': ['อนุญาตการบิน', 'bool', 0],
  'enable-command-block': ['Command block', 'bool', 0],
  'online-mode': ['Online mode (บัญชีแท้เท่านั้น)', 'bool', 1],
  'white-list': ['เปิด whitelist', 'bool', 1],
  'enforce-whitelist': ['เตะผู้เล่นที่ไม่อยู่ใน whitelist', 'bool', 1],
  'player-idle-timeout': ['เตะผู้เล่นที่ไม่ขยับ (นาที, 0 = ปิด)', [0, 1440], 1],
  'op-permission-level': ['ระดับสิทธิ์ OP', [1, 4], 1],
  'hide-online-players': ['ซ่อนรายชื่อผู้เล่นออนไลน์', 'bool', 1],
  'enforce-secure-profile': ['บังคับ secure chat profile', 'bool', 1],
  'level-name': ['ชื่อโฟลเดอร์โลก', 'text', 2],
  'level-seed': ['Seed (มีผลกับโลกใหม่เท่านั้น)', 'text', 2],
  'level-type': ['ประเภทโลก (โลกใหม่)', ['minecraft:normal', 'minecraft:flat', 'minecraft:large_biomes', 'minecraft:amplified', 'minecraft:single_biome_surface'], 2],
  'generate-structures': ['สร้างสิ่งก่อสร้าง (โลกใหม่)', 'bool', 2],
  'allow-nether': ['เปิด Nether', 'bool', 2],
  'spawn-protection': ['Spawn protection (บล็อก)', [0, 10000], 2],
  'max-world-size': ['ขนาดโลกสูงสุด (บล็อก)', [1, 29999984], 2],
  'view-distance': ['View distance (chunk)', [2, 32], 3],
  'simulation-distance': ['Simulation distance (chunk)', [2, 32], 3],
  'max-tick-time': ['Max tick time (ms, -1 = ปิด watchdog)', [-1, 600000], 3],
  'network-compression-threshold': ['Network compression threshold', [-1, 65535], 3],
  'entity-broadcast-range-percentage': ['ระยะแสดง entity (%)', [10, 1000], 3],
  'sync-chunk-writes': ['เขียน chunk แบบ sync', 'bool', 3],
  'server-port': ['พอร์ตเกม', [1, 65535], 4],
  'server-ip': ['IP ที่ bind (ว่าง = ทุก interface)', 'text', 4],
  'enable-status': ['ตอบสถานะใน server list', 'bool', 4],
  'enable-query': ['เปิด query (GameSpy4)', 'bool', 4],
  'query.port': ['พอร์ต query', [1, 65535], 4]
};
// Keys the Panel manages (RCON for whitelist and settings jobs): shown, never edited here.
const propManaged = new Set(['enable-rcon', 'rcon.port', 'rcon.password', 'broadcast-rcon-to-ops']);
const propUnescape = (v) =>
  v.replace(/\\(u[0-9a-fA-F]{4}|.)/g, (_, c) => (c.length === 5 ? String.fromCharCode(parseInt(c.slice(1), 16)) : { n: '\n', t: '\t', r: '\r', f: '\f' }[c] ?? c));
const propEscape = (v) =>
  [...v].map((c) => ('\\=:#!'.includes(c) ? '\\' + c : c.charCodeAt(0) < 32 || c.charCodeAt(0) > 126 ? '\\u' + c.charCodeAt(0).toString(16).padStart(4, '0') : c)).join('');
const isPropsFile = (path) => path === 'eula.txt' || path.endsWith('.properties');
function propLines(text) {
  return text.split('\n').map((raw) => {
    const t = raw.trimStart();
    if (!t || t[0] === '#' || t[0] === '!' || !raw.includes('=')) return { raw };
    const i = raw.indexOf('=');
    return { raw, key: raw.slice(0, i).trim(), value: propUnescape(raw.slice(i + 1).replace(/\r$/, '')) };
  });
}
let formLines = null;
function renderPropsForm(text) {
  formLines = propLines(text);
  const readonly = $('propsForm').hasAttribute('data-readonly');
  const groups = propGroups.map((title) => {
    const box = document.createElement('fieldset'),
      legend = document.createElement('legend'),
      grid = document.createElement('div');
    legend.textContent = title;
    grid.className = 'grid';
    box.append(legend, grid);
    return box;
  });
  const other = document.createElement('details'),
    otherGrid = document.createElement('div');
  other.className = 'fold';
  other.innerHTML = '<summary>ค่าอื่นๆ</summary>';
  otherGrid.className = 'grid';
  other.append(otherGrid);
  let others = 0;
  formLines.forEach((line, index) => {
    if (!line.key) return;
    const meta = propMeta[line.key];
    const kind = meta ? meta[1] : /^(true|false)$/.test(line.value) ? 'bool' : /^-?\d+$/.test(line.value) ? [-2147483648, 2147483647] : 'text';
    const label = document.createElement('label');
    let input;
    if (Array.isArray(kind) && typeof kind[0] === 'string') {
      input = document.createElement('select');
      const options = kind.includes(line.value) ? kind : [line.value, ...kind];
      input.append(...options.map((o) => new Option(o, o)));
      input.value = line.value;
    } else {
      input = document.createElement('input');
      if (kind === 'bool') {
        input.type = 'checkbox';
        input.checked = line.value.trim() === 'true';
      } else {
        input.type = Array.isArray(kind) ? 'number' : 'text';
        if (Array.isArray(kind)) Object.assign(input, { min: kind[0], max: kind[1], step: 1 });
        input.value = line.value;
      }
    }
    input.dataset.line = index;
    input.disabled = readonly || propManaged.has(line.key);
    const name = meta ? meta[0] : line.key;
    if (kind === 'bool') {
      label.className = 'check';
      label.append(input, ' ' + name);
    } else label.append(name, input);
    if (propManaged.has(line.key)) {
      label.title = 'จัดการโดย Panel (RCON สำหรับ whitelist และตั้งค่า server)';
      label.classList.add('managed');
    }
    if (meta) groups[meta[2]].querySelector('.grid').append(label);
    else {
      otherGrid.append(label);
      others++;
    }
  });
  $('propsForm').replaceChildren(...groups.filter((g) => g.querySelector('.grid').children.length), ...(others ? [other] : []));
}
function propsFormText() {
  const lines = formLines.map((l) => l.raw);
  for (const input of $('propsForm').querySelectorAll('[data-line]')) {
    if (input.disabled) continue;
    const line = formLines[input.dataset.line];
    const value = input.type === 'checkbox' ? String(input.checked) : input.value;
    if (value === line.value || (input.type === 'checkbox' && value === line.value.trim())) continue;
    if (input.type === 'number' && (!input.checkValidity() || value === '')) throw Error(line.key + ': ต้องเป็นตัวเลข ' + input.min + '–' + input.max);
    lines[input.dataset.line] = line.raw.slice(0, line.raw.indexOf('=') + 1) + propEscape(value) + (line.raw.endsWith('\r') ? '\r' : '');
  }
  return lines.join('\n');
}
// The form and the text view show the same file; switching carries edits across.
function showConfigForm(form) {
  if (formLines === null) form = false;
  else if (form && $('propsForm').hidden) renderPropsForm($('configContent').value);
  else if (!form && !$('propsForm').hidden) $('configContent').value = propsFormText();
  $('propsForm').hidden = !form;
  $('configContent').hidden = form;
  $('configMode').hidden = formLines === null;
  $('configMode').textContent = form ? 'แก้แบบข้อความ' : 'แก้แบบฟอร์ม';
}
bind('configMode', () => showConfigForm($('propsForm').hidden));
async function readConfig() {
  if (!$('configContent') || !val('node')) return;
  const path = nodePath() + 'config?path=' + encodeURIComponent(val('configPath'));
  const v = await api(path);
  $('configContent').value = v.content;
  configHash = v.sha256;
  loadedPath = path;
  formLines = null;
  $('propsForm').hidden = true;
  if (isPropsFile(val('configPath'))) {
    renderPropsForm(v.content);
    $('propsForm').hidden = false;
    $('configContent').hidden = true;
  }
  showConfigForm(!$('propsForm').hidden);
}
$('configPath')?.addEventListener('change', () => $('readConfig') && run(readConfig)());
bind('readConfig', readConfig);
const configTarget = () => {
  const path = nodePath() + 'config?path=' + encodeURIComponent(val('configPath'));
  if (!configHash || loadedPath !== path) throw Error('อ่าน config ของ node/path นี้ก่อน');
  return path;
};
bind('saveConfig', async () => {
  const target = configTarget();
  const text = $('propsForm').hidden ? $('configContent').value : propsFormText();
  if (!await Panel.ask('บันทึก config?')) return;
  const v = await api(target, 'PUT', text, {
    'Content-Type': 'text/plain',
    'If-Match': '"' + configHash + '"'
  });
  configHash = v.sha256;
  $('configContent').value = text;
  if (!$('propsForm').hidden) renderPropsForm(text);
});
bind('rollbackConfig', async () => {
  const target = configTarget();
  if (!await Panel.ask('คืนค่า config?')) return;
  await api(target, 'POST', { version: val('configVersion') }, { 'If-Match': '"' + configHash + '"' });
  configHash = '';
});
bind('backups', () => api(nodePath() + 'backups'));
bind('backup', async () => {
  if (await Panel.ask('สร้าง backup ขณะเซิร์ฟเวอร์หยุด?')) return api(nodePath() + 'backups', 'POST', {});
});
bind('restore', async () => {
  const id = val('backupID');
  if (await Panel.askText('พิมพ์ Backup ID เพื่อยืนยันการกู้คืน') !== id || !id) return;
  return api(nodePath() + 'backups/' + encodeURIComponent(id) + '/restore', 'POST', { confirm: id });
});
let inventoryData = null,
  inventoryTarget = '';
bind('players', () => api(nodePath() + 'paper/players'));
bind('resources', () => api(nodePath() + 'paper/resources'));
bind('inventory', async () => {
  inventoryTarget = nodePath() + 'paper/players/' + encodeURIComponent(val('playerUUID')) + '/inventory';
  inventoryData = await api(inventoryTarget);
});
bind('writeItem', async () => {
  const target = nodePath() + 'paper/players/' + encodeURIComponent(val('playerUUID')) + '/inventory';
  if (!inventoryData || inventoryTarget !== target) throw Error('อ่าน inventory ของผู้เล่นนี้ก่อน');
  const slot = Number(val('slot')),
    item = inventoryData.slots.find((i) => i.slot === slot);
  if (!item) throw Error('Slot ไม่ถูกต้อง');
  if (!await Panel.ask('แทนที่ item ใน slot ' + slot + '?')) return;
  await api(
    target + '/' + slot,
    'PUT',
    {
      material: val('material'),
      amount: Number(val('amount')),
      ...(val('itemName') ? { display_name: val('itemName') } : {})
    },
    { 'If-Match': '"' + item.sha256 + '"' }
  );
  inventoryData = null;
});
// Audit: newest first, 50 per page; the pages stay put while new records arrive (upto).
const auditPages =
  $('auditRows') &&
  Panel.pager($('auditRows').closest('.scroll'), async (page, upto) => {
    const data = await Panel.api('/v1/audit?page=' + page + (upto ? '&upto=' + upto : ''));
    $('auditRows').replaceChildren(
      ...data.items.map((ev) => {
        const tr = document.createElement('tr');
        const who = (ev.key_id || '') + (ev.on_behalf_of ? ' → ' + ev.on_behalf_of : '');
        const result = ev.phase === 'intent' ? 'เริ่ม' : String(ev.status || ev.phase);
        for (const text of [new Date(ev.at).toLocaleString(), who, ev.node_id || '—', ev.action, result]) {
          const td = document.createElement('td');
          td.textContent = text;
          tr.append(td);
        }
        if (ev.phase !== 'intent' && ev.status >= 400) tr.className = 'warn';
        tr.onclick = () => show(ev);
        return tr;
      })
    );
    return data;
  });
bind('auditRefresh', () => auditPages.go(1));

// API keys: a table with revoke buttons, and a form of scope, node and RCON command choices.
const keyPages = $('keyRows') && Panel.pager($('keyRows').closest('.scroll'), (page) => renderKeys(page));
async function loadKeys() {
  if (keyPages) await keyPages.go(keyPages.page, true);
}
async function renderKeys(page) {
  const data = await Panel.api('/v1/keys?page=' + page),
    keys = data.items;
  const cell = (text) => {
    const td = document.createElement('td');
    td.textContent = text;
    return td;
  };
  $('keyRows').replaceChildren(
    ...keys.map((k) => {
      const tr = document.createElement('tr'),
        actions = document.createElement('td');
      const expired = k.expires_at && new Date(k.expires_at) <= new Date();
      if (k.revoked || expired) tr.className = 'muted';
      const rcon = k.scopes.includes('rcon:execute') ? (k.rcon_commands?.length ? k.rcon_commands.join(', ') : 'ทุกคำสั่ง') : '—';
      if (!k.revoked) {
        const e = document.createElement('button');
        e.type = 'button';
        e.className = 'ghost';
        e.textContent = 'แก้ไข';
        e.onclick = () => startKeyEdit(k);
        actions.append(e);
      }
      if (!k.revoked) {
        const b = document.createElement('button');
        b.type = 'button';
        b.className = 'ghost danger';
        b.textContent = 'ยกเลิก';
        b.onclick = run(async () => {
          if (!(await Panel.ask('ยกเลิก key ' + k.id + '? ระบบที่ใช้ key นี้จะเรียก API ไม่ได้ทันที'))) return;
          await api('keys/' + encodeURIComponent(k.id), 'DELETE');
          await loadKeys();
        });
        actions.append(b);
      }
      tr.append(
        cell(k.id + (k.label ? ' · ' + k.label : '') + (k.revoked ? ' (ยกเลิกแล้ว)' : expired ? ' (หมดอายุ)' : '')),
        cell(k.scopes.join(', ')),
        cell(k.nodes?.length ? k.nodes.join(', ') : 'ทุก node'),
        cell(rcon),
        cell(k.scopes.includes('ranks:write') ? (k.rank_groups?.length ? k.rank_groups.join(', ') : 'ทุกกลุ่ม') : '—'),
        cell(k.allowed_ips?.length ? k.allowed_ips.join(', ') : 'ทุก IP'),
        cell(k.expires_at ? new Date(k.expires_at).toLocaleString() : 'ไม่หมดอายุ'),
        actions
      );
      return tr;
    })
  );
  return data;
}
bind('keys', loadKeys);
async function loadKeyNodes() {
  if (!$('keyNodes')) return;
  const nodes = await Panel.api('/v1/nodes').catch(() => []);
  $('keyNodes').replaceChildren(
    ...nodes.map((n) => {
      const l = document.createElement('label'),
        box = document.createElement('input');
      l.className = 'check';
      box.type = 'checkbox';
      box.value = n.id;
      l.append(box, ' ' + n.id + (n.fleet ? ' (Fleet)' : ''));
      return l;
    })
  );
  if (!nodes.length) $('keyNodes').textContent = 'ยังไม่มี node ที่ลงทะเบียน';
}
const checked = (box) => [...box.querySelectorAll('input:checked')].map((i) => i.value);
function keyFormState() {
  const scopes = checked($('keyScopes'));
  $('keyRCON').hidden = !scopes.includes('rcon:execute');
  $('keyRanks').hidden = !scopes.includes('ranks:write');
  $('rankGroups').disabled = $('ranksAll').checked;
  $('rconCommands').disabled = $('rconAll').checked;
  $('keyNodes').hidden = $('keyAllNodes').checked;
  // Administrative keys cannot be node restricted.
  const admin = scopes.some((sc) => sc.startsWith('admin:'));
  $('keyAllNodes').disabled = admin;
  if (admin) {
    $('keyAllNodes').checked = true;
    $('keyNodes').hidden = true;
  }
}
$('keyForm')?.addEventListener('change', keyFormState);
$('keyForm')?.addEventListener(
  'submit',
  run(async () => {
    const scopes = checked($('keyScopes'));
    if (!scopes.length) throw Error('เลือกสิทธิ์อย่างน้อย 1 อย่าง');
    const nodes = $('keyAllNodes').checked ? [] : checked($('keyNodes'));
    if (!$('keyAllNodes').checked && !nodes.length) throw Error('เลือก node อย่างน้อย 1 ตัว หรือติ๊ก "ทุก node"');
    const rcon = scopes.includes('rcon:execute') && !$('rconAll').checked ? val('rconCommands').toLowerCase().split(/[\s,]+/).filter(Boolean) : [];
    if (scopes.includes('rcon:execute') && !$('rconAll').checked && !rcon.length) throw Error('ใส่คำสั่ง RCON ที่อนุญาต หรือติ๊ก "ทุกคำสั่ง"');
    const words = (id) => val(id).split(/[\s,]+/).filter(Boolean);
    const ranks = scopes.includes('ranks:write') && !$('ranksAll').checked ? words('rankGroups').map((g) => g.toLowerCase()) : [];
    if (scopes.includes('ranks:write') && !$('ranksAll').checked && !ranks.length) throw Error('ใส่กลุ่ม rank ที่อนุญาต หรือติ๊ก "ทุกกลุ่ม"');
    const body = { id: val('keyID'), scopes, nodes, rcon_commands: rcon, rank_groups: ranks, allowed_ips: words('keyIPs'), label: val('keyLabel') };
    if (val('expiry')) body.expires_at = new Date(val('expiry')).toISOString();
    if (editingKey) return saveKeyEdit(body);
    const created = await Panel.api('/v1/keys', 'POST', body);
    $('newKeyID').textContent = created.id;
    $('newKeyToken').textContent = created.token;
    $('newKey').hidden = false;
    $('keyForm').reset();
    keyFormState();
    await loadKeys();
  })
);
// Editing a key: the create form, pre-filled; the secret never changes. Saving shows the diff
// first and sends PATCH with the key's version (If-Match), so a concurrent edit is refused.
let editingKey = null;
function startKeyEdit(k) {
  editingKey = k;
  $('keyForm').reset();
  $('keyID').value = k.id;
  $('keyID').readOnly = true;
  $('keyLabel').value = k.label || '';
  for (const box of $('keyScopes').querySelectorAll('input')) box.checked = k.scopes.includes(box.value);
  $('keyAllNodes').checked = !k.nodes?.length;
  for (const box of $('keyNodes').querySelectorAll('input')) box.checked = !!k.nodes?.includes(box.value);
  $('rconAll').checked = k.scopes.includes('rcon:execute') && !k.rcon_commands?.length;
  $('rconCommands').value = (k.rcon_commands || []).join(' ');
  $('ranksAll').checked = k.scopes.includes('ranks:write') && !k.rank_groups?.length;
  $('rankGroups').value = (k.rank_groups || []).join(' ');
  $('keyIPs').value = (k.allowed_ips || []).join(', ');
  const exp = k.expires_at ? new Date(k.expires_at) : null;
  $('expiry').value = exp ? new Date(exp.getTime() - exp.getTimezoneOffset() * 60000).toISOString().slice(0, 16) : '';
  $('keyFormTitle').textContent = 'แก้ไข API key ' + k.id;
  $('createKey').textContent = 'บันทึกการแก้ไข';
  $('cancelKeyEdit').hidden = false;
  $('newKey').hidden = true;
  keyFormState();
  $('keyForm').scrollIntoView({ behavior: 'smooth', block: 'start' });
}
function endKeyEdit() {
  editingKey = null;
  $('keyForm').reset();
  $('keyID').readOnly = false;
  $('keyFormTitle').textContent = 'สร้าง API key';
  $('createKey').textContent = 'สร้าง key';
  $('cancelKeyEdit').hidden = true;
  keyFormState();
}
bind('cancelKeyEdit', endKeyEdit);
function keyEditDiff(k, b) {
  const out = [],
    list = (name, before = [], after = [], empty) => {
      const add = after.filter((x) => !before.includes(x)).map((x) => '+' + x),
        del = before.filter((x) => !after.includes(x)).map((x) => '−' + x);
      if (!add.length && !del.length) return;
      out.push(empty === undefined ? name + ' ' + [...add, ...del].join(', ') : name + ': ' + (before.length ? before.join(', ') : empty) + ' → ' + (after.length ? after.join(', ') : empty));
    };
  list('สิทธิ์', k.scopes, b.scopes);
  list('node', k.nodes || [], b.nodes, 'ทุก node');
  list('กลุ่ม rank', k.rank_groups || [], b.rank_groups, 'ทุกกลุ่ม');
  list('คำสั่ง RCON', k.rcon_commands || [], b.rcon_commands, 'ทุกคำสั่ง');
  list('IP', k.allowed_ips || [], b.allowed_ips, 'ทุก IP');
  const exp = (t) => (t ? new Date(t).toLocaleString() : 'ไม่หมดอายุ');
  if (exp(k.expires_at) !== exp(b.expires_at)) out.push('หมดอายุ: ' + exp(k.expires_at) + ' → ' + exp(b.expires_at));
  if ((k.label || '') !== b.label) out.push('ชื่อเรียก: “' + (k.label || '') + '” → “' + b.label + '”');
  return out;
}
async function saveKeyEdit(body) {
  const k = editingKey,
    diff = keyEditDiff(k, body);
  if (!diff.length) return Panel.message('ไม่มีอะไรเปลี่ยน');
  if (!(await Panel.ask('แก้ไข key ' + k.id + ' (secret เดิมยังใช้ได้):\n' + diff.join('\n')))) return;
  const patch = { label: body.label, scopes: body.scopes, nodes: body.nodes, rcon_commands: body.rcon_commands, rank_groups: body.rank_groups, allowed_ips: body.allowed_ips, expires_at: body.expires_at || null };
  try {
    await Panel.api('/v1/keys/' + encodeURIComponent(k.id), 'PATCH', patch, { 'If-Match': '"' + k.version + '"' });
  } catch (e) {
    if (e.message.startsWith('412')) {
      endKeyEdit();
      await loadKeys();
      throw Error('มีคนแก้ key นี้ไปแล้ว · โหลดรายการใหม่แล้ว กดแก้ไขอีกครั้ง');
    }
    throw e;
  }
  endKeyEdit();
  await loadKeys();
  Panel.message('แก้ไข key ' + k.id + ' แล้ว · มีผลทันที');
}
bind('copyKey', async () => {
  await navigator.clipboard.writeText($('newKeyToken').textContent);
  Panel.message('คัดลอก token แล้ว');
});
// RCON console: one command per request, the reply appended to a transcript; ↑/↓ recall history.
const rconHistory = [];
let rconCursor = 0;
function rconLog(text, kind) {
  const line = document.createElement('div');
  line.className = 'rcon-' + kind;
  line.textContent = text;
  $('rconLog').append(line);
  $('rconLog').scrollTop = $('rconLog').scrollHeight;
}
function rconTarget() {
  if (!$('rconLog') || !val('node')) return;
  $('rconCurl').textContent =
    'curl -X POST ' + location.origin + '/v1/' + nodePath() + 'rcon \\\n  -H "Authorization: Bearer $MCM_KEY" -H "Content-Type: application/json" \\\n  -d \'{"command": "list"}\'';
}
async function sendRCON(command) {
  command = command.trim();
  if (!command) return;
  rconHistory.push(command);
  rconCursor = rconHistory.length;
  rconLog('> ' + command, 'cmd');
  try {
    const out = await Panel.api('/v1/' + nodePath() + 'rcon', 'POST', { command });
    if (out.job) return rconLog('VM ยังทำงานไม่เสร็จ · ลองอีกครั้ง', 'err');
    rconLog(out.output || '(ไม่มีข้อความตอบกลับ)', 'out');
  } catch (e) {
    rconLog(e.message.replace(/^\d+ · /, ''), 'err');
  }
}
$('rconForm')?.addEventListener(
  'submit',
  run(async () => {
    const command = val('rconInput');
    $('rconInput').value = '';
    await sendRCON(command);
  })
);
$('rconInput')?.addEventListener('keydown', (e) => {
  if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return;
  e.preventDefault();
  rconCursor = Math.max(0, Math.min(rconHistory.length, rconCursor + (e.key === 'ArrowUp' ? -1 : 1)));
  $('rconInput').value = rconHistory[rconCursor] ?? '';
});
$('rconQuick')?.addEventListener('click', (e) => {
  const cmd = e.target.closest('[data-cmd]')?.dataset.cmd;
  if (!cmd) return;
  if (cmd.endsWith(' ')) {
    $('rconInput').value = cmd;
    $('rconInput').focus();
  } else run(() => sendRCON(cmd))();
});
bind('register', () =>
  api('nodes', 'POST', { id: val('nodeID'), url: val('nodeURL'), token_env: val('tokenEnv') })
);
bind('removeNode', async () => {
  if (await Panel.ask('นำ node ออกจากทะเบียน?'))
    return api('registrations/' + encodeURIComponent(val('removeNodeID')), 'DELETE');
});
run(async () => {
  const node = $('node');
  if (node?.tagName === 'SELECT') {
    let nodes = await Panel.api('/v1/nodes');
    // On the status page the Fleet table already lists Fleet servers with their controls.
    if ($('whitelistRows') || $('rconLog')) nodes = nodes.filter((n) => n.fleet);
    if ($('fleetServers') && $('agentNodes')) {
      nodes = nodes.filter((n) => !n.fleet);
      $('agentNodesEmpty').hidden = nodes.length > 0;
      $('agentNodeControls').hidden = nodes.length === 0;
    }
    node.replaceChildren(...nodes.map((n) => new Option(n.id, n.id)));
    Panel.restore('node');
    const wanted = new URLSearchParams(location.search).get('node');
    if (wanted && nodes.some((n) => n.id === wanted)) {
      node.value = wanted;
      await Panel.remember('node');
    }
    nodeSelected();
  }
  if ($('auditRows')) await auditPages.go();
  if ($('keyRows')) {
    await loadKeys();
    await loadKeyNodes();
    keyFormState();
  }
})();
