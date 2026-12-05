'use strict';
// Server status page, Fleet part: every Minecraft server on every VM, live from the VM agents,
// with service controls and live logs. Wrapped in a function: nodes.js shares this page's scope.
(() => {
  const { $, bind, run } = Panel;
  const fleet = (path, method, body) => Panel.api('/v1/fleet/' + path, method, body);
  const busy = new Map(); // "host/server" → verb in progress
  const verbText = { start: 'เริ่ม', stop: 'หยุด', restart: 'รีสตาร์ต', status: 'สถานะ' };
  let statuses = [];

  function button(text, onclick, disabled, cls) {
    const b = document.createElement('button');
    b.type = 'button';
    b.textContent = text;
    b.disabled = disabled;
    if (cls) b.className = cls;
    b.onclick = run(onclick);
    return b;
  }
  // Rows are rebuilt only when their data changed, and wait while a row menu is open.
  let renderedKey = '',
    pending = false;
  document.addEventListener(
    'toggle',
    (e) => {
      if (pending && e.target.matches?.('#fleetServerRows details.menu') && !e.target.open) {
        pending = false;
        render();
      }
    },
    true
  );
  function render() {
    const key = JSON.stringify([statuses.map((s) => [s.host.id, s.agent?.connected, s.servers]), [...busy]]);
    if (key === renderedKey) return;
    if ($('fleetServerRows').querySelector('details.menu[open]')) {
      pending = true;
      return;
    }
    renderedKey = key;
    const rows = [];
    for (const st of statuses) for (const sv of st.servers || []) rows.push([st, sv]);
    $('fleetServerRows').replaceChildren(
      ...rows.map(([st, sv]) => {
        const host = st.host.id,
          online = !!st.agent?.connected,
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
        state.dataset.active = doing || !online ? '' : String(sv.active);
        state.textContent = doing ? verbText[doing] + '…' : !online ? 'agent ออฟไลน์' : sv.active ? 'รันอยู่' : 'หยุดอยู่';
        const actions = document.createElement('td'),
          group = document.createElement('span');
        group.className = 'row-actions';
        const off = !!doing || !online;
        group.append(
          button('Live log', () => Panel.tail(host, sv.server), !online, 'ghost'),
          Panel.menu('จัดการ', [
            { text: 'เริ่ม', onclick: () => act(host, sv, 'start'), disabled: off || sv.active },
            { text: 'รีสตาร์ต', onclick: () => act(host, sv, 'restart'), disabled: off || !sv.active },
            { text: 'หยุด', onclick: () => act(host, sv, 'stop'), disabled: off || !sv.active, danger: true },
            { text: 'สถานะ service', onclick: () => act(host, sv, 'status'), disabled: off }
          ])
        );
        actions.append(group);
        tr.append(state, actions);
        return tr;
      })
    );
    const vms = statuses.length,
      live = statuses.filter((s) => s.agent?.connected).length;
    $('fleetServersEmpty').hidden = rows.length > 0;
    $('fleetServersSeen').textContent = vms ? 'agent ออนไลน์ ' + live + ' / ' + vms + ' VM' : '';
  }
  async function act(host, sv, verb) {
    const unit = 'mcm-' + sv.server + '.service',
      key = host + '/' + sv.server;
    if (verb !== 'status' && !(await Panel.ask(verbText[verb] + ' ' + sv.server + ' บน ' + host + '?'))) return;
    busy.set(key, verb);
    render();
    try {
      const j = await fleet('jobs', 'POST', { host, action: 'service', input: { service: unit, verb, confirm: unit } });
      Panel.follow(j.id, host + ' / ' + verbText[verb] + ' ' + sv.server);
      const result = await Panel.waitJob(j.id);
      Panel.show(verb === 'status' ? (result.output ?? result) : result);
      if (verb === 'status' && $('output')) $('output').parentElement.open = true;
    } finally {
      busy.delete(key);
      render();
    }
  }
  bind('refreshFleetServers', () => render());
  Panel.live('status', (list) => {
    statuses = list;
    render();
  });
})();
