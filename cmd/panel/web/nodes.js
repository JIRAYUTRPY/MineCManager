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
  const list = await api(nodePath() + 'plugins');
  $('pluginsEmpty').hidden = list.length > 0;
  $('pluginRows').replaceChildren(
    ...list.map((p) => {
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
}
let catalogItems = [],
  catalogSeq = 0;
async function loadCatalog() {
  if (!$('catalogList') || !val('node')) return;
  const seq = ++catalogSeq,
    q = val('catalogQuery');
  $('catalogTarget').textContent = 'กำลังโหลดรายการ…';
  let data;
  try {
    data = await Panel.api('/v1/' + nodePath() + 'catalog?q=' + encodeURIComponent(q));
  } catch (e) {
    if (seq !== catalogSeq) return;
    $('catalogTarget').textContent = 'โหลดแคตตาล็อกไม่ได้: ' + e.message;
    $('catalogList').replaceChildren();
    $('catalogInstall').disabled = true;
    return;
  }
  if (seq !== catalogSeq) return;
  const t = data.target,
    what = t.kind === 'mod' ? 'mod (Fabric)' : 'ปลั๊กอิน';
  $('catalogTarget').textContent =
    what + ' สำหรับ ' + t.platform + (t.version ? ' ' + t.version : '') + (t.known ? '' : ' (ไม่ทราบเวอร์ชันของ node นี้ แสดงทุกเวอร์ชัน)') + (q ? ' · ค้นหา “' + q + '”' : ' · เรียงตามยอดดาวน์โหลด');
  catalogItems = data.items;
  $('catalogList').replaceChildren(
    ...catalogItems.map((it) => new Option(it.title + ' · ' + it.downloads.toLocaleString() + ' ดาวน์โหลด', it.slug || it.id))
  );
  $('catalogInstall').disabled = catalogItems.length === 0;
  showCatalogItem();
}
function showCatalogItem() {
  const it = catalogItems.find((x) => (x.slug || x.id) === $('catalogList').value);
  $('catalogInfo').textContent = it ? it.description : 'ไม่พบรายการที่ตรงกับ node นี้';
}
let catalogTimer;
$('catalogQuery')?.addEventListener('input', () => {
  clearTimeout(catalogTimer);
  catalogTimer = setTimeout(run(loadCatalog), 400);
});
$('catalogList')?.addEventListener('change', showCatalogItem);
bind('catalogInstall', async () => {
  const project = $('catalogList').value,
    title = $('catalogList').selectedOptions[0]?.textContent.split(' · ')[0];
  if (!project) throw Error('เลือกปลั๊กอินก่อน');
  const status = await Panel.api('/v1/' + nodePath() + 'status');
  const running = status.state === 'active';
  if (running && !(await Panel.ask(title + ': ต้องหยุด server ก่อนติดตั้ง · หยุด → ติดตั้ง → เริ่ม server ใหม่ เลยไหม?'))) return;
  if (!running && !(await Panel.ask('ติดตั้ง ' + title + ' บน ' + val('node') + '?'))) return;
  if (running) await Panel.api('/v1/' + nodePath() + 'actions', 'POST', { action: 'stop' });
  let res;
  try {
    res = await Panel.api('/v1/' + nodePath() + 'catalog', 'POST', { project });
  } finally {
    if (running) await Panel.api('/v1/' + nodePath() + 'actions', 'POST', { action: 'start' });
  }
  show(res);
  const word = { installed: 'ติดตั้งแล้ว', present: 'มีอยู่แล้ว', failed: 'ไม่สำเร็จ' };
  Panel.message(res.results.map((r) => r.file + ': ' + word[r.status] + (r.error ? ' (' + r.error + ')' : '')).join(' · '));
  await loadPlugins();
});
function nodeSelected() {
  run(loadPlugins)();
  run(loadCatalog)();
  run(loadWhitelist)();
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
  const canWrite = !!$('whitelistForm');
  $('whitelistRows').replaceChildren(
    ...data.players.map((p) => {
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
  $('whitelistEmpty').hidden = data.players.length > 0;
}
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
bind('readConfig', async () => {
  const path = nodePath() + 'config?path=' + encodeURIComponent(val('configPath'));
  const v = await api(path);
  $('configContent').value = v.content;
  configHash = v.sha256;
  loadedPath = path;
});
const configTarget = () => {
  const path = nodePath() + 'config?path=' + encodeURIComponent(val('configPath'));
  if (!configHash || loadedPath !== path) throw Error('อ่าน config ของ node/path นี้ก่อน');
  return path;
};
bind('saveConfig', async () => {
  const target = configTarget();
  if (!await Panel.ask('บันทึก config?')) return;
  const v = await api(target, 'PUT', $('configContent').value, {
    'Content-Type': 'text/plain',
    'If-Match': '"' + configHash + '"'
  });
  configHash = v.sha256;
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
bind('keys', () => api('keys'));
bind('audit', () => api('audit?limit=100'));
const list = (id) =>
  val(id)
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
bind('createKey', () =>
  api('keys', 'POST', {
    id: val('keyID'),
    scopes: list('scopes'),
    nodes: list('keyNodes'),
    ...(val('expiry') ? { expires_at: val('expiry') } : {})
  })
);
bind('revoke', async () => {
  if (await Panel.ask('ยกเลิก key ' + val('revokeID') + '?'))
    return api('keys/' + encodeURIComponent(val('revokeID')), 'DELETE');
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
    if ($('whitelistRows')) nodes = nodes.filter((n) => n.fleet);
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
  if ($('audit')) await api('audit?limit=100');
  if ($('keys')) await api('keys');
})();
