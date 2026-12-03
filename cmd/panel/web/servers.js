'use strict';
// Server status page, Fleet part: every Minecraft server on every VM, live from the VM agents,
// with service controls and live logs. Wrapped in a function: nodes.js shares this page's scope.
(() => {
  const { $, bind, run } = Panel;
  const fleet = (path, method, body) => Panel.api('/v1/fleet/' + path, method, body);
  const busy = new Map(); // "host/server" → verb in progress
  const verbText = { start: 'เริ่ม', stop: 'หยุด', restart: 'รีสตาร์ต', logs: 'Logs' };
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
  function render() {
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
        const actions = document.createElement('td');
        actions.className = 'server-actions';
        const off = !!doing || !online;
        actions.append(
          button('Live log', () => Panel.tail(host, sv.server), !online, 'ghost'),
          button('เริ่ม', () => act(host, sv, 'start'), off || sv.active),
          button('หยุด', () => act(host, sv, 'stop'), off || !sv.active),
          button('รีสตาร์ต', () => act(host, sv, 'restart'), off || !sv.active),
          button('Logs', () => act(host, sv, 'logs'), off)
        );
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
    if (verb !== 'logs' && !(await Panel.ask(verbText[verb] + ' ' + sv.server + ' บน ' + host + '?'))) return;
    busy.set(key, verb);
    render();
    try {
      const j = await fleet('jobs', 'POST', { host, action: 'service', input: { service: unit, verb, confirm: unit } });
      Panel.follow(j.id, host + ' / ' + verbText[verb] + ' ' + sv.server);
      const result = await Panel.waitJob(j.id);
      Panel.show(verb === 'logs' ? (result.output ?? result) : result);
      if (verb === 'logs' && $('output')) $('output').parentElement.open = true;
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
