/* ── Progress stack ──────────────────────── */
// A stack of independent floating progress "pills" in #prog-stack, one per
// operation. Two kinds:
//   'log' — a collapsible scrolling TermView, for operations with text
//           output (helper starts, overlay create/edit, script updates).
//   'bar' — a compact percentage bar, for "N of M" operations (delete,
//           move, upload).
let _progPillSeq = 0;

// _createPill builds a pill. Its close button is a Cancel button while the
// task runs (calls onCancel once, then disables) and becomes a plain
// dismiss action once the pill finishes; pass onCancel=null for a pill
// with nothing to cancel.
function _createPill(title, kind, onCancel) {
  const el = document.createElement('div');
  el.className = 'prog-pill ' + kind + '-type';
  el.id = 'prog-pill-' + (++_progPillSeq);
  el.innerHTML =
    '<div class="prog-pill-hdr">' +
      '<span class="prog-pill-status"></span>' +
      '<span class="prog-pill-title"></span>' +
      (kind === 'log' ? '<span class="prog-pill-chevron">' + iconSvg('expand_circle_down') + '</span>' : '') +
      '<button class="btn btn-ghost btn-sm btn-icon prog-pill-close" title="' + (onCancel ? 'Cancel' : 'Close') + '"><svg class="icon" aria-hidden="true"><use href="#i-close"></use></svg></button>' +
    '</div>' +
    (kind === 'bar'
      ? '<div class="prog-pill-bar-wrap"><div class="prog-pill-track"><div class="prog-pill-fill"></div></div><div class="prog-pill-label"></div></div>'
      : '<div class="prog-pill-log"></div>');
  gid('prog-stack').appendChild(el);

  el.querySelector('.prog-pill-title').textContent = title;
  el.querySelector('.prog-pill-status').innerHTML = iconSvg('progress_activity', 'spin');

  const closeBtn = el.querySelector('.prog-pill-close');
  closeBtn.disabled = !onCancel;
  closeBtn.onclick = () => {
    if (el.classList.contains('finished')) { el.remove(); return; }
    if (onCancel) { closeBtn.disabled = true; onCancel(); }
  };

  if (kind === 'log') _makeExpandable(el); // shows the log by default while actively running
  return el;
}

// _makeExpandable lets a click on the pill header toggle its .prog-pill-log.
// The pill starts expanded.
function _makeExpandable(el) {
  el.classList.add('expandable', 'expanded');
  el.querySelector('.prog-pill-hdr').addEventListener('click', e => {
    if (e.target.closest('.prog-pill-close')) return;
    const expanded = el.classList.toggle('expanded');
    el.querySelector('.prog-pill-chevron').innerHTML = iconSvg(expanded ? 'expand_circle_down' : 'expand_circle_up');
  });
}

// pillDetail adds an expandable text area under a bar pill, for details
// that do not fit its one-line label.
function pillDetail(el, text) {
  const log = document.createElement('div');
  log.className = 'prog-pill-log';
  el.appendChild(log);
  new TermView(log).write(text);
  const chevron = document.createElement('span');
  chevron.className = 'prog-pill-chevron';
  chevron.innerHTML = iconSvg('expand_circle_down');
  el.querySelector('.prog-pill-hdr').insertBefore(chevron, el.querySelector('.prog-pill-close'));
  _makeExpandable(el);
}

// _pillFinish sets a pill's terminal visual state. Successful pills
// auto-remove after a short delay; failures and cancellations stay until
// dismissed.
function _pillFinish(el, ok) {
  el.classList.add('finished');
  el.querySelector('.prog-pill-status').innerHTML = ok ? iconSvg('check') : iconSvg('close', 'icon-danger');
  const closeBtn = el.querySelector('.prog-pill-close');
  closeBtn.disabled = false;
  closeBtn.title = 'Close';
  if (ok) setTimeout(() => el.remove(), 2500);
}

// cancelTask POSTs /api/tasks/{id}/cancel.
function cancelTask(taskId) {
  fetch('api/tasks/' + encodeURIComponent(taskId) + '/cancel', { method: 'POST' }); //nolint
}

// openLogProgress opens a 'log' pill driven by a server task's SSE stream
// (GET /api/tasks/{id}/stream, {"t":"out"|"done"} events).
function openLogProgress(title, taskId, onDone) {
  const el = _createPill(title, 'log', () => cancelTask(taskId));
  const tv = new TermView(el.querySelector('.prog-pill-log'));

  const es = new EventSource('api/tasks/' + encodeURIComponent(taskId) + '/stream');
  es.onmessage = e => {
    try {
      const msg = JSON.parse(e.data);
      if (msg.t === 'out') {
        tv.write(msg.d);
      } else if (msg.t === 'done') {
        tv.done(msg.cancelled ? true : msg.ok, msg.cancelled ? 'Cancelled' : msg.err);
        _pillFinish(el, msg.ok);
        es.close();
        if (onDone) onDone(msg);
      }
    } catch {}
  };
  es.onerror = () => {
    tv.done(false, 'Connection lost');
    _pillFinish(el, false);
    es.close();
    if (onDone) onDone({ ok: false, err: 'Connection lost' });
  };
  return el;
}

// openStreamLogProgress opens a 'log' pill the caller feeds directly.
// Returns {write(chunk), done(ok, errMsg)}.
function openStreamLogProgress(title) {
  const el = _createPill(title, 'log', null);
  const tv = new TermView(el.querySelector('.prog-pill-log'));
  let finished = false;
  return {
    write(chunk) {
      if (!finished) tv.write(chunk);
    },
    done(ok, errMsg) {
      if (finished) return;
      finished = true;
      tv.done(ok, errMsg);
      _pillFinish(el, ok);
    },
  };
}

// followTask follows a server task's SSE stream ({"t":"progress"|"done"}
// events), calls onProgress(current,total) per progress event, and resolves
// with the done message. A dropped connection resolves {ok:false}.
function followTask(taskId, onProgress) {
  return new Promise(resolve => {
    const es = new EventSource('api/tasks/' + encodeURIComponent(taskId) + '/stream');
    es.onmessage = e => {
      try {
        const msg = JSON.parse(e.data);
        if (msg.t === 'progress') onProgress(msg.current, msg.total);
        else if (msg.t === 'done') { es.close(); resolve(msg); }
      } catch {}
    };
    es.onerror = () => { es.close(); resolve({ ok: false, err: 'Connection lost' }); };
  });
}

// openBarProgress opens a 'bar' pill. With taskId it follows the task's
// SSE stream ({"t":"progress"|"done"} events) and its close button cancels
// the task; without taskId the caller drives it via the returned
// .update(current,total) / .done(ok,errMsg), and may pass opts.onCancel.
// opts.formatLabel(current,total) customizes the label text (default
// "current / total"). Returns {update, done, el}.
function openBarProgress(title, taskId, onDone, opts) {
  opts = opts || {};
  const formatLabel = opts.formatLabel || ((cur, tot) => cur + ' / ' + tot);
  const el = _createPill(title, 'bar', taskId ? () => cancelTask(taskId) : (opts.onCancel || null));
  const fill  = el.querySelector('.prog-pill-fill');
  const label = el.querySelector('.prog-pill-label');
  label.textContent = 'Starting…';

  function update(current, total) {
    const pct = total > 0 ? Math.min(100, Math.round((current / total) * 100)) : 0;
    fill.style.width = pct + '%';
    label.textContent = formatLabel(current, total) + ' (' + pct + '%)';
  }
  function done(ok, errMsg, cancelled) {
    if (ok) fill.style.width = '100%';
    label.textContent = ok ? 'Done' : (cancelled ? 'Cancelled' : (errMsg || 'Failed'));
    _pillFinish(el, ok);
  }

  if (taskId) {
    followTask(taskId, update).then(msg => {
      done(msg.ok, msg.err, msg.cancelled);
      if (onDone) onDone(msg);
    });
  }

  return { update, done, el };
}

// showProgressNote opens an informational pill that closes itself after a
// few seconds, for a result that is neither success nor failure.
function showProgressNote(title, msg) {
  const el = _createPill(title, 'log');
  new TermView(el.querySelector('.prog-pill-log')).write(msg);
  el.classList.add('finished');
  el.querySelector('.prog-pill-status').innerHTML = iconSvg('info');
  const closeBtn = el.querySelector('.prog-pill-close');
  closeBtn.disabled = false;
  closeBtn.title = 'Close';
  setTimeout(() => el.remove(), 6000);
}

// showProgressError opens an already-failed 'log' pill, for errors that
// happen before a server-side task exists.
function showProgressError(title, msg) {
  const el = _createPill(title, 'log');
  const tv = new TermView(el.querySelector('.prog-pill-log'));
  tv.done(false, msg);
  _pillFinish(el, false);
}

/* ── TermView — terminal renderer ────────── */
class TermView {
  constructor(el) {
    const pre = document.createElement('pre');
    pre.className = 'tv-pre';
    el.appendChild(pre);
    this._pre = pre;
    this._lines = [''];
  }
  write(chunk) {
    // strip ANSI escape codes
    chunk = chunk.replace(/\x1b\[[0-9;]*[a-zA-Z]/g, '');
    for (const ch of chunk) {
      if      (ch === '\r') this._lines[this._lines.length - 1] = '';
      else if (ch === '\n') this._lines.push('');
      else                  this._lines[this._lines.length - 1] += ch;
    }
    this._pre.textContent = this._lines.join('\n');
    this._pre.parentElement.scrollTop = this._pre.parentElement.scrollHeight;
  }
  done(ok, errMsg) {
    if (!ok && errMsg) {
      const div = document.createElement('div');
      div.className = 'tv-err';
      div.textContent = 'ERROR: ' + errMsg;
      this._pre.parentElement.appendChild(div);
    }
  }
}

/* ── Helpers / Start section ─────────────── */
let _helperSavedConfig = {}; // saved config for the currently selected helper
let _helperSavedNums = {};   // its mem and time as numbers: {mem_mb, time_secs}
let _gpuOptions = [];        // available GPU types from scheduler, each once
let _gpuInfo = null;         // /api/gpu-options: {default_partition, gpus: [{type, partition}]}
let _gpuOptionsLoaded = false;
let _gpuOptionsLoading = null;
let _partitionOptionsLoaded = false;
let _partitionOptions = [];
let _helpersLoaded = false;
let _helpersLoading = null;

let _gpuFailed = false;  // the last load of the GPU list failed
let _gpuRetries = 0;     // loads the field itself asked for after a failure

async function loadGpuOptions(force) {
  if (!force && (_gpuOptionsLoaded || _gpuOptionsLoading)) return _gpuOptionsLoading;
  _gpuOptionsLoading = (async () => {
    try {
      const info = await fetch('api/gpu-options').then(r => { if (!r.ok) throw new Error(r.status); return r.json(); });
      if (info && Array.isArray(info.gpus)) {
        _gpuInfo = info;
        _gpuOptions = [...new Set(info.gpus.map(g => g.type))];
        _refreshGpuSuggestions();
        _refreshGpuSuggestions('hcfg-gpu', 'hcfg-partition');
      }
      _gpuOptionsLoaded = true;
      _gpuFailed = false;
      _gpuRetries = 0;
    } catch { _gpuFailed = true; }
  })();
  try {
    await _gpuOptionsLoading;
  } finally {
    _gpuOptionsLoading = null;
  }
}

// retryGpuOptions runs when a GPU field, on the Start form or in the saved defaults, gets focus. After a failed load it asks again, at most
// 3 times until the Start page is opened or refreshed. A list that arrives while the field has focus opens.
async function retryGpuOptions(e) {
  if (!_gpuFailed || _gpuOptionsLoading || _gpuRetries >= 3) return;
  _gpuRetries++;
  await loadGpuOptions(true);
  const input = e.target;
  if (!_gpuFailed && input && document.activeElement === input) input.dispatchEvent(new Event('focus'));
}

// gpuSuggestions orders the GPU entries for partition, the one a job will go to ('' when none is named).
//   - With no default partition, each type is listed once, as a plain name.
//   - Else the entries of the job's partition come first. The others are dimmed when that partition has GPUs
//     of its own, and picking one fills the field whose id is field.
function gpuSuggestions(info, partition, field) {
  const gpus = (info && info.gpus) || [];
  if (!info || !info.default_partition) return [...new Set(gpus.map(g => g.type))];
  const target = partition || info.default_partition;
  const own  = gpus.filter(g => g.partition === target);
  const rest = gpus.filter(g => g.partition !== target);
  return own.concat(rest).map(g => ({
    value: g.type,
    hint:  g.partition,
    dim:   own.length > 0 && g.partition !== target,
    set:   g.partition !== target ? { id: field, value: g.partition } : null,
  }));
}

// _refreshGpuSuggestions rebuilds the GPU list of gpuId for the partition in partitionId: the one typed, else its placeholder.
function _refreshGpuSuggestions(gpuId = 'cfg-gpu', partitionId = 'cfg-partition') {
  if (!_gpuInfo) return;
  const p = gid(partitionId);
  initCombobox(gpuId, gpuSuggestions(_gpuInfo, p ? (p.value.trim() || p.placeholder) : '', partitionId), true, null);
}

let _partitionOptionsLoading = null;
let _partitionFailed = false;  // the last load of the partition list failed
let _partitionRetries = 0;     // loads the field itself asked for after a failure

async function loadPartitionOptions(force) {
  if (_partitionOptionsLoading) return _partitionOptionsLoading;
  if (!force && _partitionOptionsLoaded) return;
  _partitionOptionsLoading = (async () => {
    try {
      const opts = await fetch('api/partitions').then(r => { if (!r.ok) throw new Error(r.status); return r.json(); });
      if (Array.isArray(opts) && opts.length) {
        _partitionOptions = opts;
        initCombobox('cfg-partition', opts, true, null);
        initCombobox('hcfg-partition', opts, true, null);
      }
      _partitionOptionsLoaded = true;
      _partitionFailed = false;
      _partitionRetries = 0;
    } catch { _partitionFailed = true; }
  })();
  try {
    await _partitionOptionsLoading;
  } finally {
    _partitionOptionsLoading = null;
  }
}

// retryPartitionOptions runs when a partition field, on the Start form or in the saved defaults, gets focus. After a failed load it asks again, at most
// 3 times until the Start page is opened or refreshed. A list that arrives while the field has focus opens.
async function retryPartitionOptions(e) {
  if (!_partitionFailed || _partitionOptionsLoading || _partitionRetries >= 3) return;
  _partitionRetries++;
  await loadPartitionOptions(true);
  const input = e.target;
  if (!_partitionFailed && input && document.activeElement === input) input.dispatchEvent(new Event('focus'));
}

async function loadHelpers(force) {
  loadHelperBookmarks();
  if (!force && _helpersLoading) {
    await _helpersLoading;
    return;
  }
  if (!force && _helpersLoaded) {
    renderHelperList(gid('h-search')?.value);
    _applyStartLock();
    _partitionRetries = 0;
    _gpuRetries = 0;
    loadGpuOptions();
    loadPartitionOptions();
    if (_formOpen || _opRunning) return;
    if (_startBusy && _startRunHelperName) {
      _setStartBusy(true, iconSvg('play_arrow') + ' Starting…');
      return;
    }
    if (_applyPendingStartSelection(true)) return;
    _restoreSelection();
    return;
  }

  _helpersLoading = (async () => {
    try {
      const r = await fetch('api/helpers/installed' + (force ? '?refresh=1' : ''));
      allHelpers = (await r.json()) || [];
      _helpersLoaded = true;
    } catch { allHelpers = []; }
  })();
  try {
    await _helpersLoading;
  } finally {
    _helpersLoading = null;
  }
  if (_startBusy && _startRunHelperName) {
    const h = allHelpers.find(h => h.name === _startRunHelperName);
    if (h) selectedHelper = h;
  }
  renderHelperList(gid('h-search')?.value);
  _applyStartLock();
  _partitionRetries = 0;
  _gpuRetries = 0;
  loadGpuOptions(force);
  loadPartitionOptions(force);
  if (_formOpen || _opRunning) return;
  if (_startBusy && _startRunHelperName) {
    _setStartBusy(true, iconSvg('play_arrow') + ' Starting…');
    return;
  }
  if (_applyPendingStartSelection(true)) return;
  _restoreSelection();
}

async function refreshStartHelpers() {
  const btn = gid('start-refresh-btn');
  const old = btn && btn.innerHTML;
  if (btn) {
    btn.disabled = true;
    btn.innerHTML = iconSvg('refresh', 'spin') + ' Refreshing';
  }
  try {
    _helpersLoaded = false;
    await loadHelpers(true);
    _projectKey = '';
    renderModuleChips();
    checkProjectReuse();
  } finally {
    if (btn) {
      btn.disabled = false;
      btn.innerHTML = old;
    }
  }
}

/* ── Selection persistence ───────────────── */
const _selKey = 'cnt_start_selection';
let _pendingStartSelection = null;
function _saveSelection() {
  if (!selectedHelper) return;
  const params = {};
  _helperParamKeys.forEach(key => {
    const el = gid('hparam-' + key);
    if (el && el.value) params[key] = el.value;
  });
  localStorage.setItem(_selKey, JSON.stringify({ name: selectedHelper.name, params }));
}
function _restoreSelection() {
  try {
    const saved = JSON.parse(localStorage.getItem(_selKey) || 'null');
    if (!saved || !saved.name) return;
    if (!allHelpers.find(h => h.name === saved.name)) return;
    selectHelper(saved.name, Object.keys(saved.params || {}).length ? { params: saved.params } : undefined);
  } catch { /* ignore */ }
}

function queueStartSelection(name, overrides) {
  _pendingStartSelection = { name, overrides };
  localStorage.setItem(_selKey, JSON.stringify({ name, params: (overrides && overrides.params) || {} }));
  _applyPendingStartSelection(false);
}

function _applyPendingStartSelection(clear) {
  const pending = _pendingStartSelection;
  if (!pending || !allHelpers.find(h => h.name === pending.name)) return false;
  selectHelper(pending.name, pending.overrides);
  if (clear) _pendingStartSelection = null;
  return true;
}

/* ── Apply saved-config as placeholders ───── */
// A parameter's menu is its values=, a closed list.
function _computeParams(params) {
  return (params || []).map(p => ({ p, opts: p.values || [], isOpen: false }));
}

function _rdPh(rd) {
  return {
    cpu:       rd.cpu       ? String(rd.cpu) : '',
    mem:       fieldGiB(rd.mem_mb),
    time:      fieldHours(rd.walltime_secs),
    gpu:       rd.gpu       || '',
    account:   rd.account   || '',
    partition: rd.partition || '',
  };
}

function _paramPlaceholder(param) {
  if (!param) return '';
  if (param.default) return param.default;
  return param.optional ? '(optional)' : '';
}

function _applyConfigPlaceholders() {
  const cfg = _helperSavedConfig;
  const ph  = _rdPh((selectedHelper && selectedHelper.resource_defaults) || {});
  gid('cfg-cpu').placeholder       = cfg.cpu       || ph.cpu;
  gid('cfg-mem').placeholder       = fieldGiB(_helperSavedNums.mem_mb)       || ph.mem;
  gid('cfg-wall').placeholder      = fieldHours(_helperSavedNums.time_secs) || ph.time;
  gid('cfg-gpu').placeholder       = cfg.gpu       || ph.gpu;
  gid('cfg-account').placeholder   = cfg.account   || ph.account;
  gid('cfg-partition').placeholder = cfg.partition || ph.partition;
  _refreshGpuSuggestions();
  _applyParamPlaceholders();
  renderModuleChips();
}

/* ── Saved-config gear button ────────────── */
function _renderHelperConfigWrap() {
  const wrap = gid('helper-config-wrap');
  if (!wrap) return;
  if (!selectedHelper) { wrap.innerHTML = ''; return; }
  wrap.innerHTML =
    '<button class="btn btn-ghost btn-sm" onclick="openHelperConfigModal()">' +
    iconSvg('settings') + ' Defaults</button>';
}

function openHelperConfigModal() {
  if (!selectedHelper) return;
  gid('hcfg-title').textContent = 'Saved Defaults — ' + selectedHelper.name;
  const body   = gid('hcfg-body');
  const rd     = selectedHelper.resource_defaults || {};
  const params = selectedHelper.params || [];

  const rph = _rdPh(rd);
  const resRows = [
    { key: 'cpu',       label: 'CPUs',          ph: rph.cpu },
    { key: 'mem',       label: 'Memory (GiB)',     ph: rph.mem  },
    { key: 'time',      label: 'Walltime (hours)', ph: rph.time },
    { key: 'gpu',       label: 'GPU (optional)', ph: rph.gpu },
    { key: 'account',   label: 'Account',       ph: rph.account },
    { key: 'partition', label: 'Partition',     ph: rph.partition },
  ];

  const paramComputed = _computeParams(params);

  let html = '<div class="param-grid">';

  // A saved mem or time is shown as a plain number, as on the start form.
  const savedField = { mem: fieldGiB(_helperSavedNums.mem_mb), time: fieldHours(_helperSavedNums.time_secs) };
  resRows.forEach(({ key, label, ph }) => {
    const saved = key in savedField ? savedField[key] : (_helperSavedConfig[key] || '');
    const useCombo = key === 'gpu' || key === 'partition';
    html += '<span class="param-name">' + escHtml(label) + '</span>' +
      '<div class="param-cell">' +
        (useCombo
          ? '<div class="combo-wrap" id="combo-hcfg-' + key + '">' +
              '<input class="field-input combo-input" id="hcfg-' + key + '" autocomplete="off"' +
              ' value="' + escHtml(saved) + '" data-value="' + escHtml(saved) + '"' +
              ' placeholder="' + escHtml(ph) + '">' +
              '<div class="combo-list" id="combo-list-hcfg-' + key + '"></div>' +
            '</div>'
          : '<input class="field-input" id="hcfg-' + key + '" value="' + escHtml(saved) +
              '" placeholder="' + escHtml(ph) + '">') +
      '</div>';
  });

  if (_helperSlots.length) {
    html += '<div class="f-divider" style="grid-column:1/-1;margin:10px 0 2px">Slots</div>';
  }
  _helperSlots.forEach(s => {
    const key   = 'slot.' + s.name;
    const saved = _helperSavedConfig[key] || '';
    const ph    = s.default || (s.optional ? '(none)' : '');
    html += '<span class="param-name">' + escHtml(s.name) + '</span>' +
      '<div class="param-cell">' +
        '<div class="combo-wrap" id="combo-hcfg-' + escHtml(key) + '">' +
          '<input class="field-input combo-input" id="hcfg-' + escHtml(key) + '" autocomplete="off"' +
          ' value="' + escHtml(saved) + '" data-value="' + escHtml(saved) + '"' +
          ' placeholder="' + escHtml(ph) + '">' +
          '<div class="combo-list" id="combo-list-hcfg-' + escHtml(key) + '"></div>' +
        '</div>' +
        (s.description ? '<span class="param-desc">' + escHtml(s.description) + '</span>' : '') +
      '</div>';
  });

  if (params.length) {
    html += '<div class="f-divider" style="grid-column:1/-1;margin:10px 0 2px">Helper params</div>';
  }

  paramComputed.forEach(({ p, opts }) => {
    const saved = _helperSavedConfig['param.' + p.name] || '';
    const ph    = _paramPlaceholder(p);
    html += '<span class="param-name">' + escHtml(p.name) + '</span>' +
      '<div class="param-cell">' +
        (opts.length
          ? '<div class="combo-wrap" id="combo-hcfg-' + escHtml(p.name) + '">' +
              '<input class="field-input combo-input" id="hcfg-' + escHtml(p.name) + '" autocomplete="off"' +
              ' value="' + escHtml(saved) + '" data-value="' + escHtml(saved) + '"' +
              ' placeholder="' + escHtml(ph) + '">' +
              '<div class="combo-list" id="combo-list-hcfg-' + escHtml(p.name) + '"></div>' +
            '</div>'
          : '<input class="field-input" id="hcfg-' + escHtml(p.name) + '" value="' + escHtml(saved) +
              '" placeholder="' + escHtml(ph) + '">') +
        (p.description ? '<span class="param-desc">' + escHtml(p.description) + '</span>' : '') +
      '</div>';
  });

  html += '</div>';
  body.innerHTML = html;

  initCombobox('hcfg-partition', _partitionOptions, true, null);
  gid('hcfg-partition').addEventListener('focus', retryPartitionOptions);
  // A saved GPU is used on every start, so it is suggested where it can run, as on the start form.
  initCombobox('hcfg-gpu', [], true, null);
  gid('hcfg-gpu').addEventListener('focus', retryGpuOptions);
  const refresh = () => _refreshGpuSuggestions('hcfg-gpu', 'hcfg-partition');
  refresh();
  ['input', 'change'].forEach(ev => gid('hcfg-partition').addEventListener(ev, refresh));
  _helperSlots.forEach(s => initCombobox('hcfg-slot.' + s.name, s.options || [], !s.strict, null));
  paramComputed.forEach(({ p, opts, isOpen }) => {
    if (opts.length) initCombobox('hcfg-' + p.name, opts, isOpen, null);
  });

  gid('hcfg-modal').classList.add('open');
}

async function saveHelperConfigModal() {
  if (!selectedHelper) return;
  const data = {};
  ['cpu', 'mem', 'time', 'gpu', 'account', 'partition'].forEach(k => {
    const el = gid('hcfg-' + k);
    if (el) data[k] = el.value.trim();
  });
  _helperSlots.forEach(s => {
    const key = 'slot.' + s.name;
    const el  = gid('hcfg-' + key);
    if (el) data[key] = (el.dataset.value !== undefined ? el.dataset.value : el.value).trim();
  });
  (selectedHelper.params || []).forEach(p => {
    const el = gid('hcfg-' + p.name);
    if (!el) return;
    data['param.' + p.name] = (el.dataset.value !== undefined ? el.dataset.value : el.value).trim();
  });
  try {
    const r = await fetch('api/helpers/' + encodeURIComponent(selectedHelper.name) + '/config?distro=' + encodeURIComponent(_slotsDistro), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data),
    });
    if (!r.ok) { showProgressError('Saving defaults', await refusal(r)); return; }
    const reply = await r.json();
    _helperSavedConfig = reply.values || {};
    _helperSavedNums   = reply;
    _applyConfigPlaceholders();
    _applySlotPlaceholders();
    closeModal('hcfg-modal');
  } catch (e) {
    showProgressError('Saving defaults', errText(e));
  }
}

function resetStartForm(helper) {
  const h = helper || selectedHelper;

  selectedModules          = [];
  selectedExternalOverlays = [];
  renderModuleChips();

  // Clear typed values; placeholders already reflect the defaults.
  gid('cfg-cpu').value       = '';
  gid('cfg-mem').value       = '';
  gid('cfg-wall').value      = '';
  gid('cfg-gpu').value       = '';
  gid('cfg-account').value   = '';
  gid('cfg-partition').value = '';
  _refreshGpuSuggestions();
  gid('cfg-no-project').checked = false;
  _setCwd('');
  gid('cfg-cwd').dispatchEvent(new Event('change'));
  _setVal('cfg-overlay', '');
  gid('cfg-overlay').dispatchEvent(new Event('input'));
  gid('cfg-no-submit').checked = false;
  _envPlan = null;
  _installOptional.clear();
  renderStartPlan();

  _setSlots({});
  _helperParamKeys.forEach(key => {
    const input = gid('hparam-' + key);
    if (!input) return;
    input.value = '';
    if (input.dataset.value !== undefined) input.dataset.value = '';
    input.classList.remove('combo-invalid');
  });
  _markRequiredParams();

  closeOverlayVars();
  gid('ov-create-form').classList.remove('visible');
  gid('ov-name').value = '';
  gid('ov-size').value = '';
  gid('ov-pkgs').value = '';
  gid('ov-create-btn').disabled = true;

  _ovTokenKeys.forEach(key => {
    const input = gid('ovtok-' + key);
    if (!input) return;
    input.value = '';
    input.dataset.value = '';
    input.classList.remove('combo-invalid');
  });
  updateOvPreview();
}

/* ── Helper bookmark state (server-persisted, not localStorage) ── */
let helperBookmarks       = new Set();
let _helperBookmarksLoaded = false;

async function loadHelperBookmarks() {
  if (_helperBookmarksLoaded) return;
  _helperBookmarksLoaded = true;
  try {
    const list = (await (await fetch('api/helpers/bookmarks')).json()) || [];
    helperBookmarks = new Set(list);
  } catch { helperBookmarks = new Set(); }
  renderHelperList(gid('h-search')?.value);
}

async function toggleHelperBookmark(name, e) {
  e.stopPropagation();
  const isBookmarked = helperBookmarks.has(name);
  try {
    const r = isBookmarked
      ? await fetch('api/helpers/bookmarks?name=' + encodeURIComponent(name), { method: 'DELETE' })
      : await fetch('api/helpers/bookmarks', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ name })
        });
    if (!r.ok) { showProgressError('Update bookmark', await refusal(r)); return; }
    helperBookmarks = new Set((await r.json()) || []);
  } catch (err) {
    showProgressError('Update bookmark', errText(err));
    return;
  }
  renderHelperList(gid('h-search')?.value);
}

function renderHelperList(filter) {
  const list      = gid('helper-list');
  const terms     = searchTerms(filter);
  const q         = terms.length;
  const bookmarked = helperBookmarks;
  let helpers  = q
    ? allHelpers.filter(h =>
        matchesAllTerms(h.name + ' ' + (h.description || ''), terms))
    : allHelpers;
  // Bookmarked items float to the top
  helpers = [
    ...helpers.filter(h => bookmarked.has(h.name)),
    ...helpers.filter(h => !bookmarked.has(h.name)),
  ];
  if (!helpers.length) {
    list.innerHTML = q
      ? '<div class="modal-empty">No matches.</div>'
      : '<div class="modal-empty">No helpers installed. <button class="btn btn-sm" onclick="openHelperManager()">Add helpers</button></div>';
    return;
  }
  list.innerHTML = helpers.map(h => {
    const isBookmarked = bookmarked.has(h.name);
    return '<div class="h-item" data-name="' + escHtml(h.name) + '" onclick="selectHelper(' + jsArg(h.name) + ')">' +
      '<div class="h-item-content">' +
        '<div class="h-item-name">' + escHtml(h.name) + '</div>' +
        '<div class="h-item-desc">'  + escHtml(h.description || '') + '</div>' +
      '</div>' +
      '<button class="btn btn-icon btn-ghost h-item-star' + (isBookmarked ? ' starred' : '') + '" onclick="toggleHelperBookmark(' + jsArg(h.name) + ',event)" title="' + (isBookmarked ? 'Remove bookmark' : 'Bookmark') + '">' +
        iconSvg('star', null, isBookmarked) +
      '</button>' +
    '</div>';
  }).join('');
  // Restore active state for currently selected helper
  if (selectedHelper) {
    document.querySelectorAll('.h-item').forEach(e =>
      e.classList.toggle('active', e.dataset.name === selectedHelper.name));
  }
}

function selectHelper(name, overrides) {
  if ((_formOpen || _opRunning) && selectedHelper && selectedHelper.name !== name) return;
  selectedHelper = allHelpers.find(h => h.name === name);
  if (!selectedHelper) return;
  setHash('#start/' + encodeURIComponent(name), false);
  if (!overrides) localStorage.setItem(_selKey, JSON.stringify({ name, params: {} }));
  selectedModules          = overrides?.modules   ?? [];
  selectedExternalOverlays = overrides?.externals ?? [];
  _helperParamKeys = [];
  renderModuleChips();
  _setReuseCombos([]);
  if (!overrides) checkProjectReuse();

  document.querySelectorAll('.h-item').forEach(e =>
    e.classList.toggle('active', e.dataset.name === name));
  gid('config-placeholder').style.display = 'none';
  gid('config-panel').classList.add('visible');
  gid('start-btn').innerHTML = _startBtnHtml();
  _applyStartDisabled();
  gid('start-term').classList.remove('visible');
  gid('start-term').innerHTML = '';
  if (_startBusy) _setStartBusy(true, iconSvg('play_arrow') + ' Starting…');
  if (!overrides) {
    ['cfg-cpu', 'cfg-mem', 'cfg-wall', 'cfg-gpu', 'cfg-account', 'cfg-partition'].forEach(id => {
      const el = gid(id);
      if (!el) return;
      el.value = '';
      if (el.dataset.value !== undefined) el.dataset.value = '';
    });
  }

  _recordedSlots = overrides?.slots || null;
  _slotsLoad = renderHelperSlots();

  // Helper-specific params
  const params    = selectedHelper.params || [];
  _helperParamKeys = params.map(p => p.name);
  const paramWrap  = gid('helper-params-wrap');
  if (params.length) {
    const computed = _computeParams(params);
    paramWrap.innerHTML =
      '<div class="f-divider">Helper params</div>' +
      '<div class="param-grid">' +
      computed.map(({ p, opts }) => {
        const ph      = _paramPlaceholder(p);
        const input  = opts.length
          ? makeComboboxHtml('hparam-' + p.name, '', ph)
          : '<input class="field-input" id="hparam-' + escHtml(p.name) + '"' +
              ' placeholder="' + escHtml(ph) + '">';
        return '<span class="param-name">' + escHtml(p.name) + '</span>' +
          '<div class="param-cell">' +
            input +
            (p.description ? '<span class="param-desc">' + escHtml(p.description) + '</span>' : '') +
          '</div>';
      }).join('') +
      '</div>';
    // Wire comboboxes after HTML is in the DOM
    computed.forEach(({ p, opts, isOpen }) => {
      if (opts.length) initCombobox('hparam-' + p.name, opts, isOpen, () => { renderModuleChips(); _markRequiredParams(); });
      const isRequired = !p.optional && !p.default;
      const el = gid('hparam-' + p.name);
      if (!el) return;
      el.addEventListener('input', () => { renderModuleChips(); _saveSelection(); _markRequiredParams(); });
      if (isRequired) el.dataset.required = '1';
      // Plain inputs need their own blur listener; combobox inputs use initCombobox's
      if (!opts.length) {
        el.addEventListener('blur', () =>
          el.classList.toggle('combo-invalid', !!el.dataset.required && !el.value.trim()));
      }
    });
    // Restore param values when rerunning
    if (overrides && overrides.params) {
      Object.entries(overrides.params).forEach(([k, v]) => {
        const el = gid('hparam-' + k);
        if (el) { el.value = v; el.dataset.value = v; }
      });
    }
    _markRequiredParams();
  } else {
    paramWrap.innerHTML = '';
  }

  // Load resource defaults from script headers (#NCPU:/#MEM:/#TIME:)
  fetch('api/helpers/' + encodeURIComponent(name) + '/resources')
    .then(r => r.json())
    .then(d => {
      if (!selectedHelper || selectedHelper.name !== name) return;
      selectedHelper.resource_defaults = d || {};
      if (overrides) {
        _setVal('cfg-cpu',   overrides.cpu   != null ? overrides.cpu   : (d.cpu   || ''));
        _setVal('cfg-mem',   overrides.mem   || fieldGiB(d.mem_mb));
        _setVal('cfg-wall',  overrides.wall  || fieldHours(d.walltime_secs));
        _setVal('cfg-gpu',   overrides.gpu   != null ? overrides.gpu   : (d.gpu      || ''));
        _setVal('cfg-account',   overrides.account   || '');
        _setVal('cfg-partition', overrides.partition || '');
        _refreshGpuSuggestions();
      } else {
        // Script defaults loaded — re-apply placeholders (saved config may already be set).
        _applyConfigPlaceholders();
      }
    }).catch(() => {});

  // Load saved config; apply resource + param values and render the gear button.
  _helperSavedConfig = {};
  _helperSavedNums = {};
  _renderHelperConfigWrap();
  fetch('api/helpers/' + encodeURIComponent(name) + '/config')
    .then(r => r.json())
    .then(cfg => {
      if (!selectedHelper || selectedHelper.name !== name) return;
      _helperSavedConfig = (cfg && cfg.values) || {};
      _helperSavedNums   = cfg || {};
      if (!overrides) {
        _applyConfigPlaceholders();
      }
      // A rerun fills values; the placeholders behind them still show the saved config.
      _applySlotPlaceholders();
      _applyParamPlaceholders();
      _renderHelperConfigWrap();
    }).catch(() => {});

  // A planned change was made for the helper shown before. A planned overlay does not exist, so its path goes too.
  if (_envPlan?.create) gid('cfg-overlay').value = '';
  _envPlan = null;
  _installOptional.clear();
  renderStartPlan();

  // Reset create form
  closeOverlayVars();
  gid('ov-create-form').classList.remove('visible');
  gid('ov-name').value = '';
  gid('ov-create-btn').disabled = true;
  renderOverlayCreateForm();

  // When rerunning, apply saved cwd/overlay directly and skip auto-resolution.
  // The folder sends no change event, which would replace the run's overlay.
  if (overrides) {
    gid('cfg-no-project').checked = !!overrides.noProject;
    ++_envReq;
    _setCwd(overrides.cwd || '');
    let overlayPath = overrides.overlay || '';
    if (overlayPath && !overlayPath.startsWith('/')) {
      overlayPath = (overrides.cwd || '').replace(/\/+$/, '') + '/' + overlayPath;
    }
    _setVal('cfg-overlay', overlayPath);
    gid('cfg-overlay').dispatchEvent(new Event('input'));
    renderModuleChips();
    checkProjectReuse();
    _holdStart();
    return;
  }

  // Keep a user-selected env overlay when switching helpers; auto-resolve only
  // when the field is blank.
  if (selectedHelper.env_required) {
    gid('ov-pkgs').placeholder = 'additional packages';
  }
  if (gid('cfg-overlay').value) {
    gid('cfg-overlay').dispatchEvent(new Event('input'));
  } else {
    refreshEnvOverlayFromCWD();
  }
}

let _envReq = 0;

async function refreshEnvOverlayFromCWD() {
  const req = ++_envReq;
  if (!selectedHelper) return;
  if (gid('cfg-overlay').value) return; // don't overwrite a chosen or rerun overlay
  const helperName = selectedHelper.name;
  const cwd = gid('cfg-cwd').value || '';
  const url = 'api/helpers/' + encodeURIComponent(helperName) +
    '/find-env?cwd=' + encodeURIComponent(cwd) + (_noProject() ? '&no_project=1' : '');
  // The overlay may get set (e.g. by a rerun) or the folder may change while the
  // fetch is in flight — a stale result must not overwrite the newer state.
  const stale = () => !selectedHelper || selectedHelper.name !== helperName ||
    gid('cfg-overlay').value || req !== _envReq;
  try {
    const d = await fetch(url).then(r => r.json());
    if (stale()) return;
    _setVal('cfg-overlay', d.path || '');
  } catch {
    if (stale()) return;
    _setVal('cfg-overlay', '');
  }
  gid('cfg-overlay').dispatchEvent(new Event('input'));
}

function clearEnvOverlay() {
  _setVal('cfg-overlay', '');
  gid('cfg-overlay').dispatchEvent(new Event('input'));
}

gid('cfg-overlay').addEventListener('input', function () {
  if (_envPlan && this.value !== _envPlan.path) {
    _envPlan = null;
    renderStartPlan();
  }
  // The variables of another overlay or helper go at once, before the check answers.
  if (_envVarsFor !== _envVarsOwner()) _setEnvVars('', []);
  const hasOverlay = !!this.value;
  gid('ov-clear-btn').disabled = !hasOverlay;
  _scheduleOvCheck(this.value.trim());

  // An empty field says in its placeholder whether the helper needs an overlay,
  // and is marked red where it does.
  const required = !!selectedHelper?.env_required;
  this.placeholder = (required ? 'required' : 'optional') + ': path to env.img';
  this.classList.toggle('combo-invalid', required && !hasOverlay);
  _renderVars();
  _applyStartDisabled();
});

// The folder is read when the field is left or Enter is pressed, not while it is typed.
// Another folder has its own env overlay, or none.
gid('cfg-cwd').addEventListener('change', () => {
  _installOptional.clear();
  clearEnvOverlay();
  renderModuleChips();
  checkProjectReuse();
  _holdStart(refreshEnvOverlayFromCWD());
});

let _folderChecking = false; // Start waits for what the folder holds
let _holdReq = 0;

// _holdStart keeps Start off until the project, the slots of its distro and the env lookup, when given, are in.
async function _holdStart(envLookup) {
  const req = ++_holdReq;
  _folderChecking = true;
  _applyStartDisabled();
  await Promise.all([envLookup, _projectLoad]);
  await _slotsLoad; // the project reply may redraw them
  if (req !== _holdReq) return;
  _folderChecking = false;
  _applyStartDisabled();
}

/* ── Project shared-history reuse ────────── */
// The web equivalent of the CLI's fresh-start reuse lookup: one helper, one
// location. It is opt-in: the "Overlay history" button is enabled when the
// project has previous runs to reuse, and opens a list to choose from.
let _reuseCombos = [];

function _setReuseCombos(combos) {
  _reuseCombos = combos;
  const btn = gid('project-history-btn');
  if (btn) btn.disabled = !combos.length;
}

let _reuseReq = 0;

async function checkProjectReuse() {
  const req = ++_reuseReq;
  if (!selectedHelper) {
    _setReuseCombos([]);
    return;
  }
  const helperName = selectedHelper.name;
  const cwd = gid('cfg-cwd').value || '';
  const stale = () => !selectedHelper || selectedHelper.name !== helperName || req !== _reuseReq;
  let combos = [];
  try {
    combos = await fetch('api/helpers/' + encodeURIComponent(helperName) +
      '/reuse?cwd=' + encodeURIComponent(cwd)).then(r => r.json()) || [];
  } catch {}
  if (!stale()) _setReuseCombos(combos);
}

function _reuseSummary(c) {
  const pairs = o => Object.entries(o || {}).sort().map(([k, v]) => k + '=' + v);
  return pairs(c.slots).concat(c.overlays || []).map(escHtml).join(', ');
}

function openReuseModal() {
  gid('rh-list').innerHTML = _reuseCombos.map((c, i) =>
    '<div class="modal-row" onclick="applyReuseOverlays(' + i + ')">' +
      '<span class="modal-row-name">' + _reuseSummary(c) + '</span>' +
      '<span class="modal-row-size">' + escHtml(fmtDate(c.last_used)) + '</span>' +
      '<span class="modal-row-sel"><button class="btn btn-sm btn-primary">Use</button></span>' +
    '</div>').join('');
  gid('rh-modal').classList.add('open');
}

// applyReuseOverlays sets the slots and fills the added overlays from the chosen combination.
async function applyReuseOverlays(i) {
  closeModal('rh-modal');
  const combo = _reuseCombos[i];
  if (!combo) return;
  await ensureOverlaysLoaded();
  _setSlots(combo.slots || {});
  selectedModules = [];
  selectedExternalOverlays = [];
  (combo.overlays || []).forEach(o => {
    const match = allOverlays.find(m => m.name === o || m.path === o);
    if (match) selectedModules.push(match);
    else selectedExternalOverlays.push(o);
  });
  renderModuleChips();
}

function _addExternalOverlay(path) {
  if (path && !selectedExternalOverlays.includes(path)) {
    selectedExternalOverlays.push(path);
    renderModuleChips();
  }
}

// A required param is red until it has a value, not only after it was visited.
// _applyParamPlaceholders shows each parameter's saved value, else its default, as its placeholder.
// A parameter with a saved value is not required, since the server fills it on start.
function _applyParamPlaceholders() {
  (selectedHelper?.params || []).forEach(p => {
    const el = gid('hparam-' + p.name);
    if (!el) return;
    const saved = _helperSavedConfig['param.' + p.name] || '';
    el.placeholder = saved || _paramPlaceholder(p);
    if (!p.optional && !p.default && !saved) el.dataset.required = '1';
    else {
      delete el.dataset.required;
      el.classList.remove('combo-invalid');
    }
  });
  _markRequiredParams();
}

function _markRequiredParams() {
  _helperParamKeys.forEach(key => {
    const el = gid('hparam-' + key);
    if (el && el.dataset.required) el.classList.toggle('combo-invalid', !el.value.trim());
  });
}

/* ── Slots ──────────────────────────────── */
// A #SLOT: is a place the user fills with an overlay. The server lists the installed
// overlays that have what the slot needs, so the form offers only what would launch.
let _helperSlotNames = [];
let _helperSlots     = []; // the /slots reply, which the Defaults modal reuses
let _slotsDistro     = ''; // the distro the slots were asked for: a helper may list each distro its own overlays
let _slotsReq        = 0;
let _slotsLoad       = null; // the latest draw of the slots
let _slotsBlocked    = false; // a required slot has no line for the distro
let _slotsDrawn      = false; // the slots on screen are the ones for _slotsDistro
let _recordedSlots   = null;  // a rerun's slots, held until the distro of its folder is known

function _folderDistro() {
  return _projectInfo?.distro || '';
}

// _slotValue is overlay as slot s lists it, or '' when a closed list does not have it.
// An overlay of the folder's distro is listed without the distro. One of another distro stays as written.
function _slotValue(s, overlay) {
  const options = s.options || [];
  if (options.includes(overlay)) return overlay;
  const prefix = _slotsDistro + '/';
  const short  = _slotsDistro && overlay.startsWith(prefix) ? overlay.slice(prefix.length) : '';
  if (short && options.includes(short)) return short;
  return s.strict ? '' : overlay;
}

// _setSlots fills every slot from overlays, by slot name. A slot with none, or with one it does not take, is emptied.
function _setSlots(overlays) {
  _recordedSlots = null;
  _helperSlots.forEach(s => {
    const el = gid('hslot-' + s.name);
    if (!el) return;
    el.value = overlays[s.name] ? _slotValue(s, overlays[s.name]) : '';
    el.dataset.value = el.value;
  });
  _applySlotPlaceholders();
}

// _fillRecordedSlots fills a rerun's slots once the project reply is in and the slots of its distro are drawn.
function _fillRecordedSlots() {
  if (!_recordedSlots || !_slotsDrawn || _projectDone !== _projectReq || _folderDistro() !== _slotsDistro) return;
  _setSlots(_recordedSlots);
}

// renderHelperSlots draws the selected helper's slots. A redraw, for another distro, keeps a typed value the slot still takes.
async function renderHelperSlots(redraw) {
  const wrap = gid('helper-slots-wrap');
  if (!wrap) return;
  const helperName = selectedHelper?.name;
  const req = ++_slotsReq;
  _slotsDistro = _folderDistro();
  _slotsDrawn  = false;
  if (!redraw) {
    _helperSlotNames = [];
    _helperSlots     = [];
    _slotsBlocked    = false;
    wrap.innerHTML = '';
    _applyStartDisabled();
  }
  if (!helperName) return;
  let slots = [];
  try {
    const r = await fetch('api/helpers/' + encodeURIComponent(helperName) +
      '/slots?distro=' + encodeURIComponent(_slotsDistro));
    if (r.ok) slots = await r.json();
  } catch { slots = []; }
  if (req !== _slotsReq || selectedHelper?.name !== helperName || !slots.length) return;

  const typed = redraw ? _collectSlots() : {};
  const usable = slots.filter(s => !s.no_line);
  _helperSlotNames = usable.map(s => s.name);
  _helperSlots     = usable;
  _slotsBlocked    = slots.some(s => s.no_line && !s.optional);
  _applyStartDisabled();
  wrap.innerHTML =
    '<div class="f-divider">Slots</div>' +
    '<div class="param-grid">' +
    slots.map(s => {
      // No line for the distro: a box that takes nothing, red when the helper cannot start without it.
      if (s.no_line) {
        return '<span class="param-name">' + escHtml(s.name) + '</span>' +
          '<div class="param-cell">' +
            '<input class="field-input' + (s.optional ? '' : ' combo-invalid') + '" disabled' +
            ' placeholder="Not available on ' + escHtml(s.no_line) + '">' +
            (s.description ? '<span class="param-desc">' + escHtml(s.description) + '</span>' : '') +
          '</div>';
      }
      const needs = [].concat((s.env || []).map(v => '$' + v), (s.bin || []).map(c => c + ' on PATH')).join(', ');
      return '<span class="param-name">' + escHtml(s.name) + '</span>' +
        '<div class="param-cell">' +
          makeComboboxHtml('hslot-' + s.name, '', '') +
          (s.description ? '<span class="param-desc">' + escHtml(s.description) + '</span>' : '') +
          (needs ? '<span class="param-desc">Needs ' + escHtml(needs) + '</span>' : '') +
        '</div>';
    }).join('') +
    '</div>';
  usable.forEach(s => {
    const el = gid('hslot-' + s.name);
    if (!el) return;
    if (typed[s.name]) el.value = _slotValue(s, typed[s.name]);
    const mark = () => el.classList.toggle('combo-invalid', !!el.dataset.required && !el.value.trim());
    initCombobox('hslot-' + s.name, s.options || [], !s.strict, mark);
  });
  _applySlotPlaceholders();
  _slotsDrawn = true;
  _fillRecordedSlots();
}

// _applySlotPlaceholders shows each slot's saved choice, else its default, as its placeholder.
// A slot with neither, and not optional, must be filled, and is red until it has a value.
function _applySlotPlaceholders() {
  _helperSlots.forEach(s => {
    const el = gid('hslot-' + s.name);
    if (!el) return;
    const saved = _helperSavedConfig['slot.' + s.name] || '';
    el.placeholder = saved || s.default || (s.optional ? '(none)' : 'required');
    if (!saved && !s.default && !s.optional) el.dataset.required = '1';
    else delete el.dataset.required;
    el.classList.toggle('combo-invalid', !!el.dataset.required && !el.value.trim());
  });
}

function _collectSlots() {
  const out = {};
  _helperSlotNames.forEach(n => {
    const e = gid('hslot-' + n);
    if (!e) return;
    const v = (e.dataset.value !== undefined ? e.dataset.value : e.value).trim();
    if (v) out[n] = v;
  });
  return out;
}

function _collectParams() {
  const out = {};
  _helperParamKeys.forEach(k => {
    const e = gid('hparam-' + k);
    if (!e) return;
    const v = (e.dataset.value !== undefined ? e.dataset.value : e.value).trim();
    if (v) out[k] = v;
  });
  return out;
}

/* ── Overlay create form ─────────────────── */
let _ovTokenKeys = [];
let _ovExists    = false; // true when cfg-overlay points to an existing .img
let _ovWritable  = false; // true when that .img is writable
let _ovChecked   = '';    // the path these answer for
let _ovEnv       = null;  // what its .env says: {vars, unset, problems, writable}
let _ovSnapshot  = '';    // paired env-typed .sqf (autoloaded, or found with no .img yet)

/* ── Overlay state check (New vs Edit button) ── */
let _ovCheckTimer = null;
function _scheduleOvCheck(path) {
  clearTimeout(_ovCheckTimer);
  _ovCheckTimer = setTimeout(() => _checkOverlayState(path), 300);
}

// A relative path is read from the working directory, as Start reads it.
function _envQuery(path) {
  return 'path=' + encodeURIComponent(path) + '&cwd=' + encodeURIComponent(gid('cfg-cwd').value || '');
}

async function _checkOverlayState(path) {
  const btn = gid('ov-new-btn');
  if (!path) {
    _ovExists = false; _ovWritable = false; _ovSnapshot = ''; _ovChecked = ''; _ovEnv = null;
    _setEnvVars('', []);
    btn.textContent = 'New';
    btn.onclick = toggleOverlayCreate;
    gid('ov-edit-form').classList.remove('visible');
    // Don't unfreeze if the create form is still open (user opened it intentionally).
    if (!_varsEdit && !_varsBusy && !gid('ov-create-form').classList.contains('visible')) {
      _setFormOpen(false);
    }
    return;
  }
  try {
    const name = selectedHelper?.name || '';
    const r = await fetch('api/env/check?' + _envQuery(path) + '&helper=' + encodeURIComponent(name));
    if (!r.ok) return;
    const st = await r.json();
    if (path !== gid('cfg-overlay').value.trim() || name !== (selectedHelper?.name || '')) return;
    _ovChecked  = path;
    _ovEnv      = st.env || null;
    _ovExists   = !!st.exists;
    _ovWritable = !!st.writable;
    _ovSnapshot = st.snapshot || '';
    _setEnvVars(_envVarsOwner(), st.variables || []);
    if (_ovExists && _ovWritable) {
      btn.textContent = 'Edit';
      btn.onclick = toggleOverlayEdit;
      if (gid('ov-edit-form').classList.contains('visible')) {
        _loadOverlayInfo();
      }
      if (gid('ov-create-form').classList.contains('visible')) {
        gid('ov-create-form').classList.remove('visible');
        _setFormOpen(false);
      }
    } else if (_ovSnapshot) {
      // Third state: no .img yet, but a snapshot sits right where one would
      // go. Neither "start from scratch" nor "edit what's there" — bootstrap
      // an empty overlay on top of it, no prompts, no package install.
      btn.textContent = 'Use Snapshot';
      btn.onclick = () => useSnapshotOverlay(path);
      if (gid('ov-edit-form').classList.contains('visible')) {
        gid('ov-edit-form').classList.remove('visible');
        _setFormOpen(false);
      }
      if (gid('ov-create-form').classList.contains('visible')) {
        gid('ov-create-form').classList.remove('visible');
        _setFormOpen(false);
      }
    } else {
      btn.textContent = 'New';
      btn.onclick = toggleOverlayCreate;
      if (gid('ov-edit-form').classList.contains('visible')) {
        gid('ov-edit-form').classList.remove('visible');
        _setFormOpen(false);
      }
    }
  } catch (_) {}
}

// Plans an empty overlay on the snapshot _checkOverlayState found at path, with no
// form and no packages: the snapshot already decides what is installed.
function useSnapshotOverlay(path) {
  if (_startBusy || _opRunning) return;
  _setEnvPlan({ path, create: true, size: '', packages: '', snapshot: _ovSnapshot });
}

/* ── Variables of the env overlay ────────── */
// The helper's #ENV_VAR: lines, each NAME=value, that Start adds to the .env of the overlay in the field.
let _envVars = [];
let _envVarsFor = ''; // the helper and path they belong to

function _envVarsOwner() {
  return (selectedHelper?.name || '') + ' ' + gid('cfg-overlay').value.trim();
}

// The helper's variables that Start adds, with the planned text of the .env taken into account.
function _startVars() { return _envPlan?.vars ? _envPlan.vars.helper : _envVars; }

function _setEnvVars(owner, vars) {
  _envVarsFor = owner;
  _envVars = vars;
  _renderHelperVars();
  renderStartPlan();
}

/* ── Variables editor ────────────────────── */
// The .env open in the editor: its overlay's full path, the text it was read with, and whether its overlay is only planned.
// Null with the form closed. The text of a planned overlay goes into the plan, and Start writes it.
let _varsEdit = null;
let _varsBusy = false; // the file is being read or saved

// The preview shows for a writable overlay that is there or planned, and gives its place to the open editor.
// The pencil shows when the file can be saved, and works while no form is open.
function _renderVars() {
  const path = gid('cfg-overlay').value.trim();
  const checked = _ovEnv && _ovChecked === path;
  const shown = checked && (_ovExists || _envPlan?.create) && !gid('ov-vars-form').classList.contains('visible');
  gid('ov-vars').style.display = shown ? '' : 'none';
  const btn = gid('ov-vars-btn');
  btn.disabled = !shown || _startBusy || _opRunning || _formOpen || _varsBusy;
  if (!shown) return;
  btn.style.display = _ovEnv.writable ? '' : 'none';
  gid('ov-vars-name').textContent = path.split('/').pop() + '.env';
  const env = _envPlan?.vars?.env || _ovEnv;
  const row = (text, note) => '<div class="ov-vars-row"><code>' + escHtml(text) + '</code>' +
    (note ? '<span>' + escHtml(note) + '</span>' : '') + '</div>';
  const rows = [
    ...env.vars.map(v => row(v.set, v.note)),
    ...(env.unset || []).map(n => row('unset ' + n)),
    ..._startVars().map(v => row(v, 'added at Start')),
  ];
  if (env.problems) rows.push('<div class="ov-vars-error">' + escHtml(env.problems) + '</div>');
  gid('ov-vars-list').innerHTML = rows.join('') || 'No variables set';
}

// The helper's variables that Start adds, listed under the text.
function _renderHelperVars() {
  const box = gid('ov-vars-helper');
  const vars = _startVars();
  box.style.display = vars.length ? '' : 'none';
  if (!vars.length) return;
  box.innerHTML = '<div>Start adds for ' + escHtml(selectedHelper?.name || 'this helper') + ':</div>' +
    '<pre>' + escHtml(vars.join('\n')) + '</pre>' +
    '<div>To leave one out, write: <code>unset ' + escHtml(vars[0].split('=')[0]) + '</code></div>';
}

async function openOverlayVars() {
  if (gid('ov-vars-btn').disabled) return;
  _varsBusy = true;
  _setFormOpen(true);
  try {
    const r = await fetch('api/env/file?' + _envQuery(gid('cfg-overlay').value.trim()));
    if (!r.ok) throw new Error(await refusal(r));
    const d = await r.json();
    const planned = _envPlan?.create ? _envPlan : null;
    const changed = planned?.vars && planned.vars.was !== d.text;
    _varsEdit = { path: d.file.slice(0, -'.env'.length), was: d.text, planned };
    gid('ov-vars-file').textContent = d.file.split('/').pop();
    gid('ov-vars-text').value = planned?.vars ? planned.vars.text : d.text;
    gid('ov-vars-save').textContent = planned ? 'Plan' : 'Save';
    gid('ov-vars-text').readOnly = !d.writable;
    gid('ov-vars-save').disabled = !d.writable;
    gid('ov-vars-error').textContent = d.writable ? (changed ? 'The file changed after you planned this text, which replaces it.' : '') : 'This file cannot be saved: its folder is missing or read-only, or the file is.';
    gid('ov-vars-form').classList.add('visible');
    _varsBusy = false;
    _applyStartLock();
    gid('ov-vars-text').focus();
  } catch (e) {
    _varsBusy = false;
    _setFormOpen(false);
    showProgressError('Reading the variables', errText(e));
  }
}

function closeOverlayVars() {
  if (_varsBusy || !_varsEdit) return;
  _varsEdit = null;
  gid('ov-vars-form').classList.remove('visible');
  _setFormOpen(false);
}

// A refused save leaves the form open, with what is wrong under the text.
async function saveOverlayVars() {
  if (_varsBusy || !_varsEdit) return;
  _varsBusy = true;
  gid('ov-vars-save').disabled = true;
  gid('ov-vars-error').textContent = '';
  let problem = '';
  try {
    const { path, was, planned } = _varsEdit;
    const text = gid('ov-vars-text').value;
    const r = await fetch('api/env/file', {
      method: planned ? 'POST' : 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path, was, text, helper: selectedHelper?.name || '' }),
    });
    if (!r.ok) problem = await refusal(r);
    else if (planned) {
      const d = await r.json();
      planned.vars = text === was ? undefined : { was, text, sets: d.sets, helper: d.variables, env: d.env };
    }
  } catch (e) {
    problem = errText(e);
  }
  _varsBusy = false;
  gid('ov-vars-save').disabled = false;
  gid('ov-vars-error').textContent = problem;
  if (!problem) closeOverlayVars();
}

/* ── Planned environment change ──────────── */
// What Start asks its job to do to the env overlay, or null. It belongs to the
// path in the field and to the helper, and is dropped when either changes.
//   - size is as typed, "" being the default of a new overlay or no resize.
//   - A create keeps extra and versions, so New opens the form as it was left.
//   - vars is the text that Start writes as the .env of a new overlay: {was, text}, with what it says and sets, and what the helper still adds.
let _envPlan = null;

function _setEnvPlan(plan) {
  _envPlan = plan;
  if (plan && gid('cfg-overlay').value !== plan.path) {
    _setVal('cfg-overlay', plan.path);
    gid('cfg-overlay').dispatchEvent(new Event('input'));
  }
  renderStartPlan();
}

function discardEnvPlan() {
  if (_startBusy || _opRunning) return;
  const created = _envPlan?.create;
  _envPlan = null;
  renderStartPlan();
  // A planned overlay does not exist, so the field goes back to what the folder holds.
  if (created) {
    _setVal('cfg-overlay', '');
    refreshEnvOverlayFromCWD();
  }
}

// The preview lists what Start installs and changes before the helper runs.
function renderStartPlan() {
  const box = gid('start-plan');
  if (!box) return;
  const installs = [
    ...(_projectInfo?.required || []).filter(r => !r.resolved),
    ...(_projectInfo?.optional || []).filter(r => !r.resolved && (r.restores || _installOptional.has(r.name))),
  ];
  const lines = installs.map(r => 'Install ' + r.name);
  const p = _envPlan;
  if (p) {
    const name = p.path.split('/').pop();
    if (p.create) {
      // One step of the job, so one line.
      lines.push('Create ' + name + ', ' + (p.size || gid('ov-size').placeholder) +
        (p.snapshot ? ', on ' + p.snapshot.split('/').pop() : '') +
        (p.packages ? ', with ' + p.packages : ''));
    } else {
      if (p.size) lines.push('Resize ' + name + ' to ' + p.size);
      if (p.packages) lines.push('Add to ' + name + ': ' + p.packages);
    }
  }
  if (_ovExists || p?.create) {
    const file = gid('cfg-overlay').value.trim().split('/').pop() + '.env';
    const sets = [...(p?.vars?.sets || []), ..._startVars()];
    sets.forEach(v => lines.push('Set ' + v + ' in ' + file));
    if (p?.vars && !p.vars.sets.length) lines.push('Write ' + file);
  }
  _renderVars();
  // Each word is a span, so a line wraps between words and never inside a package such as r-base=4.4.
  gid('start-plan-list').innerHTML = lines.map(l =>
    '<li>' + l.split(/\s+/).map(w => '<span>' + escHtml(w) + '</span>').join(' ') + '</li>').join('');
  gid('start-plan-discard').style.display = p ? '' : 'none';
  box.classList.toggle('visible', lines.length > 0);
}

/* ── Overlay edit form ───────────────────── */

// Shared busy state for when create/edit forms are open.
// Locks the helper list and start button; on close, re-evaluates start button
// state via the cfg-overlay input event (handles required-overlay validation).
function _setFormOpen(open) {
  _formOpen = open;
  _applyStartLock();
  if (!open) gid('cfg-overlay').dispatchEvent(new Event('input'));
}

function toggleOverlayEdit() {
  if (_startBusy || _opRunning) return;
  const form = gid('ov-edit-form');
  const wasHidden = !form.classList.contains('visible');
  form.classList.toggle('visible');
  _setFormOpen(wasHidden);
  if (wasHidden) {
    const planned = _envPlan && !_envPlan.create ? _envPlan : null;
    gid('ov-edit-size').value = planned?.size || '';
    gid('ov-edit-add').value  = planned?.packages || '';
    _loadOverlayInfo();
  }
}

async function _loadOverlayInfo() {
  const path = gid('cfg-overlay').value.trim();
  if (!path) return;
  try {
    const r = await fetch('api/env/info?' + _envQuery(path));
    if (!r.ok) return;
    const info = await r.json();
    const curSize = gid('ov-edit-cur-size');
    if (curSize && info.size_mb) curSize.textContent = '(current: ' + info.size_mb + ' MiB)';
    const pkgWrap = gid('ov-edit-pkgs-wrap');
    const pkgList = gid('ov-edit-pkg-list');
    if (info.specs && info.specs.length) {
      pkgWrap.style.display = '';
      pkgList.innerHTML = info.specs.map(s => '<span>' + escHtml(s) + '</span>').join(' ');
    } else {
      pkgWrap.style.display = 'none';
    }
  } catch (_) {}
}

// Plan reads the edit form and closes it. Nothing runs until Start.
function planOverlayEdit() {
  if (_startBusy || _opRunning) return;
  const path     = gid('cfg-overlay').value.trim();
  const size     = gid('ov-edit-size').value.trim();
  const packages = gid('ov-edit-add').value.trim();
  if (!path) return;
  gid('ov-edit-form').classList.remove('visible');
  _setFormOpen(false);
  _setEnvPlan(size || packages ? { path: gid('cfg-overlay').value, create: false, size, packages } : null);
}

function toggleOverlayCreate() {
  if (_startBusy || _opRunning) return;
  const form = gid('ov-create-form');
  const wasHidden = !form.classList.contains('visible');
  form.classList.toggle('visible');
  _setFormOpen(wasHidden);
  if (wasHidden) {
    const nameEl = gid('ov-name');
    if (_envPlan?.create) {
      nameEl.value = _envPlan.path;
      gid('ov-size').value = _envPlan.size;
      gid('ov-pkgs').value = _envPlan.extra || '';
      Object.entries(_envPlan.versions || {}).forEach(([key, v]) => {
        const el = gid('ovtok-' + key);
        if (el) { el.value = v; el.dataset.value = v; }
      });
      gid('ov-create-btn').disabled = false;
      updateOvPreview();
    } else if (!nameEl.value.trim()) {
      nameEl.value = 'env.img';
      gid('ov-create-btn').disabled = false;
    }
  }
}

// The versions conda lists for each #ENV_PACKAGE: that needs one, within its range, newest first, by package name.
let _ovVersions = {};

// A package needs a version chosen when prompt= asks one or a range limits it, so micromamba never gets a range.
function _needsVersion(p) { return !!(p.prompt || p.min || p.max); }

async function _loadPackageVersions(h) {
  const out = {};
  await Promise.all((h.packages || []).filter(_needsVersion).map(async p => {
    try {
      const r = await fetch('api/helpers/' + encodeURIComponent(h.name) +
        '/package-versions?package=' + encodeURIComponent(p.name));
      out[p.name] = r.ok ? await r.json() : [];
    } catch { out[p.name] = []; }
  }));
  return out;
}

// Renders one version menu for each #ENV_PACKAGE: with prompt=, labelled by its question.
function renderOverlayCreateForm() {
  _ovTokenKeys = [];
  _ovVersions = {};
  const wrap = gid('ov-token-wrap');
  const prevWrap = gid('ov-pkg-preview-wrap');
  const pkgs = (selectedHelper && selectedHelper.packages) || [];
  if (!pkgs.length) {
    wrap.innerHTML = '';
    prevWrap.style.display = 'none';
    return;
  }

  const asked = pkgs.filter(p => p.prompt);
  _ovTokenKeys = asked.map(p => p.name);
  wrap.innerHTML = asked.length ? '<div class="form-grid">' +
    asked.map(p =>
      '<div class="field">' +
        '<label class="field-label">' + escHtml(p.prompt) + '</label>' +
        makeComboboxHtml('ovtok-' + p.name, '', '') +
      '</div>').join('') +
  '</div>' : '';

  prevWrap.style.display = 'block';
  gid('ov-pkgs').addEventListener('input', updateOvPreview);
  updateOvPreview();

  const h = selectedHelper;
  _loadPackageVersions(h).then(versions => {
    if (selectedHelper !== h) return;
    _ovVersions = versions;
    asked.forEach(p => {
      const list = versions[p.name] || [];
      const el = gid('ovtok-' + p.name);
      if (el) el.placeholder = list[0] || '';
      initCombobox('ovtok-' + p.name, list, false, updateOvPreview);
    });
    updateOvPreview();
  });
}

// The spec that installs each #ENV_PACKAGE:: the version asked or the newest in range, else the package as written.
function _ovSpecs() {
  return ((selectedHelper && selectedHelper.packages) || []).map(p => {
    if (!_needsVersion(p)) return p.spec;
    const el = gid('ovtok-' + p.name);
    const typed = el ? (el.dataset.value !== undefined ? el.dataset.value : el.value).trim() : '';
    const v = typed || (_ovVersions[p.name] || [])[0] || '';
    return v ? p.spec + '=' + v : p.spec;
  });
}

function updateOvPreview() {
  if (!selectedHelper) return;
  let s = _ovSpecs().join(' ');
  const extra = (gid('ov-pkgs')?.value || '').trim();
  if (extra) s += ' ' + extra;
  gid('ov-pkg-preview').textContent = s;
}

/* ── Searchable combobox ─────────────────── */
// If placeholder is provided, the input starts empty and shows placeholder as hint.
// Otherwise defVal is used as both value and placeholder (existing behaviour).
function makeComboboxHtml(id, defVal, placeholder) {
  const val = placeholder !== undefined ? '' : defVal;
  const ph  = placeholder !== undefined ? placeholder : defVal;
  return '<div class="combo-wrap" id="combo-' + escHtml(id) + '">' +
    '<input class="field-input combo-input" id="' + escHtml(id) + '" autocomplete="off"' +
      ' value="' + escHtml(val) + '" data-value="' + escHtml(val) + '" placeholder="' + escHtml(ph) + '">' +
    '<div class="combo-list" id="combo-list-' + escHtml(id) + '"></div>' +
  '</div>';
}

// An open list follows its input when something around it scrolls or resizes.
function _placeComboLists(e) {
  if (e.target.classList?.contains('combo-list')) return;
  document.querySelectorAll('.combo-list.open').forEach(list => list._place?.());
}
window.addEventListener('scroll', _placeComboLists, true);
window.addEventListener('resize', _placeComboLists);

// initCombobox makes the input id a combobox of options.
//   - An option is a string, or {value, hint, dim, set}: hint shows muted on the right, dim greys the entry,
//     and set is {id, value}, another field to fill when the entry is picked.
//   - A second call on the same input replaces its options and onChange, and adds no listeners.
function initCombobox(id, options, isOpen, onChange) {
  const input = gid(id);
  const list  = gid('combo-list-' + id);
  if (!input || !list) return;
  input._combo = { options, isOpen, onChange };
  input.dataset.value = input.value;
  if (input._comboReady) return;
  input._comboReady = true;

  let shown = [];
  let active = -1;     // the entry the arrow keys are on
  let browsing = false; // the arrow keys move in the list as it is
  // renderList fills the list and reports whether it has anything to show, so an empty list stays closed.
  function renderList(filter) {
    const f = filter.toLowerCase();
    const { options, isOpen } = input._combo;
    active = -1;
    browsing = false;
    shown = options.map(o => typeof o === 'string' ? { value: o } : o)
      .filter(o => (o.value + ' ' + (o.hint || '')).toLowerCase().includes(f));
    if (!shown.length) {
      list.innerHTML = isOpen ? '' : '<div class="combo-item combo-empty">No matches</div>';
      return !isOpen;
    }
    list.innerHTML = shown.map((o, i) =>
      '<div class="combo-item' + (o.dim ? ' combo-dim' : '') + '" data-i="' + i + '">' +
        '<span>' + escHtml(o.value) + '</span>' +
        (o.hint ? '<span class="combo-hint">' + escHtml(o.hint) + '</span>' : '') +
      '</div>'
    ).join('');
    list.querySelectorAll('.combo-item[data-i]').forEach(el =>
      el.addEventListener('mousedown', e => {
        e.preventDefault();
        pick(shown[+el.dataset.i]);
        list.classList.remove('open');
      })
    );
    return true;
  }

  // mark highlights entry i and scrolls it into view.
  function mark(i) {
    active = i;
    list.querySelectorAll('.combo-item[data-i]').forEach(el => {
      const on = +el.dataset.i === i;
      el.classList.toggle('active', on);
      if (on) el.scrollIntoView({ block: 'nearest' });
    });
  }

  // step moves the highlight by one and wraps at the ends. A list that is closed, or filtered by a value
  // nobody is typing, first shows every option with the current value highlighted.
  function step(by) {
    if (!list.classList.contains('open') || !browsing) {
      showList(renderList(''));
      browsing = true;
      const at = shown.findIndex(o => o.value === input.value);
      if (at >= 0) { mark(at); return; }
    }
    if (!shown.length) return;
    mark(active < 0 ? (by > 0 ? 0 : shown.length - 1) : (active + by + shown.length) % shown.length);
  }

  // A 'change' event, not 'input', tells the other field it was filled, so its own list does not open.
  function pick(o) {
    input.value = o.value;
    input.dataset.value = o.value;
    if (o.set) {
      const other = gid(o.set.id);
      if (other) {
        other.value = o.set.value;
        other.dataset.value = o.set.value;
        other.dispatchEvent(new Event('change'));
      }
    }
    if (input._combo.onChange) input._combo.onChange();
  }

  // The list is fixed to the window so that no scrolling box cuts it off. It
  // opens under the input, or above it where there is more room there.
  function placeList() {
    if (!list.classList.contains('open')) return;
    const r = input.getBoundingClientRect();
    const below = window.innerHeight - r.bottom - 8, above = r.top - 8;
    list.style.maxHeight = '';
    const want = list.offsetHeight;
    const up = want > below && above > below;
    const room = up ? above : below;
    if (want > room) list.style.maxHeight = room + 'px';
    list.style.left = r.left + 'px';
    list.style.minWidth = Math.min(r.width, 360) + 'px';
    list.style.maxWidth = r.width + 'px';
    list.style.top = (up ? r.top - list.offsetHeight : r.bottom) + 'px';
  }
  function showList(open) {
    list.classList.toggle('open', open);
    placeList();
  }
  list._place = placeList;

  input.addEventListener('focus', () => showList(renderList(input.value)));
  input.addEventListener('input', () => {
    input.dataset.value = input.value;
    showList(renderList(input.value));
    browsing = true;
    if (input._combo.onChange) input._combo.onChange();
  });
  input.addEventListener('blur', () => {
    setTimeout(() => list.classList.remove('open'), 150);
    // Only mark invalid when explicitly required and empty
    if (input.dataset.required && !input.value.trim()) {
      input.classList.add('combo-invalid');
    } else {
      input.classList.remove('combo-invalid');
    }
  });
  input.addEventListener('keydown', e => {
    if (e.key === 'Escape') { list.classList.remove('open'); input.blur(); }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      step(e.key === 'ArrowDown' ? 1 : -1);
    }
    if (e.key === 'Enter' && list.classList.contains('open') && shown.length) {
      e.preventDefault();
      pick(shown[Math.max(active, 0)]);
      list.classList.remove('open');
    }
  });
}

/* ── Shared busy state ───────────────────── */
let _startBusy  = false;
let _startBusyLabel = '';
let _startRunHelperName = '';
let _formOpen = false;
let _opRunning  = false; // true only during an active create/edit/start operation
window.addEventListener('beforeunload', e => {
  if (_opRunning) e.preventDefault();
});

// _applyStartDisabled greys Start while something runs, or while the helper cannot start from this form.
// _singletonRunning is true for a #SINGLETON: helper that has an active run.
function _singletonRunning() {
  return !!selectedHelper?.singleton && allJobs.some(j => j.name === selectedHelper.name);
}

// _needsHostName is true for a helper that cannot be opened when links are served under a path only.
function _needsHostName() {
  return !!srvPathNote && !!selectedHelper && selectedHelper.path_mode === false;
}

function _applyStartDisabled() {
  const btn = gid('start-btn');
  if (!btn) return;
  const envMissing = !!selectedHelper?.env_required && !gid('cfg-overlay').value;
  const noHost = _needsHostName();
  btn.disabled = _startBusy || _formOpen || _opRunning || envMissing || _slotsBlocked || _folderChecking || noHost || _singletonRunning();
  // A disabled button takes no pointer events, so the tooltip sits on its container.
  if (btn.parentElement) {
    btn.parentElement.title = noHost ? srvPathTitle
      : _singletonRunning() ? 'Only one ' + selectedHelper.name + ' runs at a time. Open it or stop it from the Jobs tab.'
      : _folderChecking ? 'Checking the working directory…'
      : envMissing ? 'Choose an environment overlay to start.'
      : '';
  }
}

// _startBtnHtml is the label of the Start button: the reason when the helper cannot be opened or runs already, else Start.
function _startBtnHtml() {
  const label = _singletonRunning() ? 'Already running' : _needsHostName() ? srvPathNote : 'Start';
  return iconSvg('play_arrow') + ' ' + escHtml(label);
}

// A run that starts or ends changes whether a #SINGLETON: helper can start.
document.addEventListener('jobs:changed', () => { if (selectedHelper) _applyStartLock(); });

function _setStartBusy(busy, label) {
  _startBusy = busy;
  _startBusyLabel = busy ? (label || _startBusyLabel) : '';
  _applyStartLock();
}

function _applyStartLock() {
  const busy = _startBusy || _formOpen || _opRunning;
  const btn  = gid('start-btn');
  const wrap = gid('helper-list-wrap');
  if (btn) {
    _applyStartDisabled();
    btn.innerHTML = _startBusy && _startBusyLabel
      ? _startBusyLabel
      : _startBtnHtml();
  }
  if (wrap) wrap.classList.toggle('locked', busy);

  const overlayBtn = gid('ov-new-btn');
  if (overlayBtn) overlayBtn.disabled = _startBusy || _opRunning || _varsBusy || !!_varsEdit;
  _renderVars();
  const cwdBrowseBtn = gid('cfg-cwd-browse-btn');
  if (cwdBrowseBtn) cwdBrowseBtn.disabled = busy;
  const overlayBrowseBtn = gid('cfg-overlay-browse-btn');
  if (overlayBrowseBtn) overlayBrowseBtn.disabled = busy;
  const clearBtn = gid('ov-clear-btn');
  if (clearBtn) clearBtn.disabled = busy || !gid('cfg-overlay')?.value;
  const createBtn = gid('ov-create-btn');
  if (createBtn && (_startBusy || _opRunning)) createBtn.disabled = true;
  const editBtn = gid('ov-edit-btn');
  if (editBtn && (_startBusy || _opRunning)) editBtn.disabled = true;
  if (editBtn && !_startBusy && !_opRunning) editBtn.disabled = false;
}

/* ── Create overlay ──────────────────────── */
// Plan reads the create form and closes it. Nothing runs until Start.
function planOverlayCreate() {
  if (_startBusy || _opRunning) return;
  const path = gid('ov-name').value.trim() || 'env.img';

  // A version asked must be one conda lists within the package's range.
  const versions = {};
  for (const key of _ovTokenKeys) {
    const opts = _ovVersions[key] || [];
    const el = gid('ovtok-' + key);
    const v  = el ? el.value : '';
    if (v && opts.length && !opts.includes(v)) {
      el && el.classList.add('combo-invalid');
      showProgressError('Planning ' + path, key + ': select a version from the list.');
      return;
    }
    versions[key] = v;
  }

  const extra = gid('ov-pkgs').value.trim();
  const packages = [..._ovSpecs(), extra].join(' ').trim();
  gid('ov-create-form').classList.remove('visible');
  _setFormOpen(false);
  const vars = _envPlan?.create && _envPlan.path === path ? _envPlan.vars : undefined;
  _setEnvPlan({ path, create: true, size: gid('ov-size').value.trim(), packages, extra, versions, vars });
}

/* ── Start helper job ────────────────────── */
async function startHelper() {
  if (!selectedHelper) return;
  if (selectedHelper.env_required && !gid('cfg-overlay').value) return;
  // Validate required params
  let hasEmpty = false;
  _helperParamKeys.forEach(key => {
    const el = gid('hparam-' + key);
    if (!el || !el.dataset.required) return;
    const empty = !el.value.trim();
    el.classList.toggle('combo-invalid', empty);
    if (empty) hasEmpty = true;
  });
  _helperSlotNames.forEach(name => {
    const el = gid('hslot-' + name);
    if (!el || !el.dataset.required) return;
    const empty = !el.value.trim();
    el.classList.toggle('combo-invalid', empty);
    if (empty) hasEmpty = true;
  });
  if (hasEmpty) return;
  // CPUs, memory and walltime go as typed; the server checks them and reads a plain number as GB or hours.
  const _rv  = id => { const e = gid(id); return e.value.trim() || e.placeholder; };
  const body = {
    cpu:     _rv('cfg-cpu'),
    mem:     _rv('cfg-mem'),
    time:    _rv('cfg-wall'),
    gpu:     gid('cfg-gpu').value.trim() || gid('cfg-gpu').placeholder || '',
    account: _rv('cfg-account'),
    partition: _rv('cfg-partition'),
    cwd:     gid('cfg-cwd').value || '',
    overlay: gid('cfg-overlay').value || '',
    install_optional: [..._installOptional],
    env_change: _envPlan ? {
      create: _envPlan.create, size: _envPlan.size, packages: _envPlan.packages,
      vars: _envPlan.vars && { was: _envPlan.vars.was, text: _envPlan.vars.text },
    } : undefined,
    overlays: [...selectedModules.map(m => m.path), ...selectedExternalOverlays],
    params:  _collectParams(),
    slots:   _collectSlots(),
    no_submit: gid('cfg-no-submit').checked,
    no_project: _noProject(),
  };

  const term = openStreamLogProgress('Starting ' + selectedHelper.name);
  _opRunning = true;
  _startRunHelperName = selectedHelper.name;
  _setStartBusy(true, iconSvg('play_arrow') + ' Starting…');

  try {
    const r = await fetch('api/helpers/' + encodeURIComponent(selectedHelper.name) + '/start', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });

    if (!r.ok) {
      // An error is the plain text of a refused value such as a walltime.
      term.done(false, await refusal(r));
      return;
    }

    const reader = r.body.getReader();
    const dec    = new TextDecoder();
    let hasError = false;
    let output = '';
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      const chunk = dec.decode(value, { stream: true });
      output += chunk;
      if (output.includes('ERROR:')) hasError = true;
      term.write(chunk);
    }
    const rest = dec.decode();
    if (rest) {
      output += rest;
      if (output.includes('ERROR:')) hasError = true;
      term.write(rest);
    }
    term.done(!hasError);
    await loadJobs();
    if (!hasError) {
      resetStartForm(selectedHelper);
      if (gid('sec-start')?.classList.contains('active'))
        setTimeout(() => navigate('jobs'), 500);
    }
  } catch (e) {
    term.done(false, errText(e));
  } finally {
    _opRunning = false;
    _startRunHelperName = '';
    _setStartBusy(false);
  }
}

/* ── Project + required-overlay resolution ─ */
// The server resolves each required name the way a launch does; renderModuleChips
// refetches only when the set of names or the working directory changes.
let _projectInfo = null;
let _projectKey = '';
let _projectReq = 0;
let _projectDone = 0; // the request _projectInfo answers
let _projectLoad = null; // the latest request

function _requiredChip(name) {
  const r = (_projectInfo?.required || []).find(x => x.name === name);
  if (!r) {
    return '<div class="module-chip required"><span class="module-chip-name">' + escHtml(name) + '</span></div>';
  }
  if (!r.resolved) {
    return '<div class="module-chip required skipped"><span class="module-chip-name">' + escHtml(name) + '</span>' +
      '<span class="module-chip-label">not installed</span></div>';
  }
  const to = r.resolved + (r.ident ? '@' + r.ident : '');
  const text = to === name ? escHtml(name)
    : escHtml(name) + ' <span class="module-chip-label">→</span> ' + escHtml(to);
  return '<div class="module-chip required"><span class="module-chip-name">' + text + '</span></div>';
}

// The missing optional overlays to install before the helper runs, by name.
const _installOptional = new Set();

function toggleOptionalInstall(name) {
  if (_startBusy || _opRunning) return;
  if (!_installOptional.delete(name)) _installOptional.add(name);
  renderModuleChips();
}

// An optional overlay is mounted when installed and skipped otherwise, so a name
// nothing answers reads "not installed", not an error. Its button plans the
// install, and takes the plan back. A pinned one is installed without one.
function _optionalChip(name) {
  const r = (_projectInfo?.optional || []).find(x => x.name === name);
  const tag = '<span class="module-chip-label">optional</span>';
  if (r && !r.resolved) {
    const planned = _installOptional.has(name);
    const install = planned || r.restores;
    const title = planned ? 'Do not install' : 'Install before start';
    const button = r.restores ? '' :
      '<button class="btn btn-ghost btn-sm btn-icon" title="' + title + '" aria-label="' + title + '" data-name="' + escHtml(name) + '"' +
      ' onclick="toggleOptionalInstall(this.dataset.name)">' + iconSvg(planned ? 'close' : 'add_2') + '</button>';
    return '<div class="module-chip optional' + (install ? '' : ' skipped') + '"><span class="module-chip-name">' + escHtml(name) + '</span>' +
      '<span class="module-chip-label">' + (install ? 'will install' : 'not installed') + '</span>' + tag + button + '</div>';
  }
  const to = r ? r.resolved + (r.ident ? '@' + r.ident : '') : name;
  const text = to === name ? escHtml(name)
    : escHtml(name) + ' <span class="module-chip-label">→</span> ' + escHtml(to);
  return '<div class="module-chip optional"><span class="module-chip-name">' + text + '</span>' + tag + '</div>';
}

function _syncProjectInfo(names, optional) {
  const cwd = gid('cfg-cwd')?.value || '';
  const key = cwd + '\n' + names.join('\n') + '\n--\n' + optional.join('\n') + '\n' + _noProject();
  if (key === _projectKey) return;
  _projectKey = key;
  _projectLoad = loadProjectInfo(cwd, names, optional);
}

async function loadProjectInfo(cwd, names, optional) {
  const req = ++_projectReq;
  let info = null;
  if (cwd) {
    const qs = new URLSearchParams({ cwd });
    names.forEach(n => qs.append('name', n));
    optional.forEach(n => qs.append('optional', n));
    if (_noProject()) qs.append('no_project', '1');
    try { info = await fetch('api/project?' + qs).then(r => r.ok ? r.json() : null); } catch { info = null; }
  }
  if (req !== _projectReq) return;
  _projectInfo = info;
  _projectDone = req;
  if (_folderDistro() !== _slotsDistro) _slotsLoad = renderHelperSlots(true);
  _fillRecordedSlots();
  _renderProjectLine();
  _renderNoProject();
  renderModuleChips();
}

function _renderProjectLine() {
  const info = _projectInfo;
  const line = gid('project-line');
  if (!line) return;
  const has = !!(info && info.cwd);
  line.style.display = has ? '' : 'none';
  gid('project-distro-line').style.display = has ? '' : 'none';
  if (!has) return;
  // An ignored project has no root in the answer, but it still stands.
  gid('project-path').textContent = info.root || (info.has_project && _noProject() ? 'ignored' : 'none');
  gid('project-distro').textContent = info.distro || '';
  // Nothing is created while a standing project is ignored.
  gid('project-create-btn').disabled = info.root === info.cwd || (info.has_project && _noProject());
}

// "Ignore project" can be ticked where a project stands. Where none does it is greyed and cleared.
function _renderNoProject() {
  const row = gid('no-project-row');
  if (!row) return;
  const has = !!(_projectInfo && _projectInfo.has_project);
  const box = gid('cfg-no-project');
  box.disabled = !has;
  row.classList.toggle('disabled', !has);
  if (!has) box.checked = false;
}

function _noProject() {
  return !!gid('cfg-no-project')?.checked;
}

async function createProject() {
  const cwd = gid('cfg-cwd')?.value || '';
  let r;
  try {
    r = await fetch('api/project', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ cwd }),
    });
  } catch (e) { showProgressError('Creating project', errText(e)); return; }
  if (!r.ok) { showProgressError('Creating project', await refusal(r)); return; }
  const { warning } = await r.json();
  if (warning) showProgressError('Creating project', warning);
  _projectKey = '';
  renderModuleChips();
  checkProjectReuse();
}

gid('cfg-no-project').addEventListener('change', () => {
  _installOptional.clear();
  renderModuleChips();
});
['input', 'change'].forEach(ev => gid('cfg-partition').addEventListener(ev, () => _refreshGpuSuggestions()));
initCombobox('cfg-partition', _partitionOptions, true, null);
gid('cfg-partition').addEventListener('focus', retryPartitionOptions);
initCombobox('cfg-gpu', [], true, null);
gid('cfg-gpu').addEventListener('focus', retryGpuOptions);

/* ── Module chips ────────────────────────── */
function renderModuleChips() {
  const list = gid('cfg-modules-list');
  if (!list) return;

  // Required and optional overlays from the helper script — greyed out, not removable.
  // The #DEP: lines in the order written, required and optional together.
  const depLines = (selectedHelper?.dep_lines || []).map(l => ({ name: l.name, optional: !!l.optional }));
  const requiredResolved = depLines.filter(l => !l.optional).map(l => l.name);
  const optionalResolved = depLines.filter(l => l.optional).map(l => l.name);
  _syncProjectInfo(requiredResolved, optionalResolved);
  const requiredChips = depLines.map(l => l.optional ? _optionalChip(l.name) : _requiredChip(l.name)).join('');

  const userChips = selectedModules.map((m, i) =>
    '<div class="module-chip">' +
      '<span class="module-chip-name">' + escHtml(m.name) + '</span>' +
      '<button class="btn btn-ghost btn-sm btn-icon" onclick="removeModule(' + i + ')">' + iconSvg('close') + '</button>' +
    '</div>'
  ).join('');

  const extChips = selectedExternalOverlays.map((p, i) => {
    const label = p.split('/').pop();
    return '<div class="module-chip" title="' + escHtml(p) + '">' +
      iconSvg('draft') +
      '<span class="module-chip-name">' + escHtml(label) + '</span>' +
      '<button class="btn btn-ghost btn-sm btn-icon" onclick="removeExternalOverlay(' + i + ')">' + iconSvg('close') + '</button>' +
    '</div>';
  }).join('');

  list.innerHTML = requiredChips + userChips + extChips;
  renderStartPlan();
}

function removeModule(i) {
  selectedModules.splice(i, 1);
  renderModuleChips();
}

function removeExternalOverlay(i) {
  selectedExternalOverlays.splice(i, 1);
  renderModuleChips();
}
