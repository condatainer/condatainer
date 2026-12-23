/* ── Overlays section ────────────────────── */
// ensureOverlaysLoaded fills allOverlays once, for callers that match names
// against it before the Overlays section has been opened, such as a rerun from
// the History page. Concurrent callers share one request.
let _overlaysLoading = null;
function ensureOverlaysLoaded() {
  if (allOverlays.length) return Promise.resolve();
  if (!_overlaysLoading) _overlaysLoading = loadOverlays().finally(() => { _overlaysLoading = null; });
  return _overlaysLoading;
}

async function loadOverlays() {
  try {
    const r = await fetch('api/overlays');
    allOverlays = (await r.json()) || [];
  } catch { allOverlays = []; }
  renderOverlays(gid('ov-search').value);
}

// renderOverlays renders the .sqf overlay table, keeping only entries whose
// name matches every whitespace-separated term of filter.
//
// The filter is on format, the file's container format. type is what the payload
// is — app, data, os — and is shown as its own column.
function renderOverlays(filter) {
  const terms = searchTerms(filter);
  const q     = terms.length;
  const sqfs  = allOverlays.filter(o => o.format === 'sqf');
  const rows  = q ? sqfs.filter(o => matchesAllTerms(o.name, terms)) : sqfs;
  const tbody = gid('ov-tbody');
  if (!rows.length) {
    tbody.innerHTML = '<tr><td colspan="6" class="td-empty">' +
      (q ? 'No matches.' : 'No module overlays found.') + '</td></tr>';
    return;
  }
  tbody.innerHTML = rows.map(o =>
    '<tr' + (o.description ? ' title="' + escHtml(o.description) + '"' : '') + '>' +
      '<td class="td-name">' + _ovName(o.name) + '</td>' +
      '<td class="td-muted td-fit">' + escHtml(o.type || '') + '</td>' +
      '<td class="td-muted td-fit">' + escHtml(o.layer || '') + '</td>' +
      '<td class="td-muted td-fit">' + fmtSize(o.size) + '</td>' +
      '<td class="mono path-cell td-muted">' + pathTailHtml(o.path) + '</td>' +
      '<td class="td-nowrap td-fit">' +
        '<button class="btn btn-sm btn-flat btn-icon" onclick="copyStr(' + jsArg(o.path) + ',this)" title="Copy path: ' + escHtml(o.path) + '">' + iconSvg('content_copy') + '</button>' +
        (o.protected
          ? ' <span title="' + escHtml(o.protected) + '"><button class="btn btn-sm btn-flat btn-icon btn-icon-danger" disabled>' + iconSvg('delete') + '</button></span>'
          : ' <button class="btn btn-sm btn-flat btn-icon btn-icon-danger" onclick="deleteOverlay(' + jsArg(o.path) + ',' + jsArg(o.name) + ')" title="Delete overlay">' + iconSvg('delete') + '</button>') +
      '</td>' +
    '</tr>'
  ).join('');
}

// deleteOverlay confirms, then removes an installed overlay via POST /api/remove.
async function deleteOverlay(path, name) {
  const ok = await askConfirm('Delete overlay "' + name + '"? This cannot be undone.',
    { title: 'Delete overlay', okLabel: 'Delete', danger: true });
  if (!ok) return;
  let r;
  try {
    r = await fetch('api/remove', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path }),
    });
  } catch (e) { showProgressError('Delete ' + name, String(e)); return; }
  if (!r.ok) { showProgressError('Delete ' + name, await r.text()); return; }
  loadOverlays();
}

function _addModuleOverlay(path) {
  const entry = allOverlays.find(o => o.path === path);
  if (entry && !selectedModules.find(m => m.path === path)) {
    selectedModules.push(entry);
    renderModuleChips();
  }
}

/* ── Overlay Picker Modal ────────────────── */
let _opFileController = null;

function openOverlayPicker(type) {
  opTargetType = type;
  gid('op-app-search').value = '';
  filterAppOverlays('');
  if (!allOverlays.length) loadOverlays().then(() => filterAppOverlays(gid('op-app-search').value));
  gid('op-tab-project-btn').style.display = _projectInfo?.root ? '' : 'none';
  opSwitchTab('module');
  gid('op-modal').classList.add('open');
}

function opSwitchTab(tab) {
  ['module', 'project', 'file'].forEach(t => {
    gid('op-tab-' + t + '-btn').classList.toggle('active', t === tab);
    gid('op-tab-' + (t === 'module' ? 'app' : t)).classList.toggle('active', t === tab);
  });
  if (tab === 'project') loadProjectPins();
  if (tab === 'file') opFileNavigate(gid('cfg-cwd')?.value || srvScratch || srvHome || '/');
}

async function loadProjectPins() {
  const list = gid('op-project-list');
  list.innerHTML = '<div class="modal-empty">Loading…</div>';
  let pins = [];
  try {
    pins = (await fetch('api/project/pins?cwd=' + encodeURIComponent(gid('cfg-cwd')?.value || '')).then(r => r.json())) || [];
  } catch { /* shown as empty */ }
  list.innerHTML = pins.length
    ? pins.map(p =>
        '<div class="modal-row" onclick="selectPinnedOverlay(' + jsArg(p.path) + ',' + jsArg(p.name) + ')">' +
          '<span class="modal-row-icon">' + iconSvg('hexagon') + '</span>' +
          '<span class="modal-row-name fw-bold">' + escHtml(p.name) + '<span class="td-muted">@' + escHtml(p.ident) + '</span></span>' +
          '<span class="modal-row-sel"><button class="btn btn-sm btn-primary">Select</button></span>' +
        '</div>'
      ).join('')
    : '<div class="modal-empty">No pinned overlays available here.</div>';
}

function selectPinnedOverlay(path, name) {
  if (!selectedModules.find(m => m.path === path)) {
    selectedModules.push({ name, path });
    renderModuleChips();
  }
  closeModal('op-modal');
}

// _ovName is an overlay name that wraps after a slash when it is too long.
function _ovName(name) { return escHtml(name).replace(/\//g, '/<wbr>'); }

function filterAppOverlays(q) {
  const sqfOvs = allOverlays;
  const terms  = searchTerms(q);
  const hits   = terms.length ? sqfOvs.filter(o => matchesAllTerms(o.name, terms)) : sqfOvs;
  gid('op-app-list').innerHTML = hits.length
    ? hits.map(o =>
        '<div class="modal-row" onclick="selectOverlay(' + jsArg(o.path) + ')">' +
          '<span class="modal-row-icon">' + iconSvg('hexagon') + '</span>' +
          '<span class="modal-row-name fw-bold">' + _ovName(o.name) + '</span>' +
          '<span class="modal-row-size">' + fmtSize(o.size) + '</span>' +
          '<span class="modal-row-sel"><button class="btn btn-sm btn-primary">Select</button></span>' +
        '</div>'
      ).join('')
    : '<div class="modal-empty">' +
        (q ? 'No matches.' : 'No .sqf overlays found.') + '</div>';
}

async function opFileNavigate(path) {
  if (_opFileController) _opFileController.abort();
  _opFileController = new AbortController();
  const url = path ? 'api/fs?path=' + encodeURIComponent(path) : 'api/fs';
  try {
    const r       = await fetch(url, { signal: _opFileController.signal });
    const entries = (await r.json()) || [];
    const curPath = entries.length > 0 ? entries[0].path.replace(/\/[^/]+$/, '') || '/' : (path || '/');
    _renderBreadcrumb('op-file-bc', curPath, 'opFileNavigate');
    const dirs  = entries.filter(e =>  e.is_dir && !e.name.startsWith('.'));
    const files = entries.filter(e => !e.is_dir && e.name.endsWith('.sqf'));
    gid('op-file-list').innerHTML =
      dirs.map(d =>
        '<div class="modal-row" onclick="opFileNavigate(' + jsArg(d.path) + ')">' +
          '<span class="modal-row-icon">' + iconSvg('folder', 'icon-folder', true) + '</span>' +
          '<span class="modal-row-name">' + escHtml(d.name) + '</span>' +
          '<span class="modal-row-sel">' + iconSvg('chevron_right') + '</span>' +
        '</div>'
      ).join('') +
      (files.length
        ? files.map(f =>
            '<div class="modal-row" onclick="selectExternalOverlay(' + jsArg(f.path) + ')">' +
              '<span class="modal-row-icon">' + iconSvg('draft') + '</span>' +
              '<span class="modal-row-name">' + escHtml(f.name) + '</span>' +
              '<span class="modal-row-size">' + fmtSize(f.size) + '</span>' +
              '<span class="modal-row-sel"><button class="btn btn-sm btn-primary" onclick="event.stopPropagation();selectExternalOverlay(' + jsArg(f.path) + ')">Select</button></span>' +
            '</div>'
          ).join('')
        : (!dirs.length ? '<div class="modal-empty">No .sqf files here.</div>' : ''));
  } catch(err) {
    if (err.name === 'AbortError') return;
    gid('op-file-list').innerHTML = '<div class="modal-error">Error loading directory.</div>';
  }
}

function selectOverlay(path) {
  _addModuleOverlay(path);
  closeModal('op-modal');
}

function selectExternalOverlay(path) {
  _addExternalOverlay(path);
  closeModal('op-modal');
}
