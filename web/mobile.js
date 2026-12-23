/* Phone and touch layer. Loaded after the other scripts, it adds the elements
   mobile.css styles and wraps the functions whose behavior differs on a phone
   (under 600px wide) or with a finger pointer. */

const _phoneMq = matchMedia('(max-width:599px)');
const _touchMq = matchMedia('(pointer:coarse)');
const _railMq  = matchMedia('(min-width:600px) and (max-width:899px)');
const isPhone = () => _phoneMq.matches;
const isTouch = () => _touchMq.matches;

// _wrap replaces the global function name with make(original).
function _wrap(name, make) { window[name] = make(window[name]); }

function _el(tag, cls, html) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (html != null) e.innerHTML = html;
  return e;
}
function _button(cls, html, onClick) {
  const b = _el('button', cls, html);
  b.type = 'button';
  b.addEventListener('click', onClick);
  return b;
}

/* ── Action sheet ────────────────────────── */
// Icons the icon set lacks.
const _stroke = d => '<svg class="icon" viewBox="0 0 24 24" style="fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round" aria-hidden="true">' + d + '</svg>';
const _searchSvg = _stroke('<circle cx="10.5" cy="10.5" r="6"/><path d="M15 15l5 5"/>');
const _eyeSvg = _stroke('<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.500 12 18.5 2.5 12 2.5 12Z"/><circle cx="12" cy="12" r="3"/>');

// mSheet shows a title, optional text and grouped rows from the bottom of the
// screen. An item is {label, icon, fn, danger}; on: true or false draws a
// switch, and {choices: [{label, on, fn}]} a row of choices. '-' starts a group.
function mSheet(title, text, items) {
  const back = _el('div', 'm-sheet-back');
  const sheet = _el('div', 'm-sheet');
  const close = () => back.remove();
  const run = fn => () => { close(); if (fn) fn(); };
  const hdr = _el('div', 'm-sheet-hdr');
  const h = _el('h3'); h.textContent = title;
  const x = _button('btn btn-ghost btn-icon', iconSvg('close'), close);
  x.setAttribute('aria-label', 'Close');
  hdr.append(h, x);
  sheet.appendChild(hdr);
  if (text) { const t = _el('div', 'm-text'); t.textContent = text; sheet.appendChild(t); }
  let group = null;
  items.forEach(it => {
    if (it === '-') { group = null; return; }
    if (!group) group = sheet.appendChild(_el('div', 'm-group'));
    if (it.choices) {
      const seg = group.appendChild(_el('div', 'm-choices'));
      it.choices.forEach(c => seg.appendChild(_button(c.on ? 'on' : '', escHtml(c.label), run(c.fn))));
      return;
    }
    const sw = it.on === undefined ? '' : '<i class="m-switch' + (it.on ? ' on' : '') + '"></i>';
    group.appendChild(_button('m-row' + (it.danger ? ' m-danger' : ''),
      (it.icon || '') + '<span>' + escHtml(it.label) + '</span>' + sw, run(it.fn)));
  });
  back.appendChild(sheet);
  back.addEventListener('click', e => { e.stopPropagation(); if (e.target === back) close(); });
  document.body.appendChild(back);
}
function _copyText(s) { if (navigator.clipboard) navigator.clipboard.writeText(s).catch(() => {}); }
function _pathSheet(path) { mSheet('Full path', path, [{ label: 'Copy', icon: iconSvg('content_copy'), fn: () => _copyText(path) }]); }

/* ── Layout classes and sidebar ──────────── */
function _applyLayout() {
  const root = document.documentElement;
  // A change of layout takes effect at once; only the collapse button animates.
  root.classList.add('m-switching');
  requestAnimationFrame(() => requestAnimationFrame(() => root.classList.remove('m-switching')));
  root.classList.toggle('m-phone', isPhone());
  root.classList.toggle('m-touch', isTouch());
  // A window from 600px to 899px shows the icon rail, whatever was saved.
  gid('sidebar').classList.toggle('collapsed', !isPhone() && (_railMq.matches || sidebarCollapsed));
  _setRailOpen(false);
  if (selectedHelper) _applyStartLock();
}

// On the rail, the button at the top is a menu button: it lays the full sidebar
// over the page until a page is picked or something else is clicked.
function _setRailOpen(open) {
  const sb = gid('sidebar');
  sb.classList.toggle('m-rail-open', open);
  if (!_railMq.matches) { _updateCollapseTab(); return; }
  sb.classList.toggle('collapsed', !open);
  collapseTab.innerHTML = _stroke('<path d="M4 7h16M4 12h16M4 17h16"/>');
  collapseTab.title = open ? 'Close menu' : 'Open menu';
}
// Caught on the way down, so the saved sidebar choice is left alone.
collapseTab.addEventListener('click', e => {
  if (!_railMq.matches) return;
  e.stopImmediatePropagation();
  _setRailOpen(!gid('sidebar').classList.contains('m-rail-open'));
}, true);
document.addEventListener('click', e => {
  if (!gid('sidebar').classList.contains('m-rail-open')) return;
  if (!gid('sidebar').contains(e.target) || e.target.closest('.nav-item, .sb-btn[data-section]')) _setRailOpen(false);
});
document.addEventListener('keydown', e => {
  if (e.key === 'Escape' && gid('sidebar').classList.contains('m-rail-open')) _setRailOpen(false);
});
[_phoneMq, _touchMq, _railMq].forEach(mq => mq.addEventListener('change', () => {
  _applyLayout();
  renderFileTree();
  renderFileListing(_lastEntries, _lastTruncated);
}));

/* ── Page headers ────────────────────────── */
// On a phone a header keeps a search icon and a ⋯ menu of its buttons.
function _headerItems(section) {
  return Array.from(section.querySelectorAll('.s-header .btn-row .btn, .s-header > .btn:not(.m-back)'))
    .map(b => ({ label: b.textContent.trim(), icon: b.querySelector('svg')?.outerHTML, fn: () => b.click(), danger: b.classList.contains('btn-danger') }));
}
function _filesMenu() {
  const hidden = gid('show-hidden-files');
  const starred = fileBookmarks.some(b => b.path === currentPath);
  const sort = (key, label) => ({
    label: label + (fileSortKey === key ? (fileSortAsc ? ' ↑' : ' ↓') : ''),
    on: fileSortKey === key,
    fn: () => setFileSort(key),
  });
  const items = [
    { choices: [sort('name', 'Name'), sort('size', 'Size'), sort('modified', 'Date')] },
    { label: 'Show hidden files', icon: _eyeSvg, on: hidden.checked, fn: () => setShowHidden(!hidden.checked, true) },
    '-',
    { label: 'New folder', icon: iconSvg('create_new_folder'), fn: () => newFolder(currentPath, () => navigateFiles(currentPath)) },
    { label: 'Select all', icon: iconSvg('check'), fn: () => { _setSelectMode(true); ctxSelectAll(); _renderSelBar(); } },
    { label: 'Copy folder path', icon: iconSvg('content_copy'), fn: ctxCopyPath },
    { label: starred ? 'Remove bookmark' : 'Bookmark this folder', icon: iconSvg('star', null, starred), fn: () => toggleBookmark(currentPath) },
    '-',
  ];
  if ('webkitdirectory' in gid('upload-dir-input')) items.push({ label: 'Upload a folder…', icon: iconSvg('folder'), fn: () => gid('upload-dir-input').click() });
  items.push({ label: 'Refresh', icon: iconSvg('refresh'), fn: () => navigateFiles(currentPath) });
  mSheet('Files', '', items);
}
function _buildHeaders() {
  document.querySelectorAll('.section').forEach(section => {
    const header = section.querySelector('.s-header');
    const box = _el('div', 'm-hdr-btns');
    const search = section.querySelector('.s-header .search-wrap input') || section.querySelector('.h-search');
    if (search) {
      box.appendChild(_button('btn btn-ghost btn-icon', _searchSvg, () => {
        const open = section.classList.toggle('m-search');
        if (open) search.focus();
        else if (search.value) { search.value = ''; search.dispatchEvent(new Event('input')); }
      }));
      box.lastChild.setAttribute('aria-label', 'Search');
    }
    // Header buttons show as icons. Files, and a header with a destructive
    // action, keep them in a ⋯ menu, where each has its name.
    const files = section.id === 'sec-files';
    const items = files ? [] : _headerItems(section);
    const menu = files || items.some(item => item.danger || !item.icon);
    (menu ? [{ label: 'More', icon: iconSvg('more_vert') }] : items).forEach(item => {
      box.appendChild(_button('btn btn-ghost btn-icon', item.icon, e => {
        e.stopPropagation();
        if (item.fn) item.fn();
        else if (files) _filesMenu();
        else mSheet(section.querySelector('.s-title').textContent, '', _headerItems(section));
      }));
      box.lastChild.setAttribute('aria-label', item.label);
    });
    if (box.children.length) header.appendChild(box);
  });
}

/* ── Jobs ────────────────────────────────── */
// On a touch screen Stop asks in a dialog.
_wrap('stopJob', orig => async (id, btn) => {
  if ((isTouch() || isPhone()) && btn.dataset.confirm !== '1') {
    const job = allJobs.find(x => x.id === id);
    if (!(await askConfirm('Stop ' + (job ? job.name : id) + '?', { title: 'Stop helper', okLabel: 'Stop', danger: true }))) return;
    btn.dataset.confirm = '1';
  }
  return orig(id, btn);
});
_wrap('removeHistoryEntry', orig => async (ev, id, btn) => {
  if ((isTouch() || isPhone()) && btn && btn.dataset.confirm !== '1') {
    if (ev) { ev.preventDefault(); ev.stopPropagation(); }
    if (!(await askConfirm('Remove this entry from history?', { title: 'Remove entry', okLabel: 'Remove', danger: true }))) return;
    btn.dataset.confirm = '1';
  }
  return orig(ev, id, btn);
});

/* ── Job page ────────────────────────────── */
function _buildDetail() {
  const tab = _el('div', 'd-tab m-only', 'Info');
  tab.dataset.dtab = 'info';
  tab.addEventListener('click', () => switchDetailTab('info'));
  document.querySelector('.d-tabs').appendChild(tab);
  const rm = _button('btn btn-sm m-only m-remove', iconSvg('delete') + 'Remove', async () => {
    const id = detailJobId;
    await removeHistoryEntry(null, id, document.createElement('button'));
  });
  document.querySelector('#detail .d-footer .btn-row').prepend(rm);
  const access = _el('div', 'm-only m-access');
  access.id = 'm-access';
  document.querySelector('.d-header').after(access);
  document.querySelector('.d-header .btn').addEventListener('click', () => gid('detail').classList.remove('m-info'));
}
_wrap('switchDetailTab', orig => tab => {
  const info = tab === 'info' && isPhone();
  gid('detail').classList.toggle('m-info', info);
  if (!info) return orig(tab === 'info' ? 'messages' : tab);
  detailTabActive = 'info';
  document.querySelectorAll('.d-tab').forEach(t => t.classList.toggle('active', t.dataset.dtab === 'info'));
  if (detailSSE) { detailSSE.close(); detailSSE = null; }
  gid('d-tab-content').innerHTML = '';
});
_wrap('renderDetail', orig => job => {
  orig(job);
  const url = isActiveHistoryStatus(job.status) ? fullURL(job.access_url || job.external_url) : '';
  const access = gid('m-access');
  const html = url ? '<a class="jc-link" href="' + escHtml(goURL(url)) + '" target="_blank"><span class="jc-link-text">' + escHtml(url) + '</span><span class="jc-link-ext">↗</span></a>' +
    '<button class="btn" aria-label="Copy link" onclick="copyStr(' + jsArg(url) + ',this)">' + iconSvg('content_copy') + '</button>' : '';
  if (access.innerHTML !== html) access.innerHTML = html;
  document.querySelector('.m-remove').hidden = isActiveHistoryStatus(job.status);
});

/* ── Start ───────────────────────────────── */
function _showForm(on) { gid('sec-start').classList.toggle('m-form', on); }
_wrap('queueStartSelection', orig => (name, overrides) => { _showForm(true); return orig(name, overrides); });

function _set(el, text) { if (el.textContent !== text) el.textContent = text; }
const _base = p => String(p).replace(/\/+$/, '').split('/').pop();
// The header names the helper, so on a phone the button is short and the
// reason it cannot start sits above it.
_wrap('_startBtnHtml', orig => () => {
  if (!isPhone()) return orig();
  const label = _singletonRunning() ? 'Already running' : _needsHostName() ? srvPathNote : 'Start';
  return iconSvg('play_arrow') + ' ' + escHtml(label);
});

function _buildStart() {
  const panel = gid('config-panel');
  const grid = panel.querySelector('.form-grid');
  const res = _button('m-summary', '<b>Resources</b><span></span>▾', () => {
    res.lastChild.textContent = grid.classList.toggle('m-open') ? '▴' : '▾';
  });
  grid.before(res);
  // Beside a path box on a phone, these buttons are icons.
  [['cfg-cwd-browse-btn', 'folder'], ['cfg-overlay-browse-btn', 'folder'], ['ov-clear-btn', 'close']].forEach(([id, icon]) => {
    const btn = gid(id);
    const text = btn.textContent.trim();
    btn.setAttribute('aria-label', text);
    btn.innerHTML = '<span class="m-ico">' + iconSvg(icon) + '</span><span class="m-txt">' + text + '</span>';
  });
  const reason = _el('div', 'm-reason');
  panel.querySelector('.form-actions').prepend(reason);
  const back = _button('btn btn-ghost btn-icon m-only m-back', iconSvg('chevron_left'), () => _showForm(false));
  back.setAttribute('aria-label', 'Back to helpers');
  gid('sec-start').querySelector('.s-header').prepend(back);

  gid('helper-list').addEventListener('click', e => {
    if (e.target.closest('.h-item') && !e.target.closest('.h-item-star')) _showForm(true);
  });

  const val = id => gid(id).value || gid(id).placeholder;
  const update = () => {
    // Only the phone's form takes the helper's name as the page title.
    const sec = gid('sec-start');
    _set(sec.querySelector('.s-title'), isPhone() && selectedHelper && sec.classList.contains('m-form') ? selectedHelper.name : 'Start Helper');
    if (!isPhone() || !selectedHelper) return;
    const cpu = val('cfg-cpu'), mem = val('cfg-mem'), wall = val('cfg-wall');
    _set(res.querySelector('span'), [cpu && cpu + ' CPU', mem && mem + ' GiB', wall && wall + ' h'].filter(Boolean).join(' · '));
    const overlay = gid('cfg-overlay').value;
    const btn = gid('start-btn');
    let why = '';
    if (btn.disabled && !_startBusy) {
      if (btn.parentElement.title) why = btn.parentElement.title;
      else if (selectedHelper.env_required && !overlay) why = 'Choose an environment overlay to start.';
      else if (_slotsBlocked) why = 'A required slot is not available on this distro.';
      else if (_formOpen) why = 'Close the overlay form to start.';
    }
    _set(reason, why);
  };
  setInterval(update, 400);
}

/* ── Picker for combo boxes (phone) ──────── */
function _fieldTitle(input) {
  const field = input.closest('.field');
  if (field) return field.querySelector('.field-label').textContent;
  const cell = input.closest('.param-cell');
  if (cell) {
    const desc = cell.querySelector('.param-desc');
    return desc && desc.textContent.length < 30 ? desc.textContent : cell.previousElementSibling.textContent;
  }
  return 'Choose';
}
// mPick shows the combo box's options full screen under a box that filters
// them. Where other values are accepted, the typed one can be used.
function mPick(input) {
  const { options, isOpen, onChange } = input._combo;
  const page = _el('div', 'm-picker');
  const hdr = _el('div', 'm-picker-hdr');
  const title = _el('span'); title.textContent = _fieldTitle(input);
  hdr.append(title, _button('btn btn-ghost btn-icon', iconSvg('close'), () => page.remove()));
  const box = _el('input', 'field-input');
  box.placeholder = isOpen ? 'Search or type…' : 'Search…';
  box.autocomplete = 'off';
  const list = _el('div', 'm-picker-list');
  const pick = o => {
    page.remove();
    input.value = o.value;
    input.dataset.value = o.value;
    if (o.set && gid(o.set.id)) {
      const other = gid(o.set.id);
      other.value = o.set.value;
      other.dataset.value = o.set.value;
      other.dispatchEvent(new Event('change'));
    }
    input.dispatchEvent(new Event('input'));
    input.dispatchEvent(new Event('change'));
    input.dispatchEvent(new Event('blur'));
    if (onChange) onChange();
  };
  const row = (label, hint, o, cls) => {
    const b = _button('m-opt' + (cls || ''), '<span>' + escHtml(label) + '</span>' +
      (hint ? '<span class="combo-hint">' + escHtml(hint) + '</span>' : ''), () => pick(o));
    list.appendChild(b);
  };
  const render = () => {
    const typed = box.value.trim();
    const all = options.map(o => typeof o === 'string' ? { value: o } : o);
    const shown = all.filter(o => (o.value + ' ' + (o.hint || '')).toLowerCase().includes(typed.toLowerCase()));
    list.innerHTML = '';
    if (isOpen && typed && !all.some(o => o.value === typed)) row('Use “' + typed + '”', '', { value: typed });
    if (!typed && input.value) row('Clear', input.placeholder, { value: '' });
    shown.forEach(o => row(o.value, o.hint, o, (o.value === input.value ? ' chosen' : '') + (o.dim ? ' combo-dim' : '')));
    if (!list.children.length) list.innerHTML = '<div class="modal-empty">No matches</div>';
  };
  box.addEventListener('input', render);
  render();
  page.append(hdr, box, list);
  page.addEventListener('click', e => e.stopPropagation());
  document.body.appendChild(page);
}
['mousedown', 'click'].forEach(type => document.addEventListener(type, e => {
  const input = e.target.closest && e.target.closest('.combo-input');
  if (!isPhone() || !input || !input._combo || input.disabled) return;
  e.preventDefault(); // keeps the keyboard down
  if (type === 'click') mPick(input);
}, true));

/* ── Overlays ────────────────────────────── */
function _buildOverlays() {
  gid('ov-tbody').addEventListener('click', e => {
    const tr = e.target.closest('tr');
    const tail = tr && tr.querySelector('.path-tail');
    if (!isPhone() || !tail) return;
    const o = allOverlays.find(x => x.path === tail.title);
    if (!o) return;
    const items = [{ label: 'Copy path', icon: iconSvg('content_copy'), fn: () => _copyText(o.path) }];
    if (!o.protected) items.push('-', { label: 'Delete', icon: iconSvg('delete'), danger: true, fn: () => deleteOverlay(o.path, o.name) });
    mSheet(o.name, [o.description, [o.type, o.layer, fmtSize(o.size)].filter(Boolean).join(' · '), o.path,
      o.protected ? 'Cannot be deleted: ' + o.protected : ''].filter(Boolean).join('\n'), items);
  });
}

/* ── History ─────────────────────────────── */
let _histStatus = '';
function _filterStatus() {
  document.querySelectorAll('#hist-tbody tr[data-id]').forEach(tr => {
    const badge = tr.querySelector('.badge');
    tr.classList.toggle('m-off', !!_histStatus && badge.textContent !== _histStatus);
    // A run that has not ended has no time to show.
    tr.cells[4].classList.toggle('m-none', tr.cells[4].textContent.trim() === '—');
  });
}
_wrap('renderHistory', orig => filter => {
  orig(filter);
  if (_histStatus && historyHasMore()) loadAllHistory();
  _filterStatus();
});
function _buildHistory() {
  const chips = _el('div', 'm-chips');
  [['', 'All'], ['running', 'Running'], ['done', 'Done'], ['failed', 'Failed'], ['cancelled', 'Cancelled']].forEach(([status, label]) => {
    const b = _button('btn btn-sm' + (status ? '' : ' on'), label, () => {
      _histStatus = status;
      chips.querySelectorAll('.btn').forEach(x => x.classList.toggle('on', x === b));
      renderHistory(gid('hist-search').value);
    });
    chips.appendChild(b);
  });
  gid('sec-history').querySelector('.tbl-wrap').before(chips);
}

/* ── Files ───────────────────────────────── */
let _selMode = false;
let _selBar = null;
function _setSelectMode(on) {
  _selMode = on;
  if (!on) clearFileSelection();
  _renderSelBar();
}
function _renderSelBar() {
  if (!_selBar) return;
  _selBar.hidden = !_selMode;
  document.body.classList.toggle('m-selecting', _selMode);
  _selBar.querySelector('.m-selbar-top span').textContent = _selected.size + ' selected';
  const all = !!_visEntries.length && _selected.size === _visEntries.length;
  _selBar.querySelector('.m-selall').textContent = all ? 'Select none' : 'Select all';
  _selBar.querySelectorAll('.m-selact').forEach(b => { b.disabled = !_selected.size; });
}
_wrap('renderFileListing', orig => (entries, truncated) => {
  orig(entries, truncated);
  if (_selMode) _renderSelBar();
});
// While selecting, a tap off the rows keeps what is selected.
_wrap('clearFileSelection', orig => () => { if (!_selMode) orig(); });
function _toggleSelected(i) {
  const e = _visEntries[i];
  if (!e) return;
  if (_selected.has(e.path)) _selected.delete(e.path); else _selected.add(e.path);
  _selAnchor = i;
  _applySelection();
  _renderSelBar(); // select mode lasts until Done, even with nothing selected
}
_wrap('onRowClick', orig => (ev, i) => {
  if (!isTouch() || ev.shiftKey || ev.ctrlKey || ev.metaKey) return orig(ev, i);
  closeRowMenu();
  openEntry(i);
});
_wrap('openEntry', orig => i => {
  if (isTouch() && _selMode) return _toggleSelected(i);
  return orig(i);
});
// A long press selects on a touch screen; its context menu is not shown.
_wrap('onRowContext', orig => (ev, i) => {
  if (!isTouch()) return orig(ev, i);
  ev.preventDefault();
  ev.stopPropagation();
});
_wrap('navigateFiles', orig => path => {
  if (path !== currentPath && _selMode) _setSelectMode(false);
  gid('file-tree').classList.remove('m-open');
  return orig(path);
});

function _entryInfo(e) {
  mSheet(e.name, [
    e.path,
    e.is_dir ? 'Folder' : fmtSize(e.size),
    'Modified ' + fmtDate(e.modified_at),
    e.mode ? _permsTitle(e) : '',
  ].filter(Boolean).join('\n'), [{ label: 'Copy path', icon: iconSvg('content_copy'), fn: () => _copyText(e.path) }]);
}
function mInfo() { const sel = _selectedEntries(); if (sel.length === 1) _entryInfo(sel[0]); }
function mSelect() { _setSelectMode(true); }
_wrap('_menuHtml', orig => sel => {
  let html = orig(sel);
  if (!isTouch() && !isPhone()) return html;
  const item = (icon, label, fn) => '<div class="row-menu-item" onclick="closeRowMenu();' + fn + '">' + iconSvg(icon) + ' ' + label + '</div>';
  const added = (sel.length === 1 ? item('info', 'Info', 'mInfo()') : '') + item('check', 'Select', 'mSelect()');
  const at = html.lastIndexOf('<div class="row-menu-sep"></div>'); // Delete stays last
  return html.slice(0, at) + added + html.slice(at);
});

// A long name keeps its end: the middle is cut.
function _cutNames() {
  if (isPhone()) return;
  document.querySelectorAll('#file-tbody .file-name').forEach(span => {
    const text = span.lastChild;
    const name = text && text.nodeType === 3 ? text.textContent.replace(/^ /, '') : '';
    if (name.length < 24) return;
    const head = _el('span', 'fn-head'), tail = _el('span', 'fn-tail');
    head.textContent = name.slice(0, -10);
    tail.textContent = name.slice(-10);
    text.remove();
    span.append(head, tail);
    span.title = name + '\n' + span.title;
  });
}
_wrap('renderFileListing', orig => (entries, truncated) => {
  orig(entries, truncated);
  _cutNames();
  _renderSelBar();
});

async function _moveBookmark(i, by) {
  const next = fileBookmarks.slice();
  const [b] = next.splice(i, 1);
  next.splice(i + by, 0, b);
  fileBookmarks = next;
  renderFileTree();
  try {
    const r = await fetch('api/fs/bookmarks', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ paths: next.map(x => x.path) })
    });
    if (!r.ok) throw new Error((await r.text()).trim());
    fileBookmarks = (await r.json()) || [];
  } catch (err) {
    showProgressError('Reorder bookmarks', String(err.message || err));
    _bookmarksLoaded = false;
    await loadFileBookmarks();
    return;
  }
  renderFileTree();
}
// By touch or on a phone, a bookmark is dragged by its handle and removed with
// its ✕. The arrow keys on the handle move it too.
function _dragBookmark(e, row, i) {
  const rows = Array.from(document.querySelectorAll('#file-tree .tree-item-bm'));
  const handle = e.currentTarget;
  const others = rows.filter(r => r !== row);
  // Positions are read once: a shifted row reports where it was moved to.
  const boxes = rows.map(r => r.getBoundingClientRect());
  const middles = boxes.filter((_, n) => n !== i).map(b => b.top + b.height / 2);
  const step = boxes[i].height;
  const startY = e.clientY;
  let to = i;
  const move = ev => {
    // The row follows the pointer, within the list.
    const dy = Math.max(boxes[0].top - boxes[i].top,
      Math.min(ev.clientY - startY, boxes[boxes.length - 1].bottom - boxes[i].bottom));
    row.style.transform = 'translateY(' + dy + 'px)';
    // Its leading edge passing another row's middle takes that row's place, and
    // the rows in between make room.
    to = middles.filter((m, n) => (n < i ? boxes[i].top : boxes[i].bottom) + dy > m).length;
    others.forEach((r, n) => {
      const shift = n >= i && n < to ? -step : n < i && n >= to ? step : 0;
      r.style.transform = shift ? 'translateY(' + shift + 'px)' : '';
    });
  };
  const end = ev => {
    handle.removeEventListener('pointermove', move);
    handle.removeEventListener('pointerup', end);
    handle.removeEventListener('pointercancel', end);
    row.classList.remove('dragging');
    rows.forEach(r => { r.style.transform = ''; r.classList.remove('m-shift'); });
    if (ev.type === 'pointerup' && to !== i) _moveBookmark(i, to - i);
  };
  e.preventDefault();
  handle.setPointerCapture(e.pointerId);
  row.classList.add('dragging');
  others.forEach(r => r.classList.add('m-shift'));
  handle.addEventListener('pointermove', move);
  handle.addEventListener('pointerup', end);
  handle.addEventListener('pointercancel', end);
}
// The first tap on ✕ turns it into a red Remove for three seconds; a second
// tap removes the bookmark.
function _armRemove(btn, path) {
  let timer = null;
  const cross = btn.innerHTML;
  const reset = () => { timer = null; btn.classList.remove('m-armed'); btn.innerHTML = cross; };
  btn.onclick = e => {
    e.stopPropagation();
    if (timer) { clearTimeout(timer); toggleBookmark(path); return; }
    btn.classList.add('m-armed');
    btn.textContent = 'Remove';
    timer = setTimeout(reset, 3000);
  };
}
_wrap('renderFileTree', orig => () => {
  orig();
  if (!isTouch() && !isPhone()) return;
  const rows = document.querySelectorAll('#file-tree .tree-item-bm');
  rows.forEach((row, i) => {
    row.draggable = false;
    _armRemove(row.querySelector('.tree-item-remove'), row.dataset.path);
    if (rows.length < 2) return;
    const handle = _button('btn btn-ghost btn-icon m-drag', _stroke('<path d="M5 9h14M5 15h14"/>'), e => e.stopPropagation());
    handle.setAttribute('aria-label', 'Move bookmark');
    handle.addEventListener('pointerdown', e => _dragBookmark(e, row, i));
    handle.addEventListener('keydown', e => {
      const by = e.key === 'ArrowUp' ? -1 : e.key === 'ArrowDown' ? 1 : 0;
      if (!by || i + by < 0 || i + by >= rows.length) return;
      e.preventDefault();
      _moveBookmark(i, by);
    });
    row.prepend(handle);
  });
});

function _buildFiles() {
  const tree = gid('file-tree');
  const places = _button('btn btn-ghost btn-icon m-only m-places', iconSvg('menu_book'), e => {
    e.stopPropagation();
    tree.classList.toggle('m-open');
  });
  places.setAttribute('aria-label', 'Bookmarks');
  document.querySelector('.file-toolbar').prepend(places);
  document.addEventListener('click', e => { if (!tree.contains(e.target)) tree.classList.remove('m-open'); });
  tree.addEventListener('click', e => { if (e.target.closest('.tree-item') && !e.target.closest('.btn')) tree.classList.remove('m-open'); });

  _selBar = _el('div', 'm-selbar');
  const top = _el('div', 'm-selbar-top', '<span></span>');
  top.append(
    _button('btn btn-ghost m-selall', 'Select all', e => {
      e.stopPropagation();
      if (_selected.size === _visEntries.length) { _selected = new Set(); _applySelection(); }
      else ctxSelectAll();
      _renderSelBar();
    }),
    _button('btn btn-ghost m-invert', 'Invert', e => {
      e.stopPropagation();
      _selected = new Set(_visEntries.filter(en => !_selected.has(en.path)).map(en => en.path));
      _applySelection();
      _renderSelBar();
    }),
    _button('btn', 'Done', () => _setSelectMode(false)));
  const action = (icon, label, fn, cls) => {
    const b = _button('m-selact' + (cls || ''), iconSvg(icon) + '<span>' + label + '</span>', fn);
    b.type = 'button';
    return b;
  };
  const acts = _el('div', 'm-selbar-acts');
  acts.append(
    action('content_copy', 'Copy', () => { ctxCopy(); _setSelectMode(false); }),
    action('content_cut', 'Cut', () => { ctxCut(); _setSelectMode(false); }),
    action('download', 'Download', () => ctxDownload()),
    action('delete', 'Delete', () => ctxDelete(), ' m-danger'),
    action('more_vert', 'More', async e => {
      e.stopPropagation();
      const at = { top: e.clientY, above: e.clientY, left: 0 };
      await _validateClipboard();
      _openRowMenu(at, '');
    }));
  _selBar.append(top, acts);
  _selBar.hidden = true;
  gid('clip-bar').before(_selBar);
  gid('clip-bar').querySelector('button').before(_button('btn btn-primary btn-sm m-only m-paste', 'Paste', ctxPaste));

  let timer = null, start = null, pressed = false;
  const wrap = gid('file-list-wrap');
  const cancel = () => { clearTimeout(timer); timer = null; };
  wrap.addEventListener('pointerdown', e => {
    pressed = false;
    const tr = e.target.closest('tr[data-idx]');
    if (!isTouch() || !tr || e.target.closest('button')) return;
    start = { x: e.clientX, y: e.clientY };
    timer = setTimeout(() => {
      pressed = true;
      _selMode = true;
      _toggleSelected(+tr.dataset.idx);
    }, 500);
  });
  wrap.addEventListener('pointermove', e => {
    if (timer && Math.hypot(e.clientX - start.x, e.clientY - start.y) > 10) cancel();
  });
  ['pointerup', 'pointercancel', 'scroll'].forEach(t => wrap.addEventListener(t, cancel));
  // The click that ends a long press is not a tap.
  wrap.addEventListener('click', e => {
    if (pressed) { pressed = false; e.stopPropagation(); e.preventDefault(); }
  }, true);
}

/* ── Helper manager ──────────────────────── */
_wrap('hmRender', orig => () => {
  orig();
  if (!_hm) return;
  const outdated = _hm.installed.reduce((n, g) => n + g.scripts.filter(s => s.newer).length, 0);
  const all = gid('hm-upgrade-all');
  all.textContent = 'Upgrade all';
  // An offered helper with a newer version is upgraded from its own row.
  gid('hm-available-list').querySelectorAll('.modal-row').forEach((row, i) => {
    const offer = _hmShownAvail[i];
    if (_hmOfferState(offer) !== 'newer') return;
    const layer = gid('hm-layer').value || _hm.default_layer || '';
    row.querySelector('.modal-row-size').hidden = true;
    row.appendChild(_button('btn btn-sm btn-primary m-upgrade', 'Upgrade', () =>
      hmPost('Upgrading ' + offer.name, 'api/helpers/upgrade', { names: [offer.name], layer: _hmLayerArg(layer) })));
  });
  if (!isPhone()) return;
  gid('hm-tab-installed-btn').innerHTML = 'Installed' + (outdated ? '<u>' + outdated + '</u>' : '');
  if (outdated) all.textContent = 'Upgrade all (' + outdated + ')';
  gid('hm-installed-list').querySelectorAll('.modal-row').forEach((row, i) => {
    const hidden = row.querySelector('.badge[title]');
    // A hidden copy is a dimmed row; a tap on it says why.
    if (hidden) {
      row.classList.add('m-hidden-copy');
      row.onclick = e => { if (!e.target.closest('button')) mSheet(_hmShownInstalled[i].script.name, 'Hidden: ' + hidden.title, []); };
    }
  });
});

/* ── Progress strip ──────────────────────── */
// Two or more tasks fold into one line on a phone.
function _buildProgress() {
  const app = gid('app'), stack = gid('prog-stack');
  let open = false;
  const strip = _button('btn m-prog', '', () => { open = !open; update(); });
  app.appendChild(strip);
  function update() {
    const n = stack.children.length;
    const many = n > 1;
    if (!many) open = false;
    strip.hidden = !many;
    const running = stack.querySelectorAll('.prog-pill:not(.finished)').length;
    _set(strip, n + ' tasks' + (running ? ' · ' + running + ' running' : '') + (open ? ' ▾' : ' ▴'));
    app.classList.toggle('m-prog-closed', many && !open);
    app.classList.toggle('m-prog-open', many && open);
  }
  new MutationObserver(update).observe(stack, { childList: true, subtree: true, attributes: true, attributeFilter: ['class'] });
  update();
}

/* ── More page ───────────────────────────── */
function _buildMore() {
  const card = _el('div', 'settings-card m-only', '<div class="sc-title">Appearance</div>');
  const label = () => document.querySelector('#theme-toggle .sb-btn-label').textContent;
  // The button shows the sidebar's theme icon and name.
  const theme = _button('btn m-theme', '', () => { toggleTheme(); show(); });
  const show = () => { theme.innerHTML = gid('theme-icon').innerHTML + '<span>' + escHtml(label()) + '</span>'; };
  show();
  card.appendChild(theme);
  gid('sec-settings').querySelector('.settings-card').before(card);
}

// On a touch screen a tap on a cut-off path shows it in full.
document.addEventListener('click', e => {
  const tail = e.target.closest && e.target.closest('#detail .path-tail, #config-panel .path-tail');
  if (!isTouch() || !tail || !tail.title) return;
  e.stopPropagation();
  _pathSheet(tail.title);
}, true);

// On a phone or a touch screen a tap anywhere on an inline code box copies it.
document.addEventListener('click', e => {
  const chunk = e.target.closest && e.target.closest('.code-chunk:not(.block)');
  if ((!isTouch() && !isPhone()) || !chunk || e.target.closest('button')) return;
  chunk.querySelector('button')?.click();
});

_buildHeaders();
_buildDetail();
_buildStart();
_buildOverlays();
_buildHistory();
_buildFiles();
_buildProgress();
_buildMore();
_applyLayout();
if (location.hash.startsWith('#start/')) _showForm(true);
