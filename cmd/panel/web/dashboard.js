'use strict';
// Dashboard: VM status cards from GET /v1/fleet/status; checks queue ordinary "metrics" jobs.
const { $, bind, run } = Panel;
const fleet = (path, method, body) => Panel.api('/v1/fleet/' + path, method, body);
const stateText = { online: 'ออนไลน์', offline: 'ติดต่อไม่ได้', checking: 'กำลังตรวจ…', unknown: 'ยังไม่เคยตรวจ' };
const staleAfter = 5 * 60e3;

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
      li.dataset.active = String(sv.active);
      ul.append(li);
    }
    c.append(el('p', '', 'Minecraft'), ul);
  }
  if (st.state === 'offline' && st.error) c.append(el('p', 'vm-error', st.error));
  const notes = [];
  if (st.checked) notes.push('ตรวจล่าสุด ' + ago(st.checked));
  if (m && st.state === 'offline') notes.push('ข้อมูลด้านบนจาก ' + ago(st.seen));
  if (st.pending) notes.push('งานค้าง ' + st.pending);
  if (notes.length) c.append(el('p', '', notes.join(' · ')));
  return c;
}

let timer;
async function load() {
  const rows = await fleet('status');
  clearTimeout(timer);
  $('vmEmpty').hidden = rows.length > 0;
  $('vmCards').replaceChildren(...rows.map(card));
  const online = rows.filter((r) => r.state === 'online').length;
  $('vmSummary').textContent = rows.length ? 'ออนไลน์ ' + online + ' / ' + rows.length : '';
  // Poll only while a check is queued or running.
  if (rows.some((r) => r.state === 'checking')) timer = setTimeout(run(load), 2000);
  return rows;
}
async function check(rows) {
  rows = rows.filter((r) => r.state !== 'checking');
  if (!rows.length) return;
  for (const r of rows)
    await fleet('jobs', 'POST', { host: r.host.id, action: 'metrics', input: {} });
  await load();
}
bind('checkAll', async () => check(await fleet('status')));
// Opening the dashboard re-checks only hosts whose latest check is missing or older than 5 minutes.
// A Panel without Fleet (or a failed read) is noted in place rather than raised as a modal.
(async () => {
  const rows = await load();
  await check(rows.filter((r) => !r.checked || Date.now() - new Date(r.checked) > staleAfter));
})().catch((e) => {
  $('vmSummary').textContent = 'อ่านสถานะไม่ได้: ' + e.message;
});
