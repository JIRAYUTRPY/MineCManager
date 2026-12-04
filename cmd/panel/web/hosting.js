'use strict';
// Hosting page: Cloudflare account, the Panel's domain (Tunnel or A record), game-server domains
// and backup storage. Jobs that change DNS or the tunnel run on the Panel and stream to the console.
(() => {
  const { $, value: v, bind, run } = Panel;
  const api = (path, method, body) => Panel.api('/v1/fleet/' + path, method, body);
  let cloud = {},
    zones = [],
    statuses = [],
    binding = null; // {host, server} being bound

  async function panelJob(action, input = {}) {
    const j = await api('jobs', 'POST', { host: '', action, input });
    Panel.follow(j.id, 'Panel / ' + action);
    const result = await Panel.waitJob(j.id);
    await load();
    return result;
  }
  function zoneOptions(select, keep) {
    const was = keep ?? select.value;
    select.replaceChildren(...zones.map((z) => new Option(z.name, z.id)));
    if (was) select.value = was;
  }
  function el(tag, text, attrs = {}) {
    return Object.assign(document.createElement(tag), { textContent: text ?? '' }, attrs);
  }

  async function load() {
    cloud = await api('cloud');
    zones = cloud.connected ? (await api('zones').catch(() => ({ zones: [] }))).zones : [];
    render();
  }
  function render() {
    const c = cloud,
      caps = c.capabilities || {};
    $('cfState').dataset.status = c.connected ? 'succeeded' : 'queued';
    $('cfState').textContent = c.connected ? 'เชื่อมแล้ว' : 'ยังไม่เชื่อม';
    $('cfConnect').hidden = !!c.connected;
    $('cfConnected').hidden = !c.connected;
    $('cfTemplate').href = c.token_template || 'https://dash.cloudflare.com/profile/api-tokens';
    $('cfOAuth').hidden = !c.oauth_available;
    if (c.connected) {
      const badge = (ok, label) => el('span', (ok ? '✓ ' : '✗ ') + label, { className: 'badge', title: ok ? 'ใช้ได้' : 'token ไม่มีสิทธิ์นี้' });
      $('cfInfo').replaceChildren(
        el('b', c.account_name || c.account),
        el('span', c.auth === 'oauth' ? ' · OAuth ' : ' · API token '),
        badge(caps.zones, 'DNS / Zones'),
        badge(caps.tunnel, 'Tunnel'),
        badge(caps.r2, 'R2')
      );
    }
    for (const s of document.querySelectorAll('[data-needs-cf]')) s.hidden = !c.connected;
    for (const id of ['panelZone', 'bindZone', 'zone']) zoneOptions($(id));
    renderPanelDomain();
    renderDomains();
    renderStorage();
  }

  // Panel domain: an active tunnel or A record replaces the form with its status.
  function renderPanelDomain() {
    const t = cloud.tunnel,
      a = cloud.panel_dns?.name ? cloud.panel_dns : null,
      view = $('tunnelView');
    $('tunnelForm').hidden = !!(t || a);
    view.replaceChildren();
    if (t) {
      const healthy = t.status === 'healthy';
      view.append(
        el('p', '', { className: 'stat-row' }),
        el('div', '', { className: 'toolbar' })
      );
      view.firstChild.append(
        el('span', healthy ? 'ออนไลน์' : t.status === 'inactive' ? 'รอ cloudflared' : t.status, { className: 'status-badge', dataset: { status: healthy ? 'succeeded' : 'running' } }),
        el('a', 'https://' + t.hostname, { href: 'https://' + t.hostname, target: '_blank', rel: 'noreferrer' }),
        el('span', ' · Cloudflare Tunnel · ' + t.connections + ' connection')
      );
      const remove = el('button', 'ปิด Tunnel', { className: 'danger', type: 'button' });
      remove.onclick = run(async () => {
        if (await Panel.ask('ปิด Tunnel และลบ DNS ของ ' + t.hostname + '? Panel จะเข้าได้จากเครื่องนี้เท่านั้น')) await panelJob('tunnel-remove');
      });
      view.lastChild.append(remove);
      if (!healthy) view.append(el('p', 'ถ้าค้างนาน: ตรวจว่า service cloudflared รันอยู่ (docker compose ps)', { className: 'hint' }));
    } else if (a) {
      view.append(el('p', '', { className: 'stat-row' }), el('div', '', { className: 'toolbar' }));
      view.firstChild.append(
        el('a', 'https://' + a.name, { href: 'https://' + a.name, target: '_blank', rel: 'noreferrer' }),
        el('span', ' → ' + a.ip + (a.proxied ? ' · proxied' : ' · DNS only'))
      );
      const remove = el('button', 'ลบโดเมน', { className: 'danger', type: 'button' });
      remove.onclick = run(async () => {
        if (await Panel.ask('ลบ DNS ของ ' + a.name + '?')) await panelJob('panel-dns', { remove: true });
      });
      view.lastChild.append(remove);
    }
    const mode = document.querySelector('[name=panelMode]:checked')?.value;
    $('panelIPLabel').hidden = $('panelProxyLabel').hidden = mode !== 'a';
    $('tunnelMissing').hidden = mode !== 'tunnel' || cloud.tunnel_available;
  }
  for (const r of document.querySelectorAll('[name=panelMode]')) r.addEventListener('change', renderPanelDomain);
  bind('panelDomainBtn', async () => {
    const mode = document.querySelector('[name=panelMode]:checked').value,
      zone = v('panelZone'),
      name = v('panelSub');
    const host = (name ? name + '.' : '') + (zones.find((z) => z.id === zone)?.name || '');
    if (mode === 'tunnel') {
      if (!cloud.tunnel_available) throw Error('ต้องรัน Panel ด้วย docker compose ที่มี service cloudflared');
      if (!(await Panel.ask('เปิด Panel ที่ https://' + host + ' ผ่าน Cloudflare Tunnel?'))) return;
      const r = await panelJob('tunnel-setup', { zone, name });
      Panel.message(r.status === 'healthy' ? 'Panel ออนไลน์ที่ ' + r.url : 'สร้าง Tunnel แล้ว รอ cloudflared ต่อ');
    } else {
      if (!(await Panel.ask('ชี้ ' + host + ' ไปที่ ' + v('panelIP') + '?'))) return;
      await panelJob('panel-dns', { zone, name, ip: v('panelIP'), proxied: $('panelProxied').checked });
    }
  });

  // Game domains: one row per server reported by the VM agents, plus bindings of offline servers.
  function renderDomains() {
    const bound = Object.fromEntries((cloud.domains || []).map((d) => [d.host + '/' + d.server, d])),
      rows = [];
    const seen = new Set();
    for (const st of statuses)
      for (const sv of st.servers || []) {
        seen.add(st.host.id + '/' + sv.server);
        rows.push({ host: st.host.id, server: sv.server, port: sv.port, d: bound[st.host.id + '/' + sv.server] });
      }
    for (const [k, d] of Object.entries(bound)) if (!seen.has(k)) rows.push({ host: d.host, server: d.server, port: d.port, d });
    $('domainRows').replaceChildren(
      ...rows.map((r) => {
        const tr = document.createElement('tr');
        tr.append(el('td', r.host), el('td', r.server), el('td', String(r.port || '')));
        const addr = el('td');
        if (r.d) {
          const shown = r.d.port !== 25565 && !r.d.srv ? r.d.name + ':' + r.d.port : r.d.name;
          addr.append(el('code', shown), el('span', ' → ' + r.d.ip + (r.d.srv ? ' · SRV :' + r.d.port : ''), { className: 'hint' }));
        } else addr.append(el('span', '—', { className: 'hint' }));
        const actions = el('td', '', { className: 'server-actions' });
        const edit = el('button', r.d ? 'แก้' : 'ผูกโดเมน', { type: 'button', className: r.d ? 'ghost' : '' });
        edit.disabled = !cloud.connected;
        edit.onclick = () => openBind(r);
        actions.append(edit);
        if (r.d) {
          const del = el('button', 'ลบ', { type: 'button', className: 'danger' });
          del.onclick = run(async () => {
            if (await Panel.ask('ลบ DNS ของ ' + r.d.name + '?')) await panelJob('dns-unbind', { host: r.host, server: r.server });
          });
          actions.append(del);
        }
        tr.append(addr, actions);
        return tr;
      })
    );
    $('domainsEmpty').hidden = rows.length > 0;
  }
  function openBind(r) {
    binding = r;
    $('bindTitle').textContent = 'โดเมนของ ' + r.server + ' บน ' + r.host;
    const zone = r.d ? zones.find((z) => z.id === r.d.zone) : null;
    $('bindSub').value = r.d && zone ? r.d.name.slice(0, -(zone.name.length + 1)) : r.server;
    if (zone) $('bindZone').value = zone.id;
    $('bindForm').hidden = false;
    $('bindSub').focus();
  }
  bind('bindCancel', () => ($('bindForm').hidden = true));
  bind('bindBtn', async () => {
    if (!binding) return;
    const r = await panelJob('dns-bind', { host: binding.host, server: binding.server, zone: v('bindZone'), name: v('bindSub'), port: binding.port });
    $('bindForm').hidden = true;
    Panel.message('ผู้เล่นเข้าได้ที่ ' + r.address + ' (DNS อาจใช้เวลาสักครู่)');
  });

  // Storage
  function renderStorage() {
    const st = cloud.storage || {},
      p = $('stProvider');
    if (!p.dataset.touched) {
      p.value = st.provider || 'r2';
      $('stBucket').value = st.bucket || '';
      $('stRegion').value = st.region || '';
      $('stEndpoint').value = st.endpoint || '';
      $('stAccess').value = st.access_key || '';
      $('stDerive').checked = st.provider !== 'r2' || st.derived || !st.access_key;
    }
    storageFields();
    $('stInfo').textContent = st.ready ? 'ใช้งานอยู่: ' + st.provider_name + ' · ' + st.bucket + (st.derived ? ' · key จาก Cloudflare token' : '') : 'ยังไม่ได้ตั้งค่า';
  }
  function storageFields() {
    const p = v('stProvider'),
      derive = p === 'r2' && $('stDerive').checked && cloud.connected && cloud.auth !== 'oauth';
    for (const e of document.querySelectorAll('#storage [data-st]')) {
      const tags = e.dataset.st.split(' ');
      e.hidden = tags.includes('keys') ? derive : !tags.includes(p);
    }
    const pick = $('stBucketPick');
    pick.hidden = !(p === 'r2' && cloud.capabilities?.r2);
    $('stBucket').hidden = !pick.hidden;
    if (!pick.hidden && !pick.dataset.loaded) {
      pick.dataset.loaded = '1';
      api('cloud/buckets')
        .then(({ buckets }) => {
          pick.replaceChildren(new Option('เลือก bucket…', ''), ...buckets.map((b) => new Option(b.name, b.name)));
          pick.value = $('stBucket').value;
        })
        .catch(() => {
          pick.hidden = true;
          $('stBucket').hidden = false;
        });
    }
  }
  $('stProvider').addEventListener('change', (e) => {
    e.target.dataset.touched = '1';
    storageFields();
  });
  $('stDerive').addEventListener('change', storageFields);
  $('stBucketPick').addEventListener('change', (e) => ($('stBucket').value = e.target.value));
  bind('stSave', async () => {
    const p = v('stProvider'),
      derive = $('stAccess').closest('label').hidden; // keys hidden: R2 keys come from the token
    await api('cloud/storage', 'PUT', {
      provider: p,
      bucket: v('stBucket'),
      region: v('stRegion'),
      endpoint: v('stEndpoint'),
      access_key: derive ? '' : v('stAccess'),
      secret_key: derive ? '' : $('stSecret').value
    });
    $('stSecret').value = '';
    delete $('stProvider').dataset.touched;
    await load();
    Panel.message('บันทึก storage แล้ว · กด "ทดสอบ" เพื่อยืนยันสิทธิ์');
  });
  bind('stTest', async () => {
    const r = await panelJob('storage-test');
    Panel.message('ใช้งานได้: ' + r.provider + ' · ' + r.bucket);
  });
  bind('stCreate', async () => {
    const name = await Panel.askText('ชื่อ bucket ใหม่ (a-z, 0-9, -)');
    if (!name) return;
    await api('cloud/buckets', 'POST', { name });
    $('stBucket').value = name;
    delete $('stBucketPick').dataset.loaded;
    storageFields();
  });

  // Account
  bind('cfConnectBtn', async () => {
    const r = await api('cloud/token', 'PUT', { token: $('cfToken').value.trim(), account: $('cfAccount').hidden ? '' : v('cfAccount') });
    if (r.choose_account) {
      $('cfAccount').replaceChildren(...r.choose_account.map((a) => new Option(a.name, a.id)));
      $('cfAccount').hidden = false;
      Panel.message('token นี้เข้าถึงหลายบัญชี เลือกบัญชีแล้วกดเชื่อมอีกครั้ง');
      return;
    }
    $('cfToken').value = '';
    $('cfAccount').hidden = true;
    await load();
  });
  bind('cfRefresh', load);
  bind('cfDisconnect', async () => {
    if (await Panel.ask('ยกเลิกการเชื่อม Cloudflare? DNS ที่สร้างไว้ยังอยู่ แต่ Panel จะจัดการไม่ได้จนกว่าจะเชื่อมใหม่')) {
      await api('cloud/token', 'DELETE');
      await load();
    }
  });
  bind('cfOAuth', async () => {
    const { url } = await api('cloud/oauth/start', 'POST', { redirect: location.origin + '/fleet/hosting' });
    location.assign(url);
  });

  // Advanced DNS
  bind('saveDNS', async () => {
    if (!(await Panel.ask('เปลี่ยน Cloudflare DNS ของ ' + v('dnsName') + '?'))) return;
    await panelJob('dns', {
      zone: v('zone'),
      name: v('dnsName'),
      type: v('dnsType'),
      content: v('dnsContent'),
      record_id: v('recordID'),
      web: $('webProxy').checked,
      ...(v('dnsType') === 'SRV' ? { data: JSON.parse($('srv').value) } : {})
    });
  });

  Panel.live('status', (list) => {
    statuses = list;
    renderDomains();
  });
  run(async () => {
    // Back from Cloudflare's OAuth consent screen.
    const q = new URLSearchParams(location.search);
    if (q.get('code') && q.get('state')) {
      history.replaceState(null, '', location.pathname);
      await api('cloud/oauth/callback', 'POST', { code: q.get('code'), state: q.get('state') });
    } else if (q.get('error')) {
      history.replaceState(null, '', location.pathname);
      throw Error('Cloudflare ไม่อนุญาต: ' + q.get('error'));
    }
    await load();
  })();
})();
