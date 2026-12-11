'use strict';
// Newest health sample per node (GET /v1/health/latest), refreshed every minute; {} without metrics:read.
let healthLatest = {};
const refreshHealth = () => Panel.api('/v1/health/latest').then((h) => (healthLatest = h)).catch(() => {});
Panel.every(refreshHealth, 60000); // paused while the tab is hidden
// Dashboard: VM status cards from GET /v1/fleet/status; checks queue ordinary "metrics" jobs.
const { $, bind, run } = Panel;
const fleet = (path, method, body) => Panel.api('/v1/fleet/' + path, method, body);
const stateText = { online: 'ออนไลน์', offline: 'ออฟไลน์', checking: 'กำลังตรวจ…', unknown: 'ยังไม่เคยตรวจ', noagent: 'ไม่มี Agent' };

function el(tag, className, text) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}
function ago(t) {
  const s = (Date.now() - new Date(t)) / 1000;
  if (s < 60) return 'เมื่อสักครู่';
  if (s < 3600) return Math.round(s / 60) + ' นาทีที่แล้ว';
  if (s < 86400) return Math.round(s / 3600) + ' ชม. ที่แล้ว';
  return new Date(t).toLocaleString();
}
const gib = (b) => (b / 2 ** 30).toFixed(1);
function usage(label, used, total) {
  const m = el('meter');
  Object.assign(m, { min: 0, max: 100, low: 70, high: 90, optimum: 0, value: total ? (used / total) * 100 : 0 });
  m.title = label;
  return m;
}
function card(st) {
  const h = st.host,
    m = st.metrics,
    c = el('article', 'vm-card'),
    head = el('header');
  c.dataset.state = st.state;
  head.append(el('h3', '', h.id), el('span', 'vm-state', stateText[st.state] || st.state));
  c.append(head);
  c.append(el('p', '', [h.private_ip, h.public_ip, h.address].filter(Boolean).join(' · ')));
  if (m) {
    const dl = el('dl'),
      row = (name, ...value) => {
        const dd = el('dd');
        dd.append(...value);
        dl.append(el('dt', '', name), dd);
      };
    row('CPU', usage('CPU', m.cpu_percent, 100), m.cpu_count + ' cores · ' + m.cpu_percent + '%');
    row('RAM', usage('RAM', m.ram_total - m.ram_available, m.ram_total), gib(m.ram_total - m.ram_available) + ' / ' + gib(m.ram_total) + ' GiB');
    row('Disk', usage('Disk', m.disk_total - m.disk_free, m.disk_total), gib(m.disk_total - m.disk_free) + ' / ' + gib(m.disk_total) + ' GiB');
    if (m.uptime_seconds) row('Uptime', (m.uptime_seconds / 86400).toFixed(1) + ' วัน');
    c.append(dl);
  }
  if (st.servers) {
    const ul = el('ul', 'vm-servers');
    if (!st.servers.length) ul.append(el('li', '', 'ยังไม่มี Minecraft server'));
    for (const sv of st.servers) {
      const li = el('li', '', sv.server + ' · ' + sv.platform + ' ' + sv.version + ' · :' + sv.port + ' · ' + (sv.active ? 'รันอยู่' : 'หยุดอยู่'));
      // Health badge from the Panel's latest sample (the server's node is <vm>-<server>).
      const h = healthLatest[st.host.id + '-' + sv.server];
      if (sv.active && h?.ok) {
        const b = el('span', 'health-badge', ' · TPS ' + h.tps.toFixed(1) + ' · MSPT ' + Math.round(h.mspt) + ' ms');
        b.dataset.state = h.mspt < 40 ? 'ok' : h.mspt <= 50 ? 'warn' : 'bad';
        li.append(b);
      }
      li.dataset.active = String(sv.active);
      ul.append(li);
    }
    c.append(el('p', '', 'Minecraft'), ul);
  }
  const a = st.agent;
  if (!a) {
    const link = el('a', 'button primary', 'ติดตั้ง Agent →');
    link.href = '/fleet';
    c.append(el('p', 'vm-error', 'ยังไม่มี Agent: ติดตั้งก่อนจึงจะเห็นสถานะสด'), link);
  } else if (!a.connected) c.append(el('p', 'vm-error', 'Agent ออฟไลน์ · แสดงข้อมูลล่าสุดที่มี'));
  else if (st.state === 'offline' && st.error) c.append(el('p', 'vm-error', st.error));
  const notes = [];
  if (a?.connected) notes.push('สดจาก agent ' + (a.version || '') + Panel.agentBehind(a.version));
  else if (st.checked) notes.push('ข้อมูลเมื่อ ' + ago(st.checked));
  if (m && st.state === 'offline') notes.push('ข้อมูลด้านบนจาก ' + ago(st.seen));
  if (st.pending) notes.push('งานค้าง ' + st.pending);
  if (notes.length) c.append(el('p', '', notes.join(' · ')));
  return c;
}

// Cards follow the live stream: agents push metrics and servers, so nothing is polled.
function render(rows) {
  $('vmEmpty').hidden = rows.length > 0;
  $('vmCards').replaceChildren(...rows.map(card));
  const live = rows.filter((r) => r.agent?.connected).length;
  $('vmSummary').textContent = rows.length ? 'agent ออนไลน์ ' + live + ' / ' + rows.length : '';
}
Panel.live('status', render);
