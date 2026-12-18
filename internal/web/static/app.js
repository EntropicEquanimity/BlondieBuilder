// BlondieBuilder dashboard: live logs, polling, confirms, theme and the command palette. No dependencies.
(function () {
  'use strict';
  const $ = (s, el = document) => el.querySelector(s);
  let dict = {};
  try { dict = JSON.parse(document.getElementById('i18n-data').textContent) || {}; } catch (_) {}
  const tr = (s) => dict[s] || s;
  window.bbTr = tr;

  // ---- language menu ----
  document.getElementById('lang-menu')?.addEventListener('change', (e) => {
    location.href = '/lang?l=' + encodeURIComponent(e.target.value);
  });
  const $$ = (s, el = document) => Array.from(el.querySelectorAll(s));

  // ---- confirms on dangerous forms ----
  document.addEventListener('submit', (e) => {
    const sub = e.submitter;
    const msg = (sub && sub.dataset.confirm) || (e.target.dataset && e.target.dataset.confirm);
    if (msg && !confirm(msg)) { e.preventDefault(); return; }
    if (sub && sub.dataset.namePrompt) { // "Save as new template" asks for a name
      const name = prompt(sub.dataset.namePrompt, '');
      if (name === null) { e.preventDefault(); return; }
      const field = document.getElementById('template-name');
      if (field) field.value = name;
    }
  });

  // ---- theme ----
  $('#theme-toggle')?.addEventListener('click', () => {
    const root = document.documentElement;
    const dark = root.dataset.theme ? root.dataset.theme === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches;
    root.dataset.theme = dark ? 'light' : 'dark';
    try { localStorage.setItem('bb-theme', root.dataset.theme); } catch (_) {}
  });

  // ---- polling partials (sidebar, stages) ----
  function poll(el, ms) {
    const url = el.dataset.poll;
    const tick = async () => {
      if (document.hidden) return;
      try {
        const r = await fetch(url, { headers: { 'Accept': 'text/html' } });
        if (r.ok) el.innerHTML = await r.text();
      } catch (_) {}
    };
    return setInterval(tick, ms);
  }
  const sidebar = $('#sidebar-live');
  if (sidebar) poll(sidebar, 3000);
  const resLive = $('#resources-live');
  if (resLive) poll(resLive, 2000);
  const stages = $('#stages');
  if (stages && stages.dataset.active === 'true') poll(stages, 2000);

  // ---- job status: reload when the job finishes ----
  const job = $('#job');
  if (job && job.dataset.done !== 'true') {
    const t = setInterval(async () => {
      try {
        const r = await fetch(job.dataset.status);
        const s = await r.json();
        const d = $('#job-duration');
        if (d) d.textContent = s.duration;
        if (s.done) { clearInterval(t); setTimeout(() => location.reload(), 600); }
      } catch (_) {}
    }, 2000);
  }

  // ---- live log ----
  const log = $('#log');
  if (log) {
    let section = null, pending = '', firstError = null;
    const follow = $('#log-follow'), search = $('#log-search');
    const newSection = (title) => {
      const d = document.createElement('details');
      d.open = true;
      const s = document.createElement('summary');
      s.textContent = title;
      d.appendChild(s);
      log.appendChild(d);
      return d;
    };
    const classify = (line) => {
      if (/^\s*> /.test(line)) return 'cmd';
      if (/\b(error|exception|failed|fatal)\b|^ERROR|^FAILED|BUILD ERROR/i.test(line) && !/\b0 (errors|failed)\b/i.test(line)) return 'err';
      if (/\bwarning\b/i.test(line)) return 'warn';
      return '';
    };
    const addLine = (line) => {
      const m = /^===== (.+) =====$/.exec(line);
      if (m) { section = newSection(m[1]); return; }
      if (!section) section = newSection('Start');
      const div = document.createElement('div');
      div.className = 'ln ' + classify(line);
      div.textContent = line;
      if (!firstError && div.classList.contains('err')) firstError = div;
      if (search.value && line.toLowerCase().includes(search.value.toLowerCase())) div.classList.add('hit');
      section.appendChild(div);
    };
    const append = (text) => {
      pending += text;
      const parts = pending.split(/\r?\n/);
      pending = parts.pop();
      const atBottom = log.scrollTop + log.clientHeight >= log.scrollHeight - 40;
      parts.forEach(addLine);
      if (follow.checked && atBottom) log.scrollTop = log.scrollHeight;
    };
    const es = new EventSource(log.dataset.stream);
    es.addEventListener('chunk', (e) => append(JSON.parse(e.data)));
    es.addEventListener('truncated', (e) => {
      const n = document.createElement('div');
      n.className = 'notice';
      n.textContent = tr('The log is %d MB; showing the last 2 MB. Use Download for the whole log.').replace('%d', Math.round(JSON.parse(e.data) / 1048576));
      log.appendChild(n);
    });
    es.addEventListener('done', () => { if (pending) { addLine(pending); pending = ''; } es.close(); });
    es.onerror = () => es.close();
    follow.addEventListener('change', () => { if (follow.checked) log.scrollTop = log.scrollHeight; });
    $('#log-errors').addEventListener('change', (e) => log.classList.toggle('errors-only', e.target.checked));
    $('#log-first-error').addEventListener('click', () => {
      if (!firstError) return;
      follow.checked = false;
      const d = firstError.closest('details');
      if (d) d.open = true;
      firstError.scrollIntoView({ block: 'center' });
    });
    let st;
    search.addEventListener('input', () => {
      clearTimeout(st);
      st = setTimeout(() => {
        const q = search.value.toLowerCase();
        let first = null;
        $$('.ln', log).forEach((ln) => {
          const hit = q && ln.textContent.toLowerCase().includes(q);
          ln.classList.toggle('hit', !!hit);
          if (hit && !first) first = ln;
        });
        if (first) { follow.checked = false; first.closest('details').open = true; first.scrollIntoView({ block: 'center' }); }
      }, 200);
    });
  }

  // ---- command palette ----
  const pal = $('#palette'), input = $('#palette-input'), list = $('#palette-list');
  let projects = [];
  try { projects = JSON.parse($('#palette-data').textContent) || []; } catch (_) {}
  const post = (url, fields) => {
    const f = document.createElement('form');
    f.method = 'post'; f.action = url;
    Object.entries(fields || {}).forEach(([k, v]) => { const i = document.createElement('input'); i.type = 'hidden'; i.name = k; i.value = v; f.appendChild(i); });
    document.body.appendChild(f); f.submit();
  };
  const items = () => {
    const out = [];
    projects.forEach((p) => {
      out.push({ label: tr('Build') + ' ' + p.name, hint: tr('test and build'), run: () => post('/projects/' + p.id + '/build', { quick: '1' }) });
      out.push({ label: tr('Compile check') + ' ' + p.name, hint: tr('fast check'), run: () => post('/projects/' + p.id + '/build', { quick: '1', kind: 'compile' }) });
      out.push({ label: tr('Open') + ' ' + p.name, hint: tr('project'), run: () => (location.href = '/projects/' + p.id) });
      out.push({ label: tr('Configure') + ' ' + p.name, hint: tr('settings'), run: () => (location.href = '/projects/' + p.id + '/configure') });
    });
    [['Dashboard', '/'], ['New project', '/projects/new'], ['Credentials', '/credentials'], ['Activity', '/activity'], ['Settings', '/settings']]
      .forEach(([l, u]) => out.push({ label: tr(l), hint: tr('page'), run: () => (location.href = u) }));
    return out;
  };
  let shown = [], sel = 0;
  const draw = () => {
    const q = input.value.toLowerCase().split(/\s+/).filter(Boolean);
    shown = items().filter((it) => q.every((w) => it.label.toLowerCase().includes(w))).slice(0, 30);
    sel = Math.min(sel, Math.max(shown.length - 1, 0));
    list.innerHTML = '';
    shown.forEach((it, i) => {
      const li = document.createElement('li');
      if (i === sel) li.className = 'sel';
      li.innerHTML = '<span></span><span class="muted"></span>';
      li.firstChild.textContent = it.label;
      li.lastChild.textContent = it.hint;
      li.addEventListener('click', () => it.run());
      list.appendChild(li);
    });
  };
  const open = () => { pal.hidden = false; input.value = ''; sel = 0; draw(); input.focus(); };
  const close = () => { pal.hidden = true; };
  $('#palette-open')?.addEventListener('click', open);
  pal?.addEventListener('click', (e) => { if (e.target === pal) close(); });
  document.addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); pal.hidden ? open() : close(); return; }
    if (pal.hidden) return;
    if (e.key === 'Escape') close();
    else if (e.key === 'ArrowDown') { sel = Math.min(sel + 1, shown.length - 1); draw(); e.preventDefault(); }
    else if (e.key === 'ArrowUp') { sel = Math.max(sel - 1, 0); draw(); e.preventDefault(); }
    else if (e.key === 'Enter' && shown[sel]) shown[sel].run();
  });
  input?.addEventListener('input', () => { sel = 0; draw(); });
})();

// Credentials page: picking a category suggests its usual name and shows what it is for.
(function () {
  const kind = document.getElementById('cred-kind'), name = document.getElementById('cred-name');
  if (!kind || !name) return;
  let suggest = {};
  try { suggest = JSON.parse(document.getElementById('cred-suggest').textContent); } catch (_) {}
  let last = name.value;
  kind.addEventListener('change', () => {
    const opt = kind.selectedOptions[0];
    document.getElementById('cred-kind-help').textContent = opt.dataset.help || '';
    if (!name.value || name.value === last) { name.value = suggest[kind.value] || ''; last = name.value; }
  });
})();

// After Restart: wait for the new copy, then reload.
(function () {
  const el = document.getElementById('server-state');
  if (!el || el.dataset.restart !== 'true') return;
  let tries = 0;
  const check = async () => {
    tries++;
    try {
      const r = await fetch('/static/icon.png?t=' + Date.now(), { cache: 'no-store' });
      if (r.ok && tries > 2) { location.href = '/'; return; }
    } catch (_) {}
    if (tries < 90) setTimeout(check, 1000);
  };
  setTimeout(check, 1500);
})();
