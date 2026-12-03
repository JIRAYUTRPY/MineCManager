'use strict';
window.Panel = (() => {
  const $ = (id) => document.getElementById(id);
  const value = (id) => $(id).value.trim();
  const page = document.body.dataset.page;
  const fields = (document.body.dataset.fields || '').split(/\s+/).filter(Boolean);
  const stored = Object.fromEntries(
    Array.from(document.querySelectorAll('#pageState [data-field]'), (el) => [el.dataset.field, el.value])
  );
  // One <dialog> for errors, confirmations and typed confirmations; requests queue one at a time.
  let modals = Promise.resolve();
  function modal(text, kind) {
    const open = () =>
      new Promise((resolve) => {
        let d = $('modal');
        if (!d) {
          d = document.createElement('dialog');
          d.id = 'modal';
          d.innerHTML =
            '<form method="dialog"><h2></h2><p></p><input autocomplete="off" spellcheck="false"><menu><button value="cancel">ยกเลิก</button><button value="ok" class="primary">ตกลง</button></menu></form>';
          document.body.append(d);
        }
        const input = d.querySelector('input');
        d.dataset.kind = kind;
        d.querySelector('h2').textContent = { error: 'เกิดข้อผิดพลาด', confirm: 'ยืนยัน', prompt: 'ยืนยัน' }[kind];
        d.querySelector('p').textContent = text;
        input.hidden = kind !== 'prompt';
        input.value = '';
        d.querySelector('[value=cancel]').hidden = kind === 'error';
        d.returnValue = '';
        d.addEventListener(
          'close',
          () => resolve(kind === 'prompt' ? (d.returnValue === 'ok' ? input.value : null) : d.returnValue === 'ok'),
          { once: true }
        );
        d.showModal();
        (kind === 'prompt' ? input : d.querySelector(kind === 'error' ? '[value=ok]' : '[value=cancel]')).focus();
      });
    const shown = modals.then(open);
    modals = shown.catch(() => {});
    return shown;
  }
  const ask = (text) => modal(text, 'confirm'),
    askText = (text) => modal(text, 'prompt');
  const message = (text, error = false) => {
    if (error && text) {
      modal(text, 'error');
      text = '';
    }
    $('message').textContent = text;
    $('message').dataset.error = 'false';
  };
  // The output box may be folded (account setting); a badge tells that it has new content.
  const show = (data) => {
    if (!$('output')) return;
    $('output').textContent = typeof data === 'string' ? data : JSON.stringify(data, null, 2);
    $('outputNew').hidden = $('output').parentElement.open;
  };
  $('output')?.parentElement.addEventListener('toggle', (e) => {
    if (e.target.open) $('outputNew').hidden = true;
  });
  // Click and submit handlers: errors go to the modal; the triggering button shows a spinner
  // (aria-busy) and ignores repeat clicks until the handler finishes. It does not touch
  // `disabled`, which some handlers manage themselves.
  const busy = new WeakSet();
  const run = (fn) => async (event) => {
    event?.preventDefault();
    const target = event?.currentTarget;
    const button =
      target instanceof HTMLButtonElement ? target : target?.querySelector?.('button:not([type="button"])');
    if (button && busy.has(button)) return;
    if (event) message('');
    if (button) {
      busy.add(button);
      button.setAttribute('aria-busy', 'true');
    }
    try {
      await fn(event);
    } catch (err) {
      message(err.message, true);
    } finally {
      if (button) {
        busy.delete(button);
        button.removeAttribute('aria-busy');
      }
    }
  };
  const bind = (id, fn) => $(id)?.addEventListener('click', run(fn));

  async function api(path, method = 'GET', body, headers = {}) {
    const options = {
      method,
      headers: { 'X-MCM-Request': '1', ...headers },
      credentials: 'same-origin',
      cache: 'no-store',
      redirect: 'error'
    };
    if (body !== undefined) {
      if (body instanceof Blob || typeof body === 'string') options.body = body;
      else {
        options.headers['Content-Type'] = 'application/json';
        options.body = JSON.stringify(body);
      }
    }
    if (path.startsWith('/v1/me/preferences/')) options.keepalive = true;
    const response = await fetch(path, options),
      raw = await response.text();
    if (!response.ok) {
      if (response.status === 401 && page !== 'login' && page !== 'setup')
        location.assign('/login?next=' + encodeURIComponent(location.pathname));
      if (path === '/v1/auth/login' && response.status === 403)
        throw Error('ชื่อผู้ใช้หรือรหัสผ่านไม่ถูกต้อง หรือบัญชีถูกปิด');
      if (path === '/v1/auth/bootstrap' && response.status === 403)
        throw Error('Admin key ไม่ถูกต้องหรือหมดสิทธิ์');
      if (path === '/v1/auth/reset' && response.status === 403)
        throw Error('Admin key ไม่ถูกต้อง หรือไม่มีชื่อผู้ใช้นี้');
      if (path === '/v1/auth/reset' && response.status === 400)
        throw Error('ชื่อผู้ใช้ไม่ถูกต้อง หรือรหัสผ่านสั้นกว่า 12 ตัวอักษร');
      throw Error(response.status + ' · ' + raw.trim());
    }
    try {
      return JSON.parse(raw);
    } catch {
      return raw;
    }
  }

  function restore(id) {
    const el = $(id);
    if (!el || !Object.hasOwn(stored, id)) return;
    if (el.tagName === 'SELECT' && !Array.from(el.options).some((o) => o.value === stored[id])) return;
    el.value = stored[id];
  }
  let pending = Promise.resolve(),
    writes = 0;
  function remember(id) {
    if (!fields.includes(id) || !$(id)) return Promise.resolve();
    const selection = $(id).value;
    if (stored[id] === selection && !writes) return Promise.resolve();
    ++writes;
    const save = pending
      .then(() => api('/v1/me/preferences/' + page, 'PUT', { [id]: selection }))
      .then(() => {
        stored[id] = selection;
      })
      .finally(() => {
        --writes;
      });
    pending = save.catch((err) => message('บันทึกค่าที่เลือกไม่สำเร็จ · ' + err.message, true));
    return save;
  }
  for (const field of fields) {
    restore(field);
    $(field)?.addEventListener('change', () => {
      remember(field).catch(() => {});
    });
  }
  document.addEventListener('click', (event) => {
    const a = event.target.closest('a[href]');
    if (
      !writes ||
      !a ||
      a.origin !== location.origin ||
      a.target ||
      event.ctrlKey ||
      event.metaKey ||
      event.shiftKey
    )
      return;
    event.preventDefault();
    pending.then(() => location.assign(a.href));
  });
  $('authForm')?.addEventListener(
    'submit',
    run(async () => {
      const button = $('authForm').querySelector('button');
      button.disabled = true;
      try {
        const input = { username: value('username'), password: $('password').value };
        const setup = page === 'setup',
          reset = page === 'reset-password';
        if (reset) await api('/v1/auth/reset', 'POST', { ...input, admin_key: $('bootstrapKey').value });
        if (setup) input.admin_key = $('bootstrapKey').value;
        await api('/v1/auth/' + (setup ? 'bootstrap' : 'login'), 'POST', input);
        location.replace(document.body.dataset.next || '/');
      } finally {
        button.disabled = false;
      }
    })
  );
  bind('logout', async () => {
    await pending;
    await api('/v1/auth/logout', 'POST', {});
    location.replace('/login');
  });
  $('passwordForm')?.addEventListener(
    'submit',
    run(async () => {
      await api('/v1/me/password', 'POST', {
        current_password: $('oldPassword').value,
        new_password: $('newPassword').value
      });
      location.replace('/login');
    })
  );
  // Fleet server tables: the Agent cell shows the node (with links) or a button to install it.
  const bridgeFits = (sv) => sv.platform === 'paper' && /^1\.21(\.\d+)?$/.test(sv.version);
  function agentCell(st, sv, install) {
    const td = document.createElement('td');
    td.className = 'agent-cell';
    const a = st.agent;
    if (a && a.server === sv.server) {
      const badge = document.createElement('span');
      badge.className = 'badge-ok';
      badge.textContent = 'เชื่อมแล้ว' + (a.bridge ? ' · bridge' : '');
      const links = [['ปลั๊กอิน', '/nodes/plugins'], ['Config', '/nodes/config']].map(([text, href]) => {
        const l = document.createElement('a');
        l.href = href + '?node=' + encodeURIComponent(a.node);
        l.textContent = text;
        return l;
      });
      td.append(badge, ' ', links[0], ' · ', links[1]);
    } else if (a) {
      td.textContent = 'Agent ของ VM นี้ใช้กับ ' + a.server;
    } else {
      const b = document.createElement('button');
      b.type = 'button';
      b.textContent = 'เชื่อม Agent';
      b.onclick = run(install);
      td.append(b);
    }
    return td;
  }
  return { $, value, api, bind, run, show, message, ask, askText, restore, remember, agentCell, bridgeFits };
})();
