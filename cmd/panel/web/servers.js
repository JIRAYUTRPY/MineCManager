'use strict';
// Server status page, Fleet part: Minecraft servers installed on every VM, with service controls.
// Wrapped in a function: nodes.js shares this page's global scope.
(() => {
  const { $, bind, run } = Panel;
  const fleet = (path, method, body) => Panel.api('/v1/fleet/' + path, method, body);
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const fresh = 60e3;
  const busy = new Map(); // "host/server" → verb in progress

  async function wait(id) {
    for (let i = 0; i < 600; i++) {
      await sleep(1000);
      const j = await fleet('jobs/' + id);
      if (j.status === 'succeeded') return j.result;
      if (['failed', 'interrupted'].includes(j.status)) throw Error(j.error);
    }
    throw Error('งานยังทำอยู่ ดูสถานะในหน้างานล่าสุด');
  }
  const verbText = { start: 'เริ่ม', stop: 'หยุด', restart: 'รีสตาร์ต', logs: 'Logs', agent: 'ติดตั้ง Agent' };
  function button(text, onclick, disabled) {
    const b = document.createElement('button');
    b.type = 'button';
    b.textContent = text;
    b.disabled = disabled;
    b.onclick = run(onclick);
    return b;
  }
  function render(statuses) {
    const rows = [];
    for (const st of statuses) for (const sv of st.servers || []) rows.push([st, sv]);
    $('fleetServerRows').replaceChildren(
      ...rows.map(([st, sv]) => {
        const host = st.host.id,
          tr = document.createElement('tr'),
          key = host + '/' + sv.server,
          doing = busy.get(key);
        for (const text of [host, sv.server, sv.platform + ' ' + sv.version, sv.port]) {
          const td = document.createElement('td');
          td.textContent = text;
          tr.append(td);
        }
        const state = document.createElement('td');
        state.className = 'server-state';
        state.dataset.active = doing ? '' : String(sv.active);
        state.textContent = doing ? verbText[doing] + '…' : sv.active ? 'รันอยู่' : 'หยุดอยู่';
        const actions = document.createElement('td');
        actions.className = 'server-actions';
        actions.append(
          button('เริ่ม', () => act(host, sv, 'start'), !!doing || sv.active),
          button('หยุด', () => act(host, sv, 'stop'), !!doing || !sv.active),
          button('รีสตาร์ต', () => act(host, sv, 'restart'), !!doing || !sv.active),
          button('Logs', () => act(host, sv, 'logs'), !!doing)
        );
        tr.append(state, Panel.agentCell(st, sv, () => connect(host, sv)), actions);
        return tr;
      })
    );
    const seen = statuses.map((s) => s.servers_seen).filter(Boolean).sort()[0];
    $('fleetServersEmpty').hidden = rows.length > 0;
    $('fleetServersSeen').textContent = seen ? 'อ่านจาก VM ' + new Date(seen).toLocaleTimeString() : '';
  }
  let statuses = [];
  async function load(refresh = false) {
    statuses = await fleet('status');
    render(statuses);
    const stale = statuses.filter(
      (s) => s.state !== 'offline' && (refresh || !s.servers_seen || Date.now() - new Date(s.servers_seen) > fresh)
    );
    if (!stale.length) return;
    $('fleetServersSeen').textContent = 'กำลังอ่านรายการจาก VM…';
    // One read-only job per VM; a VM that cannot be read keeps its last known list.
    const results = await Promise.allSettled(
      stale.map(async (s) => wait((await fleet('jobs', 'POST', { host: s.host.id, action: 'servers', input: {} })).id))
    );
    statuses = await fleet('status');
    render(statuses);
    const failed = results.filter((r) => r.status === 'rejected');
    if (failed.length && refresh) throw failed[0].reason;
  }
  async function act(host, sv, verb) {
    const unit = 'mcm-' + sv.server + '.service',
      key = host + '/' + sv.server;
    if (verb !== 'logs' && !(await Panel.ask(verbText[verb] + ' ' + sv.server + ' บน ' + host + '?'))) return;
    busy.set(key, verb);
    render(statuses);
    try {
      const j = await fleet('jobs', 'POST', { host, action: 'service', input: { service: unit, verb, confirm: unit } });
      const result = await wait(j.id);
      Panel.show(verb === 'logs' ? (result.output ?? result) : result);
      if (verb === 'logs' && $('output')) $('output').parentElement.open = true;
    } finally {
      busy.delete(key);
      if (verb !== 'logs') await load(true).catch(() => render(statuses));
      else render(statuses);
    }
  }
  async function connect(host, sv) {
    if (!(await Panel.ask('ติดตั้ง Agent ให้ ' + sv.server + ' บน ' + host + '? Panel จะติดตั้ง mcm-agent ผ่าน SSH (ฟังเฉพาะ 127.0.0.1) แล้วลงทะเบียน node ' + host + '-' + sv.server))) return;
    const restart = Panel.bridgeFits(sv) && sv.active && (await Panel.ask('รีสตาร์ต ' + sv.server + ' หลังติดตั้งเพื่อโหลด Paper bridge? ผู้เล่นจะหลุดชั่วคราว'));
    const key = host + '/' + sv.server;
    busy.set(key, 'agent');
    render(statuses);
    try {
      const j = await fleet('jobs', 'POST', { host, action: 'agent-install', input: { server: sv.server, restart } });
      Panel.show(await wait(j.id));
      location.reload(); // the new node joins the Agent list below
    } finally {
      busy.delete(key);
      render(statuses);
    }
  }
  bind('refreshFleetServers', () => load(true));
  // On open, a Panel without Fleet (or a failed read) is noted in place, not raised as a modal,
  // so the Agent controls below stay usable.
  load().catch((e) => {
    $('fleetServersSeen').textContent = 'อ่านรายการไม่ได้: ' + e.message;
  });
})();
