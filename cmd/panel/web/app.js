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

  // An error answered with an HTML page comes from in front of the Panel (Cloudflare, a reverse
  // proxy): say what it means in one line instead of showing the page.
  const isPage = (response, raw) => /text\/html/i.test(response.headers.get('Content-Type') || '') || /^\s*<(!doctype|html)/i.test(raw);
  function pageError(status, raw) {
    const cloudflare = /cloudflare/i.test(raw);
    const via = cloudflare ? ' (จาก Cloudflare)' : '';
    if ([502, 503, 504, 520, 521, 522, 523, 530].includes(status) || /error 10\d\d/i.test(raw))
      return 'Panel ไม่ตอบ' + via + ' · ' + status + ': Panel อาจกำลังรีสตาร์ตหรือดับอยู่ ลองใหม่อีกสักครู่ ถ้ายังไม่หายให้ตรวจว่า Panel และ tunnel ทำงานอยู่';
    if (status === 524) return 'Panel ตอบช้าเกิน 100 วินาที' + via + ' · 524: งานอาจยังทำต่ออยู่ ตรวจผลที่หน้างานล่าสุดก่อนลองใหม่';
    if (status === 403 && cloudflare) return 'Cloudflare ปฏิเสธคำขอ · 403: ตรวจ Cloudflare Access หรือ WAF ของโดเมนนี้';
    if (status === 429) return 'ส่งคำขอถี่เกินไป' + via + ' · 429: รอสักครู่แล้วลองใหม่';
    const title = /<title>([^<]{1,120})<\/title>/i.exec(raw)?.[1]?.trim();
    return 'เกิดข้อผิดพลาด' + via + ' · ' + status + (title ? ': ' + title : '');
  }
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
    let response;
    try {
      response = await fetch(path, options);
    } catch {
      throw Error('เชื่อมต่อ Panel ไม่ได้: ตรวจอินเทอร์เน็ตหรือรอให้ Panel กลับมา แล้วลองใหม่');
    }
    const raw = await response.text();
    if (!response.ok && isPage(response, raw)) throw Error(pageError(response.status, raw));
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
  // Live Fleet data: one server-sent event stream per page, shared by every view on it.
  // "status" lists every VM (agent, live metrics, servers); "jobs" the recent jobs.
  const liveLast = {},
    liveSubs = { status: new Set(), jobs: new Set() };
  let liveSource, liveWanted = false;
  // The stream closes while the tab is hidden; on return the Panel resends the current state.
  function liveOpen() {
    if (liveSource || !liveWanted || document.hidden) return;
    liveSource = new EventSource('/v1/fleet/events');
    for (const name of Object.keys(liveSubs))
      liveSource.addEventListener(name, (e) => {
        liveLast[name] = JSON.parse(e.data);
        for (const f of liveSubs[name]) f(liveLast[name]);
      });
  }
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) return liveOpen();
    liveSource?.close();
    liveSource = undefined;
  });
  function live(event, fn) {
    liveWanted = true;
    liveOpen();
    liveSubs[event].add(fn);
    if (liveLast[event]) fn(liveLast[event]);
    return () => liveSubs[event].delete(fn);
  }

  // Console docked on the right: a job's progress or a server's live log, streamed.
  const statusText = {
    queued: 'รอคิว',
    waiting: 'รอเริ่ม',
    running: 'กำลังทำงาน',
    succeeded: 'สำเร็จ',
    failed: 'ล้มเหลว',
    interrupted: 'ถูกขัดจังหวะ',
    live: 'สด',
    ended: 'จบแล้ว'
  };
  // Log views. Jobs started from a button stream into the console docked on the right; a log the
  // person asks to see (a server's live log, a past job) opens in the log modal instead.
  let consoleStop = () => {},
    modalStop = () => {};
  function logModal() {
    let d = $('logModal');
    if (d) return d;
    d = document.createElement('dialog');
    d.id = 'logModal';
    d.className = 'console';
    d.setAttribute('aria-labelledby', 'logModalTitle');
    d.innerHTML =
      '<header><h2 id="logModalTitle"></h2><span class="state"></span><label><input type="checkbox" checked> เลื่อนตาม</label><button type="button" data-copy class="ghost">คัดลอก</button><button type="button" data-close aria-label="ปิด">ปิด</button></header><pre tabindex="0" aria-live="polite"></pre>';
    d.querySelector('[data-close]').onclick = () => d.close();
    d.querySelector('[data-copy]').onclick = () => navigator.clipboard?.writeText(d.querySelector('pre').textContent).then(() => message('คัดลอก log แล้ว'));
    // Closing (button, Esc or a click on the backdrop) stops the stream.
    d.addEventListener('close', () => modalStop());
    d.addEventListener('click', (e) => e.target === d && d.close());
    document.body.append(d);
    return d;
  }
  function consoleBox(title, modal = false) {
    let box;
    if (modal) {
      modalStop();
      box = logModal();
      if (!box.open) box.showModal();
    } else {
      consoleStop();
      box = $('jobConsole');
      if (!box) {
        box = document.createElement('section');
        box.id = 'jobConsole';
        box.className = 'console';
        box.innerHTML =
          '<header><h2></h2><span class="state"></span><label><input type="checkbox" checked> เลื่อนตาม</label><button type="button">ปิด</button></header><pre aria-live="polite"></pre>';
        box.querySelector('button').onclick = () => {
          consoleStop();
          box.hidden = true;
        };
        const anchor = document.querySelector('main > .output');
        anchor ? anchor.before(box) : document.querySelector('main')?.append(box);
      }
      box.hidden = false;
    }
    box.querySelector('h2').textContent = title;
    box.querySelector('pre').replaceChildren();
    const pre = box.querySelector('pre'),
      state = box.querySelector('.state'),
      auto = box.querySelector('input');
    return {
      append(text) {
        pre.append(text + '\n');
        if (pre.childNodes.length > 4000) pre.firstChild.remove();
        if (auto.checked) pre.scrollTop = pre.scrollHeight;
      },
      status(s, label) {
        state.textContent = label || statusText[s] || s;
        state.dataset.status = s;
      },
      stopWith(fn) {
        if (modal) modalStop = fn;
        else consoleStop = fn;
      }
    };
  }
  const stamp = (t) => '[' + new Date(t).toLocaleTimeString() + '] ';
  // follow streams a job (or synchronous request) console until it is done; modal: in the log modal.
  function follow(id, title, settled, modal = false) {
    const view = consoleBox(title, modal),
      source = new EventSource('/v1/fleet/logs/' + encodeURIComponent(id) + '/stream?since=0');
    let done = false,
      seen = 0;
    const stop = () => source.close();
    view.stopWith(stop);
    source.addEventListener('lines', (e) => {
      const page = JSON.parse(e.data);
      if (page.lines.length && page.lines[0].n > seen) view.append('… ข้าม ' + (page.lines[0].n - seen) + ' บรรทัดเก่า …');
      for (const l of page.lines) view.append(stamp(l.t) + l.text);
      seen = page.next;
      view.status(page.status);
      if (page.done) {
        done = true;
        stop();
      }
    });
    source.onerror = () => {
      if (!done) view.status('failed', 'การเชื่อมต่อ log หลุด');
      stop();
    };
    // A synchronous request that fails before its console opens never reports done.
    settled?.finally(() => setTimeout(() => !done && stop(), 1500));
  }
  // tail streams a Minecraft server's journal (last 200 lines, then live) in the log modal.
  function tail(host, server) {
    const view = consoleBox('Live log · ' + server + ' บน ' + host, true),
      source = new EventSource('/v1/fleet/tail?host=' + encodeURIComponent(host) + '&server=' + encodeURIComponent(server));
    view.stopWith(() => source.close());
    view.status('live');
    source.addEventListener('line', (e) => view.append(JSON.parse(e.data)));
    source.addEventListener('end', () => {
      view.status('ended');
      source.close();
    });
    source.onerror = () => {
      view.status('failed', 'อ่าน log ไม่ได้ (agent ออฟไลน์?)');
      source.close();
    };
  }
  // waitJob resolves with a job's result once the live stream reports it finished.
  function waitJob(id) {
    return new Promise((resolve, reject) => {
      const stop = live('jobs', (list) => {
        const j = list.find((x) => x.id === id);
        if (!j || ['queued', 'running'].includes(j.status)) return;
        stop();
        if (j.status !== 'succeeded') return reject(Error(j.error || j.status));
        api('/v1/fleet/jobs/' + encodeURIComponent(id)).then((full) => resolve(full.result), reject);
      });
    });
  }
  // Dropdown menus (<details class="menu">): one open at a time, closed by a pick, an outside
  // click or Esc. Inside a scrolling table the list is positioned on the viewport, so the table's
  // overflow never clips it; it opens upwards when there is no room below.
  function placeMenu(m) {
    const list = m.querySelector('[role=menu]');
    if (!list) return;
    if (!m.closest('.scroll')) {
      // In-flow menus stay absolute: just shift one back on screen when it would overflow.
      list.style.left = '';
      const b = list.getBoundingClientRect();
      if (b.right > innerWidth - 8) list.style.left = Math.max(8 - b.left, innerWidth - 8 - b.right) + 'px';
      return;
    }
    const r = m.querySelector('summary').getBoundingClientRect();
    // Fixed lists measure percentages against the viewport: size them from the button instead.
    list.style.position = 'fixed';
    list.style.minWidth = Math.max(r.width, 180) + 'px';
    list.style.left = list.style.top = '0px';
    const w = list.offsetWidth,
      h = list.offsetHeight;
    list.style.left = Math.max(8, Math.min(r.right - w, innerWidth - w - 8)) + 'px';
    list.style.top = (r.bottom + 6 + h > innerHeight && r.top - 6 - h > 0 ? r.top - 6 - h : r.bottom + 6) + 'px';
  }
  document.addEventListener(
    'toggle',
    (e) => {
      const m = e.target;
      if (!m.matches?.('details.menu')) return;
      // A closed list forgets its placement, so the next open is measured afresh.
      if (!m.open) return m.querySelector('[role=menu]')?.removeAttribute('style');
      for (const other of document.querySelectorAll('details.menu[open]')) if (other !== m) other.open = false;
      placeMenu(m);
    },
    true
  );
  document.addEventListener('click', (e) => {
    for (const m of document.querySelectorAll('details.menu[open]'))
      if (!m.contains(e.target) || e.target.closest('[role=menuitem]')) m.open = false;
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') for (const m of document.querySelectorAll('details.menu[open]')) m.open = false;
  });
  // A page scroll would leave a viewport-positioned list behind; close it instead.
  addEventListener('scroll', (e) => {
    if (e.target.closest?.('[role=menu]')) return;
    for (const m of document.querySelectorAll('.scroll details.menu[open]')) m.open = false;
  }, true);
  addEventListener('resize', () => {
    for (const m of document.querySelectorAll('.scroll details.menu[open]')) m.open = false;
  });
  // menu builds a row's action menu: items are {text, onclick, disabled, danger} (null skips one).
  function menu(label, items) {
    const d = document.createElement('details'),
      summary = document.createElement('summary'),
      list = document.createElement('div');
    d.className = 'menu';
    summary.textContent = label;
    list.setAttribute('role', 'menu');
    for (const it of items.filter(Boolean)) {
      const b = document.createElement('button');
      b.type = 'button';
      b.setAttribute('role', 'menuitem');
      b.textContent = it.text;
      b.disabled = !!it.disabled;
      if (it.danger) b.className = 'danger';
      b.onclick = run(it.onclick);
      list.append(b);
    }
    d.append(summary, list);
    return d;
  }
  // On narrow screens tables stack into cards; each cell shows its column name from the header.
  function labelCells(table) {
    const names = [...table.querySelectorAll('thead th')].map((th) => th.textContent.trim());
    for (const row of table.tBodies[0]?.rows || [])
      [...row.cells].forEach((td, i) => {
        if (names[i] && td.colSpan === 1) td.dataset.label = names[i];
      });
  }
  for (const table of document.querySelectorAll('.scroll > table')) {
    labelCells(table);
    if (table.tBodies[0]) new MutationObserver(() => labelCells(table)).observe(table.tBodies[0], { childList: true });
  }
  // Phone layout: the sidebar collapses behind a menu button.
  const navToggle = $('navToggle');
  if (navToggle) {
    const aside = navToggle.closest('aside');
    navToggle.onclick = () => {
      const open = aside.toggleAttribute('data-open');
      navToggle.setAttribute('aria-expanded', String(open));
    };
  }
  // Paper releases the bundled bridge supports (keep in step with bridgeRelease in internal/fleet/agent.go).
  const bridgeFits = (sv) => sv.platform === 'paper' && /^(1\.21(\.\d+)?|2[6-9](\.\d+){1,2})$/.test(sv.version);
  // Fleet jobs that run on the Panel itself (Cloudflare, storage) rather than on a VM.
  const panelJobs = ['dns', 'r2-list', 'r2-download', 'dns-bind', 'dns-unbind', 'tunnel-setup', 'tunnel-remove', 'panel-dns', 'storage-test'];
  // agentBehind notes a VM agent whose version differs from this Panel release (an agent is
  // stamped with the same version as the Panel image that installed it). Dev builds never warn.
  const agentBehind = (agentVersion) => {
    const panel = document.body.dataset.version || '';
    return /^\d/.test(panel) && agentVersion && agentVersion !== panel ? ' · ⚠ ไม่ตรงกับ Panel v' + panel + ': กด "ติดตั้ง Agent ใหม่ / อัปเดต"' : '';
  };
  // every runs fn now and then every ms while the tab is visible; a hidden tab skips the timer and
  // runs fn once on return. Failures back off (double, up to 8x). Returns a stop function.
  function every(fn, ms) {
    let timer,
      delay = ms,
      stopped = false;
    const tick = async () => {
      clearTimeout(timer);
      if (stopped || document.hidden) return;
      try {
        await fn();
        delay = ms;
      } catch {
        delay = Math.min(delay * 2, ms * 8);
      }
      if (!stopped) timer = setTimeout(tick, delay);
    };
    const wake = () => !document.hidden && tick();
    document.addEventListener('visibilitychange', wake);
    tick();
    return () => {
      stopped = true;
      clearTimeout(timer);
      document.removeEventListener('visibilitychange', wake);
    };
  }
  // Query-string state (page, filters), so a reload or a shared link shows the same view.
  const query = {
    get: (k) => new URLSearchParams(location.search).get(k) || '',
    set(values) {
      const q = new URLSearchParams(location.search);
      for (const [k, v] of Object.entries(values)) v === '' || v == null || (k.endsWith('page') && +v === 1) ? q.delete(k) : q.set(k, v);
      const s = q.toString();
      history.replaceState(null, '', location.pathname + (s ? '?' + s : '') + location.hash);
    }
  };
  // pager adds numbered pages under a list. load(page, upto) fetches one page ({total, page,
  // pages, upto?}) and renders it; upto, the snapshot answered with page 1, keeps later pages
  // stable while new rows arrive. go(1) without keep takes a fresh snapshot.
  function pager(after, load, param = 'page') {
    const nav = document.createElement('nav');
    nav.className = 'pager';
    nav.setAttribute('aria-label', 'เลือกหน้า');
    after.after(nav);
    let upto, current = Math.max(1, +query.get(param) || 1);
    const button = (label, target, attrs = {}) => {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = 'ghost';
      b.textContent = label;
      Object.assign(b, attrs);
      b.onclick = run(() => go(target, true));
      return b;
    };
    async function go(page = current, keep = false) {
      if (!keep || page === 1) upto = undefined;
      const data = await load(page, upto);
      if (page === 1 || upto === undefined) upto = data.upto;
      current = data.page;
      if (current > data.pages && data.total) return go(data.pages, true);
      query.set({ [param]: current });
      const parts = [];
      if (data.pages > 1) {
        parts.push(button('‹ ก่อนหน้า', current - 1, { disabled: current <= 1 }));
        const shown = [...new Set([1, current - 2, current - 1, current, current + 1, current + 2, data.pages])].filter((n) => n >= 1 && n <= data.pages).sort((a, b) => a - b);
        shown.forEach((n, i) => {
          if (i && n - shown[i - 1] > 1) parts.push(Object.assign(document.createElement('span'), { textContent: '…' }));
          const b = button(String(n), n);
          if (n === current) b.setAttribute('aria-current', 'page');
          parts.push(b);
        });
        parts.push(button('ถัดไป ›', current + 1, { disabled: current >= data.pages }));
      }
      parts.push(Object.assign(document.createElement('small'), { textContent: 'ทั้งหมด ' + data.total.toLocaleString() + ' รายการ' }));
      nav.replaceChildren(...parts);
      return data;
    }
    return { go, get page() { return current; } };
  }
  // pageOf pages an array already in the browser (lists bounded by the VM, e.g. plugins).
  function pageOf(all, page, limit = 50) {
    const pages = Math.max(1, Math.ceil(all.length / limit)),
      p = Math.min(Math.max(1, page), pages);
    return { items: all.slice((p - 1) * limit, p * limit), total: all.length, page: p, pages };
  }
  return { every, query, pager, pageOf, agentBehind, $, value, api, bind, run, show, message, ask, askText, restore, remember, live, follow, tail, menu, waitJob, statusText, bridgeFits, panelJobs };
})();
