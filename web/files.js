/* ── Files section ───────────────────────── */
let _navController  = null; // AbortController for the in-flight navigateFiles request
let _permShown = { mode: true, owner: true }; // which permission columns fit; set by _fitPermCols
let showHiddenFiles = localStorage.getItem('showHiddenFiles') === 'true';
if (showHiddenFiles) { const cb = gid('show-hidden-files'); if (cb) cb.checked = true; }

async function navigateFiles(path) {
  if (_navController) _navController.abort();
  _navController = new AbortController();
  const url = path ? 'api/fs?path=' + encodeURIComponent(path) : 'api/fs';
  // listing a big directory on a network filesystem can take a while —
  // show feedback instead of a frozen listing (only when it's actually slow)
  const slowTimer = setTimeout(() => {
    gid('file-tbody').innerHTML = '<tr><td colspan="' + _colCount() + '" class="td-empty">Loading…</td></tr>';
  }, 300);
  try {
    const r = await fetch(url, { signal: _navController.signal });
    if (!r.ok) {
      clearTimeout(slowTimer);
      const msg = (await r.text()).trim();
      gid('file-tbody').innerHTML =
        '<tr><td colspan="' + _colCount() + '" class="td-error">' + escHtml(msg || 'Error loading path.') + '</td></tr>';
      renderFileTree();
      updateBookmarkStarBtn();
      return;
    }
    const entries = (await r.json()) || [];
    clearTimeout(slowTimer);
    const truncated = r.headers.get('X-FS-Truncated') === 'true';
    // Resolve actual path from first entry's parent (API returns full paths)
    const resolved = entries.length > 0
      ? entries[0].path.replace(/\/[^/]+$/, '') || '/'
      : (path || '/');
    const pathChanged = resolved !== currentPath;
    if (pathChanged) {
      _selected.clear();
      _selAnchor = -1;
      _fileFilter = ''; // the filter applies to one directory; entering another starts fresh
      _setVal('file-search', '');
    }
    currentPath = resolved;
    renderFileBreadcrumb(resolved);
    _setVal('path-input', resolved);
    // real directory changes push a history entry so Back/Forward walk the
    // directory trail; refreshes just canonicalize the current one
    setHash('#files' + encodeURI(resolved), pathChanged);
    renderFileListing(entries, truncated);
  } catch(err) {
    clearTimeout(slowTimer);
    if (err.name === 'AbortError') return;
    gid('file-tbody').innerHTML =
      '<tr><td colspan="' + _colCount() + '" class="td-error">Error loading path.</td></tr>';
  }
  renderFileTree();
  updateBookmarkStarBtn();
}

// Segment clicks navigate and stop propagation — a click anywhere else in
// the crumbs swaps in the path input (see _setupPathBox).
function _renderBreadcrumb(containerId, path, navFn) {
  const parts = (path || '/').split('/').filter(Boolean);
  const el = gid(containerId);
  el.innerHTML =
    '<span class="bc-seg" onclick="event.stopPropagation();' + navFn + '(\'/\')">/</span>' +
    parts.map((p, i) => {
      const full = '/' + parts.slice(0, i + 1).join('/');
      const isLast = i === parts.length - 1;
      if (isLast) return '<span class="bc-cur">' + escHtml(p) + '</span>';
      return '<span class="bc-seg" onclick="event.stopPropagation();' + navFn + '(' + jsArg(full) + ')">' + escHtml(p) + '</span>' +
        '<span class="bc-sep">/</span>';
    }).join('');
  el.scrollLeft = el.scrollWidth; // keep the tail of a long path visible
}
function renderFileBreadcrumb(path) { _renderBreadcrumb('bc',    path, 'navigateFiles'); }

/* ── Path box (breadcrumb ⇄ input) ───────── */
// Windows-Explorer-style path control: a clickable breadcrumb; clicking
// anywhere that isn't a segment link swaps in a text input prefilled with
// the current path. Enter navigates, Escape or leaving the field switches
// back to the breadcrumb.
function _setupPathBox(crumbsId, inputId, navFn) {
  const crumbs = gid(crumbsId), input = gid(inputId);
  crumbs.addEventListener('click', () => {
    crumbs.hidden = true;
    input.hidden  = false;
    input.focus();
    input.setSelectionRange(input.value.length, input.value.length);
  });
  const exit = () => { input.hidden = true; crumbs.hidden = false; };
  input.addEventListener('keydown', e => {
    if (e.key === 'Enter') { exit(); navFn(input.value.trim() || '/'); }
    else if (e.key === 'Escape') { e.stopPropagation(); exit(); }
  });
  input.addEventListener('blur', () => { if (!input.hidden) exit(); });
}
_setupPathBox('bc',    'path-input',    p => navigateFiles(p));
_setupPathBox('fp-bc', 'fp-path-input', p => fpNavigate(p));

let _lastEntries   = [];
let _lastTruncated = false;
let _visEntries    = []; // entries as currently rendered (filtered + sorted); row handlers index into this

/* ── Name filter (search bar) ────────────── */
let _fileFilter = ''; // current search-bar query; cleared when the directory changes

// filterFiles re-renders the listing showing only entries whose name
// contains every whitespace-separated term of q.
function filterFiles(q) {
  _fileFilter = q;
  renderFileListing(_lastEntries, _lastTruncated);
}

// Escape clears the filter without bubbling up to the listing-wide Escape
// handler (which clears the selection).
gid('file-search').addEventListener('keydown', e => {
  if (e.key === 'Escape' && e.target.value) {
    e.stopPropagation();
    e.target.value = '';
    filterFiles('');
  }
});

/* ── Sorting ─────────────────────────────── */
let fileSortKey = localStorage.getItem('fileSortKey') || 'name';
let fileSortAsc = localStorage.getItem('fileSortAsc') !== 'false';

// setFileSort sorts by the given column, or flips the direction when it's
// already the active column.
function setFileSort(key) {
  if (fileSortKey === key) fileSortAsc = !fileSortAsc;
  else { fileSortKey = key; fileSortAsc = true; }
  localStorage.setItem('fileSortKey', fileSortKey);
  localStorage.setItem('fileSortAsc', fileSortAsc);
  renderFileListing(_lastEntries, _lastTruncated);
}

function _updateSortHeaders() {
  const labels = { name: 'Name', size: 'Size', modified: 'Modified' };
  for (const k in labels) {
    const th = gid('th-' + k);
    if (th) th.textContent = labels[k] + (fileSortKey === k ? (fileSortAsc ? ' ↑' : ' ↓') : '');
  }
}
_updateSortHeaders(); // reflect the persisted sort in the headers before the first render

// _permsTitle is the hover text of the permission cells: the bits per class,
// the octal mode (with a leading digit for setuid, setgid or sticky), and the
// owner and group names.
function _permsTitle(e) {
  if (!e.mode) return '';
  const bits = e.mode.slice(1); // nine characters: user, group, other
  let oct = '', special = 0;
  for (let i = 0; i < 9; i += 3) {
    const x = bits[i + 2];
    oct += (bits[i] !== '-' ? 4 : 0) + (bits[i + 1] !== '-' ? 2 : 0) + ('xst'.includes(x) ? 1 : 0);
    if ('sStT'.includes(x)) special += [4, 2, 1][i / 3];
  }
  if (special) oct = special + oct;
  return 'user ' + bits.slice(0, 3) + '  group ' + bits.slice(3, 6) + '  other ' + bits.slice(6) +
    ' (' + oct + ')\nowner: ' + (e.owner || '?') + '\ngroup: ' + (e.group || '?');
}

// _permCells renders the Permissions and Owner cells of a row.
function _permCells(e) {
  if (!e.mode) return '<td class="td-muted c-mode">—</td><td class="td-muted c-owner">—</td>';
  const t = ' title="' + escHtml(_permsTitle(e)) + '"';
  return '<td class="td-muted td-perm c-mode"' + t + '>' + escHtml(e.mode) + '</td>' +
    '<td class="td-muted td-perm c-owner"' + t + '>' + escHtml((e.owner || '?') + ':' + (e.group || '?')) + '</td>';
}

function _sortEntries(entries) {
  const dir = fileSortAsc ? 1 : -1;
  const byName = (a, b) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' });
  return entries.slice().sort((a, b) => {
    if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1; // folders always first
    if (fileSortKey === 'size' && a.is_dir) return byName(a, b); // dirs have no size; keep them name-ordered
    let cmp = 0;
    if (fileSortKey === 'size')          cmp = (a.size || 0) - (b.size || 0);
    else if (fileSortKey === 'modified') cmp = new Date(a.modified_at || 0) - new Date(b.modified_at || 0);
    else                                 cmp = byName(a, b);
    return dir * cmp || byName(a, b); // ties break by name A→Z
  });
}

/* ── Selection ───────────────────────────── */
let _selected  = new Set(); // paths of selected rows
let _selAnchor = -1;        // _visEntries index of the last plainly-clicked row (shift-range anchor)

function _selectedEntries() { return _visEntries.filter(e => _selected.has(e.path)); }

// _applySelection re-applies .selected classes in place (no re-render, so
// double-click still works).
function _applySelection() {
  document.querySelectorAll('#file-tbody tr[data-idx]').forEach(tr => {
    const e = _visEntries[+tr.dataset.idx];
    tr.classList.toggle('selected', !!e && _selected.has(e.path));
  });
}

// onRowClick selects row i: plain click selects just that row, Ctrl/Cmd
// toggles it, Shift extends a range from the anchor.
function onRowClick(ev, i) {
  closeRowMenu();
  const e = _visEntries[i];
  if (!e) return;
  if (ev.shiftKey && _selAnchor >= 0) {
    if (!ev.ctrlKey && !ev.metaKey) _selected.clear();
    const [lo, hi] = _selAnchor < i ? [_selAnchor, i] : [i, _selAnchor];
    for (let j = lo; j <= hi; j++) _selected.add(_visEntries[j].path);
  } else if (ev.ctrlKey || ev.metaKey) {
    if (_selected.has(e.path)) _selected.delete(e.path); else _selected.add(e.path);
    _selAnchor = i;
  } else {
    _selected.clear();
    _selected.add(e.path);
    _selAnchor = i;
  }
  _applySelection();
}

function clearFileSelection() {
  if (!_selected.size) return;
  _selected.clear();
  _selAnchor = -1;
  _applySelection();
}

// openEntry navigates into a directory or views a file (double-click on a
// row, or single click on its name). Debounced so a double-click on the
// name can't open twice.
let _lastOpen = { i: -1, t: 0 };
function openEntry(i) {
  const now = Date.now();
  if (_lastOpen.i === i && now - _lastOpen.t < 500) return;
  _lastOpen = { i, t: now };
  const e = _visEntries[i];
  if (!e) return;
  if (e.is_dir) navigateFiles(e.path);
  else viewPath(e.path, e.size || 0);
}

/* ── Row "More" / context menu ───────────── */
// A position:fixed dropdown appended to <body> so it isn't clipped by the
// scrollable table; closed on outside click, Escape, or scroll. Shared by
// the ⋮ button and right-click — both act on the current selection.
let _rowMenuEl = null;

function closeRowMenu() {
  if (_rowMenuEl) { _rowMenuEl.remove(); _rowMenuEl = null; }
}

// toggleUploadMenu opens the Upload dropdown under the caret button: File
// or Folder. The Upload button itself picks files.
function toggleUploadMenu(ev) {
  ev.stopPropagation();
  const reopening = _rowMenuEl && _rowMenuEl.dataset.path === 'upload';
  closeRowMenu();
  if (reopening) return;
  const rect = ev.currentTarget.getBoundingClientRect();
  const mi = (icon, label, input) =>
    '<div class="row-menu-item" onclick="closeRowMenu();gid(\'' + input + '\').click()">' +
      iconSvg(icon) + ' ' + label + '</div>';
  _openMenuAt({ top: rect.bottom + 4, right: window.innerWidth - rect.right },
    mi('draft', 'Upload files…', 'upload-file-input') +
    mi('folder', 'Upload folder…', 'upload-dir-input'), 'upload');
}

// _menuHtml builds the dropdown: a row of icon buttons (star, copy, cut), then
// the text items. Star toggles the bookmark of a single folder, so it shows
// only there. A multi-selection gets bulk actions only.
function _menuHtml(sel) {
  const mi = (icon, label, fn, cls) =>
    '<div class="row-menu-item' + (cls || '') + '" onclick="closeRowMenu();' + fn + '">' +
      iconSvg(icon) + ' ' + escHtml(label) + '</div>';
  const ib = (icon, label, fn, filled, cls, short) =>
    '<button class="row-menu-icon' + (cls || '') + '" aria-label="' + escHtml(label) +
      '" onclick="closeRowMenu();' + fn + '">' + iconSvg(icon, null, filled) +
      '<span>' + escHtml(short || label) + '</span></button>';
  const sep = '<div class="row-menu-sep"></div>';
  const single = sel.length === 1 ? sel[0] : null;
  const starred = single && single.is_dir && fileBookmarks.some(b => b.path === single.path);
  const icons = '<div class="row-menu-icons">' +
    (single && single.is_dir
      ? ib('star', starred ? 'Remove bookmark' : 'Bookmark', 'ctxBookmark()', starred, starred ? ' starred' : '', 'Star')
      : '') +
    ib('content_copy', 'Copy', 'ctxCopy()') +
    ib('content_cut', 'Cut', 'ctxCut()') +
    '</div>';
  const paste = _clipboard ? mi('content_paste', 'Paste (' + _clipboard.entries.length + ')', 'ctxPaste()') : '';
  const moveCopy =
    mi('folder', 'Move to…', 'ctxMoveTo()') +
    mi('content_copy', 'Copy to…', 'ctxCopyTo()');
  const refresh = sep + mi('refresh', 'Refresh', 'navigateFiles(currentPath)');
  const del = sep + mi('delete', 'Delete', 'ctxDelete()', ' row-menu-danger');
  if (single) {
    return icons + sep + mi('download', single.is_dir ? 'Download as zip' : 'Download', 'ctxDownload()') + paste + sep +
      mi('edit', 'Rename', 'ctxRename()') + moveCopy + refresh + del;
  }
  return '<div class="row-menu-hdr">' + sel.length + ' selected</div>' + icons + sep +
    mi('download', 'Download', 'ctxDownload()') + paste + sep + moveCopy + refresh + del;
}

// _openMenuAt shows a dropdown with the given items at pos ({top,left} or
// {top,right}), clamped to the viewport.
//   - With no room below pos.top and room above, the menu opens upward with
//     its bottom edge at pos.above (default pos.top) and its items reversed,
//     so the first item is the one nearest the pointer.
function _openMenuAt(pos, html, anchorPath) {
  const menu = document.createElement('div');
  menu.className = 'row-menu';
  menu.dataset.path = anchorPath || '';
  menu.innerHTML = html;
  document.body.appendChild(menu); // append first so its size is measurable
  const r = menu.getBoundingClientRect();
  const edge = 8;
  const aboveY = pos.above != null ? pos.above : pos.top;
  if (pos.top + r.height > window.innerHeight - edge && aboveY - r.height >= edge) {
    menu.classList.add('flipped');
    menu.style.bottom = (window.innerHeight - aboveY) + 'px';
  } else {
    menu.style.top = Math.max(4, Math.min(pos.top, window.innerHeight - r.height - edge)) + 'px';
  }
  if (pos.left != null) menu.style.left = Math.max(4, Math.min(pos.left, window.innerWidth - r.width - 8)) + 'px';
  else menu.style.right = pos.right + 'px';
  _rowMenuEl = menu;
}

// _openRowMenu shows the menu for the current selection.
function _openRowMenu(pos, anchorPath) {
  const sel = _selectedEntries();
  if (!sel.length) return;
  _openMenuAt(pos, _menuHtml(sel), anchorPath);
}

// _menuTargetRow collapses the selection to row i unless the row is
// already part of it.
function _menuTargetRow(i) {
  const e = _visEntries[i];
  if (!e) return null;
  if (!_selected.has(e.path)) {
    _selected  = new Set([e.path]);
    _selAnchor = i;
    _applySelection();
  }
  return e;
}

async function toggleRowMenu(ev, i) {
  ev.stopPropagation();
  const e = _visEntries[i];
  const reopening = _rowMenuEl && e && _rowMenuEl.dataset.path === e.path;
  closeRowMenu();
  if (reopening || !_menuTargetRow(i)) return; // clicking the same row's button again just closes it
  const rect = ev.currentTarget.getBoundingClientRect(); // before await: currentTarget nulls after the handler returns
  await _validateClipboard();
  _openRowMenu({ top: rect.bottom + 4, above: rect.top - 4, right: window.innerWidth - rect.right }, e.path);
}

async function onRowContext(ev, i) {
  ev.preventDefault();
  ev.stopPropagation();
  closeRowMenu();
  const e = _menuTargetRow(i);
  if (!e) return;
  const pos = { top: ev.clientY, left: ev.clientX };
  await _validateClipboard();
  _openRowMenu(pos, e.path);
}

/* ── Context-menu actions (operate on the selection) ── */
// _checkDownload scans a download on the server (check=1) and resolves its
// answer, or null when the scan failed (an error pill says why) or was
// cancelled. A scan slower than a moment shows a "Scanning" pill whose
// cancel button stops the scan. name titles the pill.
async function _checkDownload(query, name) {
  const ctl = new AbortController();
  let pill = null;
  const timer = setTimeout(() => {
    pill = openBarProgress('Scanning ' + name, null, null, { onCancel: () => ctl.abort() });
    pill.el.querySelector('.prog-pill-label').textContent = 'Scanning…';
  }, 400);
  try {
    const r = await fetch('api/fs/download?' + query + '&check=1', { signal: ctl.signal });
    if (!r.ok) { showProgressError('Download ' + name, await r.text()); return null; }
    return await r.json();
  } catch (err) {
    if (err.name !== 'AbortError') showProgressError('Download ' + name, String(err));
    return null;
  } finally {
    clearTimeout(timer);
    if (pill) pill.el.remove();
  }
}

// downloadEntry triggers a download for an entry. A directory is scanned
// first because the <a download> click of the real download gives no
// feedback:
//   - An empty folder is not downloaded; a note says so.
//   - A zip past the server's warning limits asks for confirmation.
async function downloadEntry(e) {
  if (e.is_dir) {
    const chk = await _checkDownload('path=' + encodeURIComponent(e.path), e.name);
    if (!chk) return;
    if (chk.empty) {
      showProgressNote('Download ' + e.name, 'The folder is empty, so there is nothing to download.');
      return;
    }
    if (!(await _confirmLargeDownload(chk.warn, '"' + e.name + '"'))) return;
  }
  downloadPath(e.path);
}

// _confirmLargeDownload asks before a download the server warned about
// (warn reads "more than 5GB" or "more than 10000 files"). It resolves true
// when there is no warning or the user agrees.
async function _confirmLargeDownload(warn, what) {
  if (!warn) return true;
  return askConfirm(what + ' holds ' + warn + '. Download anyway?',
    { title: 'Large download', okLabel: 'Download' });
}

// downloadEntries downloads several entries as one zip, after the same scan.
async function downloadEntries(entries) {
  const q = entries.map(e => 'path=' + encodeURIComponent(e.path)).join('&');
  const chk = await _checkDownload(q, entries.length + ' items');
  if (!chk || !(await _confirmLargeDownload(chk.warn, 'The selection'))) return;
  downloadUrl('api/fs/download?' + q);
}

function ctxDownload() {
  const sel = _selectedEntries();
  if (sel.length === 1) downloadEntry(sel[0]);
  else if (sel.length > 1) downloadEntries(sel);
}

function ctxRename() {
  const sel = _selectedEntries();
  if (sel.length === 1) renamePath(sel[0].path, sel[0].name);
}

function _selLabel(sel) { return sel.length === 1 ? '"' + sel[0].name + '"' : sel.length + ' items'; }

function ctxMoveTo() {
  const sel = _selectedEntries();
  if (!sel.length) return;
  openFilePickerForCallback(currentPath, 'Move ' + _selLabel(sel) + ' to…',
    (destDir, newName) => moveEntries(sel, destDir, newName),
    sel.length === 1 ? { name: sel[0].name } : null);
}

function ctxCopyTo() {
  const sel = _selectedEntries();
  if (!sel.length) return;
  openFilePickerForCallback(currentPath, 'Copy ' + _selLabel(sel) + ' to…',
    (destDir, newName) => copyEntries(sel, destDir, newName),
    sel.length === 1 ? { name: sel[0].name } : null);
}

/* ── Clipboard (cut/copy/paste) ──────────── */
// An app-internal clipboard, not the OS one. Cut marks the selection to be
// moved on paste (rows dim until pasted or Escape); copy pastes as copies
// and survives multiple pastes.
let _clipboard = null; // { mode: 'cut'|'copy', entries: [{path, name}] }

// _renderClipboard dims the cut rows and shows the status strip under the
// listing ("3 items cut" / "3 items copied") while the clipboard holds
// entries.
function _renderClipboard() {
  const cutSet = _clipboard && _clipboard.mode === 'cut'
    ? new Set(_clipboard.entries.map(e => e.path)) : null;
  document.querySelectorAll('#file-tbody tr[data-idx]').forEach(tr => {
    const e = _visEntries[+tr.dataset.idx];
    tr.classList.toggle('cut', !!(cutSet && e && cutSet.has(e.path)));
  });
  gid('clip-bar').hidden = !_clipboard;
  if (_clipboard) {
    const n = _clipboard.entries.length;
    gid('clip-bar-text').textContent =
      (n === 1 ? '1 item ' : n + ' items ') + (_clipboard.mode === 'cut' ? 'cut' : 'copied');
  }
}

function clearClipboard() {
  _clipboard = null;
  _renderClipboard();
}

// ctxBookmark toggles the bookmark of the selected folder.
function ctxBookmark() {
  const sel = _selectedEntries();
  if (sel.length === 1 && sel[0].is_dir) toggleBookmark(sel[0].path);
}
function ctxCut()  { _setClipboard('cut'); }
function ctxCopy() { _setClipboard('copy'); }
// _setClipboard also mirrors the selected paths onto the OS clipboard as
// text (best-effort). The paste handler compares against it: if the user
// copies something else afterwards, the mismatch marks the file clipboard
// stale — matching how Explorer/Finder supersede a file copy with a text
// copy. Bonus: the paths can be pasted into a terminal.
function _setClipboard(mode) {
  const sel = _selectedEntries();
  if (!sel.length) return;
  _clipboard = { mode, entries: sel.map(e => ({ path: e.path, name: e.name })), osText: null };
  if (navigator.clipboard && navigator.clipboard.writeText) {
    const text = sel.map(e => e.path).join('\n');
    navigator.clipboard.writeText(text)
      .then(() => { if (_clipboard) _clipboard.osText = text; })
      .catch(() => { /* keep internal-only behavior */ });
  }
  _renderClipboard();
}

// _validateClipboard drops a stale internal clipboard before a menu shows
// Paste: stale when the OS clipboard no longer holds what cut/copy
// mirrored there (the user copied something else since). Reading the OS
// clipboard needs a permission the browser may deny — then the internal
// clipboard is trusted as-is.
async function _validateClipboard() {
  if (!_clipboard || _clipboard.osText == null) return;
  if (!(navigator.clipboard && navigator.clipboard.readText)) return;
  try {
    const txt = await navigator.clipboard.readText();
    if (txt !== _clipboard.osText) clearClipboard();
  } catch { /* permission denied — keep internal-only behavior */ }
}

// ctxPaste moves (cut) or copies (copy) the clipboard entries into the
// current directory.
//   - Cut entries already in this directory are skipped and dropped.
//   - A cut clipboard keeps only the entries that did not move, so a failed
//     or cancelled move can be pasted again.
//   - A copy clipboard can be pasted again.
let _pasting = false;
async function ctxPaste() {
  const clip = _clipboard;
  if (!clip) return;
  if (clip.mode === 'copy') { copyEntries(clip.entries, currentPath); return; }
  if (_pasting) return;
  const dest = _normPath(currentPath);
  const move = clip.entries.filter(e => _parentDir(e.path) !== dest);
  _pasting = true;
  try {
    const { succeeded } = await moveEntries(move, currentPath);
    if (_clipboard !== clip) return; // replaced while moving
    clip.entries = move.filter(e => !succeeded.includes(e));
    if (clip.entries.length) _renderClipboard(); else clearClipboard();
  } finally {
    _pasting = false;
  }
}

function ctxDelete() {
  const sel = _selectedEntries();
  if (!sel.length) return;
  deleteEntries(sel);
}

document.addEventListener('click', e => {
  if (_rowMenuEl && !_rowMenuEl.contains(e.target)) closeRowMenu();
});
document.addEventListener('keydown', e => {
  if (e.key === 'Escape') {
    closeRowMenu();
    clearFileSelection();
    clearClipboard();
  }
});
gid('file-list-wrap').addEventListener('scroll', closeRowMenu);
// Clicking the blank area below the rows clears the selection.
gid('file-list-wrap').addEventListener('click', e => {
  if (!e.target.closest('tr')) clearFileSelection();
});

// Right-clicking the blank area shows a menu for the directory itself:
// Paste (when the clipboard is non-empty), Copy path, Select all, Refresh.
gid('file-list-wrap').addEventListener('contextmenu', async e => {
  if (e.target.closest('tr[data-idx]')) return; // rows have their own menu
  e.preventDefault();
  closeRowMenu();
  const pos = { top: e.clientY, left: e.clientX };
  await _validateClipboard();
  const mi = (icon, label, fn) =>
    '<div class="row-menu-item" onclick="closeRowMenu();' + fn + '">' + iconSvg(icon) + ' ' + label + '</div>';
  _openMenuAt(pos,
    (_clipboard ? mi('content_paste', 'Paste (' + _clipboard.entries.length + ')', 'ctxPaste()') : '') +
    mi('create_new_folder', 'New folder', 'newFolder(currentPath,()=>navigateFiles(currentPath))') +
    mi('content_copy', 'Copy path', 'ctxCopyPath()') +
    mi('check', 'Select all', 'ctxSelectAll()') +
    mi('refresh', 'Refresh', 'navigateFiles(currentPath)'));
});

// ctxCopyPath copies the current directory's path to the OS clipboard.
// This also supersedes any internal file clipboard, like any text copy.
function ctxCopyPath() {
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(currentPath).catch(() => {});
  }
}

function ctxSelectAll() {
  _selected = new Set(_visEntries.map(en => en.path));
  _applySelection();
}

// Listing shortcuts (Ctrl on Linux/Windows, Cmd on Mac): A select all,
// X cut, C copy, V paste, Delete delete selection. Ignored while a modal
// is open or focus is in a form control.
document.addEventListener('keydown', e => {
  if (!gid('sec-files').classList.contains('active')) return;
  const t = e.target;
  if (t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.tagName === 'SELECT' || t.isContentEditable)) return;
  if (document.querySelector('.modal-backdrop.open')) return;
  const mod = (e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey;
  const key = e.key.toLowerCase();
  if (mod && key === 'a') {
    e.preventDefault();
    ctxSelectAll();
  } else if (mod && (key === 'x' || key === 'c') && _selected.size) {
    // a live text selection (e.g. in a log pill) wins over the file rows
    if (String(window.getSelection())) return;
    e.preventDefault();
    if (key === 'x') ctxCut(); else ctxCopy();
  } else if (e.key === 'Delete' && _selected.size) {
    e.preventDefault();
    ctxDelete();
  }
});

// Ctrl/Cmd+V arrives as a native paste event, whose clipboardData is
// readable without any permission. If the OS clipboard no longer holds
// what cut/copy mirrored there (see _setClipboard), the user copied
// something else in between — the file clipboard is stale, so drop it
// instead of pasting.
document.addEventListener('paste', e => {
  if (!gid('sec-files').classList.contains('active')) return;
  const t = e.target;
  if (t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.tagName === 'SELECT' || t.isContentEditable)) return;
  if (document.querySelector('.modal-backdrop.open')) return;
  if (!_clipboard) return;
  if (_clipboard.osText != null) {
    const txt = e.clipboardData ? e.clipboardData.getData('text/plain') : '';
    if (txt !== _clipboard.osText) {
      clearClipboard();
      return;
    }
  }
  e.preventDefault();
  ctxPaste();
});

/* ── Drag (rubber-band) selection ────────── */
// Press-and-drag over the listing draws a marquee; rows it crosses become
// the selection (Ctrl/Cmd-drag adds to the existing selection). Becomes a
// drag after a 4px threshold — below that it stays a plain click.
const _mq = { didDrag: false, startX: 0, startY: 0, base: null, rows: [], el: null, lastX: 0, lastY: 0, timer: null };

gid('file-list-wrap').addEventListener('mousedown', e => {
  if (e.button !== 0) return;
  if (e.target.closest('button') || e.target.closest('.file-name') || e.target.closest('thead')) return;
  const wrap = gid('file-list-wrap');
  const wr = wrap.getBoundingClientRect();
  // A press on the wrap's own scrollbars must stay a scrollbar drag.
  if (e.clientX - wr.left > wrap.clientWidth || e.clientY - wr.top > wrap.clientHeight) return;
  _mq.didDrag = false;
  _mq.startX  = e.clientX - wr.left + wrap.scrollLeft;
  _mq.startY  = e.clientY - wr.top  + wrap.scrollTop;
  _mq.lastX   = e.clientX;
  _mq.lastY   = e.clientY;
  _mq.base    = (e.ctrlKey || e.metaKey) ? new Set(_selected) : new Set();
  _mq.rows    = Array.from(document.querySelectorAll('#file-tbody tr[data-idx]')).map(tr => {
    const r = tr.getBoundingClientRect();
    const top = r.top - wr.top + wrap.scrollTop;
    const entry = _visEntries[+tr.dataset.idx];
    return { path: entry && entry.path, top, bottom: top + r.height };
  });
  document.addEventListener('mousemove', _mqMove);
  document.addEventListener('mouseup', _mqUp);
  // preventDefault below also stops the press from moving focus, so release it
  // by hand: the path box and the filter field lose focus on a click in the list.
  if (document.activeElement && document.activeElement !== document.body) document.activeElement.blur();
  e.preventDefault(); // no native text/element drag while marqueeing (the click still fires)
});

function _mqMove(e) {
  _mq.lastX = e.clientX;
  _mq.lastY = e.clientY;
  if (!_mq.didDrag) {
    const wrap = gid('file-list-wrap');
    const wr = wrap.getBoundingClientRect();
    const x = e.clientX - wr.left + wrap.scrollLeft;
    const y = e.clientY - wr.top  + wrap.scrollTop;
    if (Math.abs(x - _mq.startX) < 4 && Math.abs(y - _mq.startY) < 4) return;
    _mq.didDrag = true;
    closeRowMenu();
    _mq.el = document.createElement('div');
    _mq.el.className = 'marquee';
    wrap.appendChild(_mq.el);
    // keeps edge auto-scroll going while the mouse sits still past the edge
    _mq.timer = setInterval(_mqUpdate, 50);
  }
  _mqUpdate();
}

function _mqUpdate() {
  const wrap = gid('file-list-wrap');
  const wr = wrap.getBoundingClientRect();
  if (_mq.lastY < wr.top)              wrap.scrollTop -= Math.min(30, (wr.top - _mq.lastY) / 2);
  else if (_mq.lastY > wr.bottom)      wrap.scrollTop += Math.min(30, (_mq.lastY - wr.bottom) / 2);
  // clamp the moving corner to the visible box, in content coordinates
  const x = Math.min(Math.max(_mq.lastX - wr.left, 0), wrap.clientWidth)  + wrap.scrollLeft;
  const y = Math.min(Math.max(_mq.lastY - wr.top,  0), wrap.clientHeight) + wrap.scrollTop;
  const left = Math.min(x, _mq.startX), top = Math.min(y, _mq.startY);
  const w = Math.abs(x - _mq.startX),   h = Math.abs(y - _mq.startY);
  Object.assign(_mq.el.style, { left: left + 'px', top: top + 'px', width: w + 'px', height: h + 'px' });
  // rows span the full width, so vertical overlap is the whole test
  _selected = new Set(_mq.base);
  for (const r of _mq.rows) {
    if (r.path && r.bottom > top && r.top < top + h) _selected.add(r.path);
  }
  _applySelection();
}

function _mqUp() {
  document.removeEventListener('mousemove', _mqMove);
  document.removeEventListener('mouseup', _mqUp);
  if (_mq.timer) { clearInterval(_mq.timer); _mq.timer = null; }
  if (_mq.el)    { _mq.el.remove(); _mq.el = null; }
  // _mq.didDrag stays set until the trailing click is swallowed below
}

// Swallow the click the browser fires after a real drag, so it can't
// rewrite the selection the marquee just made (capture phase, so it runs
// before the row/blank-area handlers).
document.addEventListener('click', e => {
  if (_mq.didDrag) { _mq.didDrag = false; e.stopPropagation(); }
}, true);

function rowDownload(ev, i) { ev.stopPropagation(); const e = _visEntries[i]; if (e) downloadEntry(e); }
function rowBookmark(ev, i) { ev.stopPropagation(); const e = _visEntries[i]; if (e) toggleBookmark(e.path); }

// minNameWidth is the room the Name column keeps before a permission column hides.
const minNameWidth = 200;
let _measureCtx = null;

// _textWidth is the rendered width of text in a CSS font.
function _textWidth(font, text) {
  if (!_measureCtx) _measureCtx = document.createElement('canvas').getContext('2d');
  _measureCtx.font = font;
  return _measureCtx.measureText(text).width;
}

// _colCount is the number of columns the file table shows, for full-width rows.
function _colCount() { return 4 + (_permShown.mode ? 1 : 0) + (_permShown.owner ? 1 : 0); }

// _fitPermCols sizes the Size, Modified, Permissions and Owner columns to
// their content and removes Owner, then Permissions, from the table while
// Name would fall below minNameWidth.
function _fitPermCols() {
  const wrap = gid('file-list-wrap');
  if (!wrap || !wrap.clientWidth) return;
  const sans = getComputedStyle(document.body).fontFamily;
  const mono = getComputedStyle(document.documentElement).getPropertyValue('--mono').trim();
  const size = getComputedStyle(document.body);
  const fs = size.getPropertyValue('--fs').trim(), small = size.getPropertyValue('--fs-sm').trim();
  const cell = fs + ' ' + sans, monoCell = fs + ' ' + mono;
  // colWidth fits the widest of the header label and the cell texts, plus cell padding.
  const colWidth = (id, label, texts, font, sortable) => {
    const head = _textWidth('600 ' + small + ' ' + sans, label) + (sortable ? 16 : 0);
    const w = Math.ceil(Math.max(head, ...texts.map(t => _textWidth(font, t)))) + 21;
    gid(id).style.width = w + 'px';
    return w;
  };
  const files = _visEntries.filter(e => !e.is_dir);
  const sizeW = colWidth('th-size', 'Size', ['—', ...files.map(e => fmtSize(e.size))], cell, true);
  const modW  = colWidth('th-modified', 'Modified', _visEntries.map(e => fmtDate(e.modified_at)), cell, true);
  const modeW = colWidth('th-mode', 'Permissions', ['drwxrwxrwx'], monoCell, false);
  const ownerW = colWidth('th-owner', 'Owner', _visEntries.map(e => (e.owner || '?') + ':' + (e.group || '?')), monoCell, false);
  const room = wrap.clientWidth - sizeW - modW - wrap.querySelector('th.file-actions-cell').offsetWidth - minNameWidth;
  _permShown = { mode: room >= modeW, owner: room >= modeW + ownerW };
  const table = wrap.querySelector('table');
  table.classList.toggle('hide-mode', !_permShown.mode);
  table.classList.toggle('hide-owner', !_permShown.owner);
  const n = String(_colCount());
  wrap.querySelectorAll('#file-tbody td[colspan]').forEach(td => td.setAttribute('colspan', n));
}
if (window.ResizeObserver) new ResizeObserver(_fitPermCols).observe(gid('file-list-wrap'));

function renderFileListing(entries, truncated) {
  _lastEntries   = entries;
  _lastTruncated = truncated;
  _updateSortHeaders();
  closeRowMenu();
  const tbody = gid('file-tbody');
  let shown = showHiddenFiles ? entries : entries.filter(e => !e.name.startsWith('.'));
  const terms = searchTerms(_fileFilter);
  if (terms.length) shown = shown.filter(e => matchesAllTerms(e.name, terms));
  const vis = _sortEntries(shown);
  _visEntries = vis;
  // drop selected paths no longer listed (deleted, renamed, or hidden)
  _selected = new Set(vis.filter(e => _selected.has(e.path)).map(e => e.path));
  if (!vis.length) {
    tbody.innerHTML = '<tr><td colspan="' + _colCount() + '" class="td-empty">' +
      (terms.length ? 'No matches.' : 'Empty directory') + '</td></tr>';
    return;
  }
  const truncRow = truncated
    ? '<tr><td colspan="' + _colCount() + '" class="td-warn">' +
      iconSvg('warning') + ' Showing first 2000 entries — use the path bar to navigate deeper.</td></tr>'
    : '';
  tbody.innerHTML = truncRow + vis.map((e, i) => {
    const rowAttrs = ' data-idx="' + i + '"' + (_selected.has(e.path) ? ' class="selected"' : '') +
      ' onclick="onRowClick(event,' + i + ')" ondblclick="openEntry(' + i + ')"' +
      ' oncontextmenu="onRowContext(event,' + i + ')"';
    const nameCell = '<td><span class="file-name" onclick="event.stopPropagation();openEntry(' + i + ')"' +
      ' title="' + escHtml((e.is_dir ? 'Open folder' : 'Open file') + (e.mode ? '\n' + _permsTitle(e) : '')) + '">' +
      (e.is_dir ? iconSvg('folder', 'icon-folder', true) : iconSvg('draft')) + ' ' + escHtml(e.name) +
      '</span></td>';
    const dlTitle = e.is_dir ? 'Download as zip (symlinks inside the folder are skipped, not followed)' : 'Download';
    const dlBtn = '<button class="btn btn-sm btn-ghost btn-icon" onclick="rowDownload(event,' + i + ')" title="' + escHtml(dlTitle) + '">' + iconSvg('download') + '</button>';
    const moreBtn = '<button class="btn btn-sm btn-ghost btn-icon" onclick="toggleRowMenu(event,' + i + ')" title="More">' + iconSvg('more_vert') + '</button>';
    if (e.is_dir) {
      const isStarred = fileBookmarks.some(b => b.path === e.path);
      const bmBtn = '<button class="btn btn-sm btn-ghost btn-icon' + (isStarred ? ' starred' : '') + '" onclick="rowBookmark(event,' + i + ')" title="Bookmark">' +
        iconSvg('star', null, isStarred) + '</button>';
      return '<tr' + rowAttrs + '>' + nameCell +
        '<td class="td-muted">—</td>' +
        '<td class="td-muted">' + (e.modified_at ? fmtDate(e.modified_at) : '—') + '</td>' +
        _permCells(e) +
        '<td class="file-actions-cell">' + bmBtn + dlBtn + moreBtn + '</td>' +
        '</tr>';
    }
    return '<tr' + rowAttrs + '>' + nameCell +
      '<td class="td-muted">' + fmtSize(e.size) + '</td>' +
      '<td class="td-muted">' + (e.modified_at ? fmtDate(e.modified_at) : '—') + '</td>' +
      _permCells(e) +
      '<td class="file-actions-cell">' + dlBtn + moreBtn + '</td>' +
      '</tr>';
  }).join('');
  _fitPermCols();
  _renderClipboard();
}

// viewLargeFileWarnBytes is the size above which viewPath asks for
// confirmation before opening a file.
const viewLargeFileWarnBytes = 1 << 30; // 1 GiB

// viewPath opens a file in a new tab with Content-Disposition: inline, so
// the browser renders it directly if it can (downloadPath, by contrast,
// always forces a save-as download).
async function viewPath(path, size) {
  if (size > viewLargeFileWarnBytes) {
    const ok = await askConfirm('This file is ' + fmtSize(size) + '. Open it anyway?',
      { title: 'Open large file?', okLabel: 'Open' });
    if (!ok) return;
  }
  window.open('api/fs/download?path=' + encodeURIComponent(path) + '&inline=1', '_blank');
}

// downloadPath forces a save-as download via a temporary <a download>
// click.
function downloadPath(path) {
  downloadUrl('api/fs/download?path=' + encodeURIComponent(path));
}

function downloadUrl(url) {
  const a = document.createElement('a');
  a.href = url;
  a.download = '';
  document.body.appendChild(a);
  a.click();
  a.remove();
}

/* ── Grouped operations ──────────────────── */
// _runFileGroup runs one operation over several entries as a single group:
// one progress pill, one cancel, one refresh at the end.
//   - Entries run one after another. A failure is recorded and the rest
//     still run.
//   - Cancel stops the running entry and skips the rest.
//   - It resolves {succeeded}, the entries that completed.
//   - A failed group lists every failure in an expandable area of the pill.
//   - op.verb titles the pill. op.start(entry) resolves {id} for a
//     background task or {} when it finished at once. op.after(entry)
//     runs once the entry has succeeded.
async function _runFileGroup(op, entries) {
  const n = entries.length;
  const succeeded = [];
  if (!n) return { succeeded };
  const one = n === 1;
  let finished = 0, cancelled = false, taskId = null;
  const pill = openBarProgress(op.verb + ' ' + (one ? entries[0].name : n + ' items'), null, null, {
    formatLabel: (cur, tot) => one ? cur + ' / ' + tot + ' entries' : finished + ' / ' + n + ' items',
    onCancel: () => { cancelled = true; if (taskId) cancelTask(taskId); },
  });
  // A group's bar counts entries x1000 so a running entry fills its share.
  const onProgress = (cur, tot) => one ? pill.update(cur, tot)
    : pill.update(finished * 1000 + (tot > 0 ? Math.round(1000 * cur / tot) : 0), n * 1000);

  const failures = [];
  for (const e of entries) {
    if (cancelled) break;
    try {
      const r = await op.start(e);
      if (r.id) {
        taskId = r.id;
        if (cancelled) cancelTask(taskId);
        const msg = await followTask(taskId, onProgress);
        taskId = null;
        if (msg.cancelled) { cancelled = true; break; }
        if (!msg.ok) throw new Error(msg.err || 'Failed');
      }
      if (op.after) await op.after(e);
      succeeded.push(e);
    } catch (err) {
      failures.push(e.name + ': ' + ((err && err.message) || err));
    }
    finished++;
    if (!one) pill.update(finished * 1000, n * 1000);
  }

  if (cancelled) pill.done(false, null, true);
  else if (failures.length) {
    pill.done(false, one ? failures[0] : failures.length + ' of ' + n + ' failed');
    if (!one) pillDetail(pill.el, failures.join('\n'));
  } else pill.done(true);
  navigateFiles(currentPath); // entries may have changed even when it failed or was cancelled
  return { succeeded };
}

// _fsRequest sends a request to the file API and resolves its JSON body.
// A non-2xx response rejects with the server's message.
async function _fsRequest(url, method, body) {
  const r = await fetch(url, {
    method,
    headers: { 'Content-Type': 'application/json' },
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!r.ok) throw new Error((await r.text()).trim());
  return r.json();
}

/* ── Delete ──────────────────────────────── */
let _deleteConfirmEntries = null;

// deleteEntries asks for confirmation once, then deletes the entries as
// one group.
function deleteEntries(entries) {
  _deleteConfirmEntries = entries;
  gid('delete-confirm-name').textContent = entries.length === 1 ? entries[0].name : entries.length + ' items';
  gid('delete-confirm-modal').classList.add('open');
}

function confirmDelete(mode) {
  gid('delete-confirm-modal').classList.remove('open');
  const entries = _deleteConfirmEntries;
  _deleteConfirmEntries = null;
  if (mode !== 'yes' || !entries) return;
  _runFileGroup({
    verb: 'Deleting',
    start: e => _fsRequest('api/fs?path=' + encodeURIComponent(e.path), 'DELETE'),
    after: e => _dropDanglingBookmark(e.path),
  }, entries);
}
// Clicking the backdrop cancels, matching the "cancel" button.
onBackdropClick(gid('delete-confirm-modal'), () => confirmDelete('cancel'));

// _dropDanglingBookmark removes bookmarks at path or inside its subtree —
// deleting/moving a folder strands those too. Best-effort: failures are
// swallowed.
async function _dropDanglingBookmark(path) {
  const prefix = path.replace(/\/+$/, '') + '/';
  const stale = fileBookmarks.filter(b => b.path === path || b.path.startsWith(prefix));
  for (const b of stale) {
    try {
      fileBookmarks = (await (await fetch('api/fs/bookmarks?path=' + encodeURIComponent(b.path), { method: 'DELETE' })).json()) || [];
    } catch { /* best-effort */ }
  }
}

/* ── Rename and New folder ───────────────── */
// The two share one dialog. _nameSubmit takes what was typed.
let _nameSubmit = null;

function _askName(title, okLabel, value, submit) {
  _nameSubmit = submit;
  gid('rename-title').textContent = title;
  gid('rename-ok-btn').textContent = okLabel;
  const input = gid('rename-input');
  input.value = value;
  gid('rename-modal').classList.add('open');
  input.focus();
  // pre-select just the base name, not the extension
  const dot = value.lastIndexOf('.');
  if (dot > 0) input.setSelectionRange(0, dot);
  else input.select();
}

function renamePath(path, name) {
  _askName('Rename', 'Rename', name, newName => {
    if (newName !== name) doRename(path, newName); // an unchanged name is a no-op
  });
}

// newFolder asks for a name, creates that folder in dir and hands the folder
// it is in to done.
function newFolder(dir, done) {
  _askName('New folder', 'Create', '', async name => {
    try {
      await _fsRequest('api/fs?path=' + encodeURIComponent(dir), 'POST', { name });
    } catch (e) {
      showProgressError('New folder ' + name, e.message);
      return;
    }
    done(dir);
  });
}

function confirmRename(mode) {
  gid('rename-modal').classList.remove('open');
  const submit = _nameSubmit;
  _nameSubmit = null;
  const name = gid('rename-input').value.trim();
  if (mode === 'yes' && submit && name) submit(name);
}
onBackdropClick(gid('rename-modal'), () => confirmRename('cancel'));

gid('rename-input').addEventListener('keydown', e => {
  if (e.key === 'Enter') confirmRename('yes');
});

async function doRename(path, newName) {
  try {
    const r = await fetch('api/fs?path=' + encodeURIComponent(path), {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ new_name: newName })
    });
    if (!r.ok) { showProgressError('Rename ' + newName, await r.text()); return; }
  } catch (e) {
    showProgressError('Rename ' + newName, String(e));
    return;
  }
  await _dropDanglingBookmark(path);
  navigateFiles(currentPath);
}

/* ── Move ────────────────────────────────── */
// moveEntries PATCHes /api/fs per entry with dest_dir, as one group. A
// single entry moves under newName when it differs from its name. A
// same-filesystem move finishes at once; a cross-filesystem move answers
// with a background task.
function moveEntries(entries, destDir, newName) {
  return _runFileGroup({
    verb: 'Moving',
    start: e => _fsRequest('api/fs?path=' + encodeURIComponent(e.path), 'PATCH', _destBody(e, destDir, newName)),
    after: e => _dropDanglingBookmark(e.path),
  }, entries);
}

/* ── Copy ────────────────────────────────── */
// copyEntries POSTs /api/fs/copy per entry as one group. Each copy is a
// background task. newName applies as in moveEntries.
function copyEntries(entries, destDir, newName) {
  return _runFileGroup({
    verb: 'Copying',
    start: e => _fsRequest('api/fs/copy?path=' + encodeURIComponent(e.path), 'POST', _destBody(e, destDir, newName)),
  }, entries);
}

function _destBody(e, destDir, newName) {
  const body = { dest_dir: destDir };
  if (newName && newName !== e.name) body.new_name = newName;
  return body;
}

function renderFileTree() {
  const permanent = [['/', '/ Root']];
  if (srvHome)    permanent.push([srvHome,    '$HOME']);
  if (srvScratch) permanent.push([srvScratch, '$SCRATCH']);
  let html = permanent.map(([p, label]) =>
    '<div class="tree-item ' + (p === currentPath ? 'active' : '') + '"' +
      ' onclick="navigateFiles(' + jsArg(p) + ')">' + escHtml(label) + '</div>'
  ).join('');
  if (fileBookmarks.length) {
    html += '<div class="tree-sep"></div>' + fileBookmarks.map(b =>
      '<div class="tree-item tree-item-bm ' + (b.path === currentPath ? 'active' : '') + '"' +
        ' draggable="true" data-path="' + escHtml(b.path) + '"' +
        ' onclick="navigateFiles(' + jsArg(b.path) + ')" title="' + escHtml(b.path) + '">' +
        '<span class="tree-item-label">' + escHtml(b.label || b.path) + '</span>' +
        '<button class="btn btn-ghost btn-sm tree-item-remove" onclick="event.stopPropagation();toggleBookmark(' + jsArg(b.path) + ')" title="Remove bookmark">' + iconSvg('close') + '</button>' +
      '</div>'
    ).join('');
  }
  gid('file-tree').innerHTML = html;
}

/* ── Bookmarks (server-persisted, not localStorage) ─── */
let fileBookmarks   = [];
let _bookmarksLoaded = false;

/* ── Reorder bookmarks by dragging ───────── */
// A bookmark row drags within the tree; a line shows whether it lands
// before or after the row under the pointer. The new order is applied at
// once and saved with PUT api/fs/bookmarks.
let _bmDragPath = null;
const _bmType = 'application/x-cnt-bookmark';

function _bmClearMarks() {
  document.querySelectorAll('#file-tree .drop-before,#file-tree .drop-after,#file-tree .dragging')
    .forEach(el => el.classList.remove('drop-before', 'drop-after', 'dragging'));
}

// _bmDropTarget returns the bookmark row under the pointer and whether the
// drop lands after it (pointer in its lower half).
function _bmDropTarget(e) {
  const row = e.target.closest('.tree-item-bm');
  if (!row || row.dataset.path === _bmDragPath) return null;
  const r = row.getBoundingClientRect();
  return { row, after: e.clientY > r.top + r.height / 2 };
}

gid('file-tree').addEventListener('dragstart', e => {
  const row = e.target.closest('.tree-item-bm');
  if (!row) return;
  _bmDragPath = row.dataset.path;
  e.dataTransfer.effectAllowed = 'move';
  e.dataTransfer.setData(_bmType, _bmDragPath);
  row.classList.add('dragging');
});

gid('file-tree').addEventListener('dragover', e => {
  if (!_bmDragPath) return;
  const t = _bmDropTarget(e);
  document.querySelectorAll('#file-tree .drop-before,#file-tree .drop-after')
    .forEach(el => el.classList.remove('drop-before', 'drop-after'));
  if (!t) return;
  e.preventDefault();
  e.dataTransfer.dropEffect = 'move';
  t.row.classList.add(t.after ? 'drop-after' : 'drop-before');
});

gid('file-tree').addEventListener('drop', async e => {
  if (!_bmDragPath) return;
  const t = _bmDropTarget(e);
  const moved = fileBookmarks.find(b => b.path === _bmDragPath);
  _bmClearMarks();
  _bmDragPath = null;
  if (!t || !moved) return;
  e.preventDefault();
  const rest = fileBookmarks.filter(b => b !== moved);
  let at = rest.findIndex(b => b.path === t.row.dataset.path);
  if (t.after) at++;
  const next = [...rest.slice(0, at), moved, ...rest.slice(at)];
  if (next.every((b, i) => b === fileBookmarks[i])) return;
  fileBookmarks = next;
  renderFileTree();
  try {
    const r = await fetch('api/fs/bookmarks', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ paths: next.map(b => b.path) })
    });
    if (!r.ok) throw new Error((await r.text()).trim());
    fileBookmarks = (await r.json()) || [];
  } catch (err) {
    showProgressError('Reorder bookmarks', String(err.message || err));
    _bookmarksLoaded = false;
    await loadFileBookmarks(); // back to the saved order
    return;
  }
  renderFileTree();
});

gid('file-tree').addEventListener('dragend', () => {
  _bmClearMarks();
  _bmDragPath = null;
});

async function loadFileBookmarks() {
  if (_bookmarksLoaded) return;
  _bookmarksLoaded = true;
  try {
    fileBookmarks = (await (await fetch('api/fs/bookmarks')).json()) || [];
  } catch { fileBookmarks = []; }
  renderFileTree();
  updateBookmarkStarBtn();
}

async function toggleBookmark(path) {
  if (!path) return;
  const existing = fileBookmarks.some(b => b.path === path);
  try {
    const r = existing
      ? await fetch('api/fs/bookmarks?path=' + encodeURIComponent(path), { method: 'DELETE' })
      : await fetch('api/fs/bookmarks', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ path })
        });
    if (!r.ok) { showProgressError('Bookmark', await r.text()); return; }
    fileBookmarks = (await r.json()) || [];
  } catch (e) {
    showProgressError('Bookmark', String(e));
    return;
  }
  renderFileTree();
  updateBookmarkStarBtn();
  renderFileListing(_lastEntries, _lastTruncated); // refresh per-row star icons too
}

function updateBookmarkStarBtn() {
  const btn = gid('bookmark-star-btn');
  if (!btn) return;
  const starred = fileBookmarks.some(b => b.path === currentPath);
  btn.innerHTML = iconSvg('star', null, starred);
  btn.classList.toggle('starred', starred);
  btn.title = starred ? 'Remove bookmark' : 'Bookmark this folder';
}

function setShowHidden(val, save) {
  showHiddenFiles = val;
  if (save) localStorage.setItem('showHiddenFiles', val);
  const cb1 = gid('show-hidden-files');
  const cb2 = gid('fp-show-hidden');
  if (cb1) cb1.checked = val;
  if (cb2) cb2.checked = val;
  navigateFiles(currentPath || '/');
  const fpModal = gid('fp-modal');
  if (fpModal && fpModal.classList.contains('open') && fpPath) fpNavigate(fpPath);
}

/* ── Upload ──────────────────────────────── */
let _pendingUpload      = null; // [{file, relPath}] awaiting conflict resolution / upload
let _uploadConflictResolve = null; // resolves the promise inside resolveConflictsSequentially
let _uploadBusy  = false; // true from file selection through the end of the XHR (covers the conflict-resolution modal too)
let _uploadQueue = [];    // [{items, pill}] uploads picked/dropped while one was already in flight

// Only one upload runs at a time; a pick/drop while busy is queued with
// its own "Queued…" pill and starts automatically when the current upload
// finishes.
function _setUploadBusy(busy) {
  _uploadBusy = busy;
  if (!busy && _uploadQueue.length) {
    const next = _uploadQueue.shift();
    next.pill.el.remove();
    startUpload(next.items);
  }
}

function handleUploadInputChange(inputEl, isDir) {
  const files = Array.from(inputEl.files || []);
  inputEl.value = ''; // allow re-selecting the same file(s) later
  if (!files.length) return;
  startUpload(files.map(f => ({ file: f, relPath: f.webkitRelativePath || f.name })));
}

// startUpload runs the upload flow (conflict check → resolution → XHR) for
// items = [{file, relPath}]; queues if an upload is already in flight.
function startUpload(items) {
  if (!items.length) return;
  if (_uploadBusy) { _enqueueUpload(items); return; }
  _pendingUpload = items;
  _setUploadBusy(true);
  checkUploadConflicts();
}

function _enqueueUpload(items) {
  const label = items.length === 1 ? items[0].relPath : items.length + ' items';
  let entry;
  const pill = openBarProgress('Queued: ' + label, null, null, {
    onCancel: () => {
      _uploadQueue = _uploadQueue.filter(q => q !== entry);
      pill.el.remove();
    },
  });
  pill.el.querySelector('.prog-pill-label').textContent = 'Queued…';
  entry = { items, pill };
  _uploadQueue.push(entry);
}

/* ── Drag-and-drop upload ─────────────────── */
// _readAllDirEntries reads all entries out of a DirectoryReader, calling
// readEntries() until it returns an empty batch (Chrome caps each call at
// ~100 results).
function _readAllDirEntries(reader) {
  return new Promise((resolve, reject) => {
    let all = [];
    (function readBatch() {
      reader.readEntries(entries => {
        if (!entries.length) { resolve(all); return; }
        all = all.concat(entries);
        readBatch();
      }, reject);
    })();
  });
}

function _fileFromEntry(entry) {
  return new Promise((resolve, reject) => entry.file(resolve, reject));
}

// _walkDroppedEntry recursively walks a dropped FileSystemEntry, appending
// {file, relPath} pairs to out.
async function _walkDroppedEntry(entry, basePath, out) {
  if (entry.isFile) {
    const file = await _fileFromEntry(entry);
    out.push({ file, relPath: basePath + entry.name });
  } else if (entry.isDirectory) {
    const entries = await _readAllDirEntries(entry.createReader());
    for (const child of entries) {
      await _walkDroppedEntry(child, basePath + entry.name + '/', out);
    }
  }
}

const _dropZone = gid('file-list-wrap');
let _dragDepth = 0; // counts nested dragenter/dragleave so the highlight doesn't flicker over child rows

// dragover/dragenter must call preventDefault() to mark the element as a
// valid drop target — otherwise the browser handles the drop itself and
// navigates to the dropped file.
_dropZone.addEventListener('dragover', e => {
  if (!e.dataTransfer.types.includes('Files')) return;
  e.preventDefault();
});

_dropZone.addEventListener('dragenter', e => {
  if (!e.dataTransfer.types.includes('Files')) return;
  e.preventDefault();
  _dragDepth++;
  _dropZone.classList.add('drag-over');
});

_dropZone.addEventListener('dragleave', () => {
  _dragDepth = Math.max(0, _dragDepth - 1);
  if (_dragDepth === 0) _dropZone.classList.remove('drag-over');
});

_dropZone.addEventListener('drop', async e => {
  e.preventDefault();
  _dragDepth = 0;
  _dropZone.classList.remove('drag-over');

  const dtItems = e.dataTransfer.items;
  if (!dtItems || !dtItems.length) return;
  const entries = Array.from(dtItems)
    .map(it => (it.webkitGetAsEntry ? it.webkitGetAsEntry() : null))
    .filter(Boolean);
  if (!entries.length) return;

  const items = [];
  for (const entry of entries) {
    await _walkDroppedEntry(entry, '', items);
  }
  startUpload(items);
});

async function checkUploadConflicts() {
  try {
    const r = await fetch('api/fs/upload/check?dest=' + encodeURIComponent(currentPath), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ paths: _pendingUpload.map(p => p.relPath) })
    });
    if (!r.ok) { showProgressError('Upload', await r.text()); _pendingUpload = null; _setUploadBusy(false); return; }
    const { conflicts } = await r.json();
    const skip = await resolveConflictsSequentially(conflicts || []);
    if (skip === null) { _pendingUpload = null; _setUploadBusy(false); return; } // cancelled
    doUpload(skip);
  } catch (e) {
    showProgressError('Upload', String(e));
    _pendingUpload = null;
    _setUploadBusy(false);
  }
}

// Walks conflicting relative paths one at a time via #upload-conflict-modal,
// honoring Yes / Yes to All / No / No to All / Cancel (classic Explorer/Finder
// style). Returns a Set of relPaths to skip, or null if the user cancelled.
function resolveConflictsSequentially(conflicts) {
  if (!conflicts.length) return Promise.resolve(new Set());
  return new Promise(resolve => {
    const skip = new Set();
    let forceMode = null; // 'yes' | 'no' once a "to All" choice is made
    let i = 0;
    function next() {
      if (i >= conflicts.length) { resolve(skip); return; }
      const relPath = conflicts[i++];
      if (forceMode === 'yes') { next(); return; }
      if (forceMode === 'no')  { skip.add(relPath); next(); return; }
      const remaining = conflicts.length - i + 1;
      gid('upload-conflict-path').textContent = relPath;
      gid('upload-conflict-yes-all-btn').style.display = remaining > 1 ? '' : 'none';
      gid('upload-conflict-no-all-btn').style.display  = remaining > 1 ? '' : 'none';
      gid('upload-conflict-modal').classList.add('open');
      _uploadConflictResolve = mode => {
        gid('upload-conflict-modal').classList.remove('open');
        if (mode === 'cancel')  { resolve(null); return; }
        if (mode === 'yes-all') { forceMode = 'yes'; next(); return; }
        if (mode === 'no-all')  { forceMode = 'no'; skip.add(relPath); next(); return; }
        if (mode === 'no') skip.add(relPath);
        next();
      };
    }
    next();
  });
}

function resolveUploadConflict(mode) {
  if (_uploadConflictResolve) {
    const resolve = _uploadConflictResolve;
    _uploadConflictResolve = null;
    resolve(mode);
  }
}
// Clicking the backdrop cancels the conflict flow (the generic .modal-backdrop
// click handler in app.js only hides the modal — it doesn't resolve our promise).
onBackdropClick(gid('upload-conflict-modal'), () => resolveUploadConflict('cancel'));

function doUpload(skipSet) {
  const items = _pendingUpload.filter(p => !skipSet.has(p.relPath));
  _pendingUpload = null;
  if (!items.length) { _setUploadBusy(false); return; }
  // relPath goes in the field *name*, not the filename: the server relies on
  // this because Go's mime/multipart strips any "/" from Part.FileName() but
  // leaves Part.FormName() untouched (see api_files_upload.go).
  const fd = new FormData();
  items.forEach(p => fd.append(p.relPath, p.file, p.file.name));

  const title = items.length === 1 ? 'Uploading ' + items[0].relPath : 'Uploading ' + items.length + ' items';
  let xhr; // declared before openBarProgress so the onCancel closure can reach it
  // No taskId: progress comes from the XHR's upload events, so the pill is
  // driven manually via bar.update()/bar.done(); onCancel aborts the XHR.
  const bar = openBarProgress(title, null, null, {
    formatLabel: (cur, tot) => fmtSize(cur) + ' / ' + fmtSize(tot),
    onCancel: () => xhr && xhr.abort(),
  });

  xhr = new XMLHttpRequest();
  xhr.open('POST', 'api/fs/upload?dest=' + encodeURIComponent(currentPath) + '&overwrite=true');
  xhr.upload.onprogress = e => {
    if (e.lengthComputable) bar.update(e.loaded, e.total);
  };
  xhr.onload = () => {
    _setUploadBusy(false);
    if (xhr.status >= 200 && xhr.status < 300) {
      bar.done(true);
      navigateFiles(currentPath);
    } else {
      bar.done(false, xhr.responseText || 'Upload failed');
    }
  };
  xhr.onerror = () => { _setUploadBusy(false); bar.done(false, 'Network error'); };
  xhr.onabort = () => { _setUploadBusy(false); bar.done(false, 'Cancelled'); navigateFiles(currentPath); };
  xhr.send(fd);
}

/* ── File Picker Modal ───────────────────── */
// _normPath strips trailing slashes, keeping "/" for the root.
function _normPath(path) {
  return (path || '').replace(/\/+$/, '') || '/';
}

function _parentDir(path) {
  const trimmed = _normPath(path);
  if (trimmed === '/') return '/';
  const parent = trimmed.replace(/\/[^/]+$/, '');
  return parent || '/';
}

function openFilePicker(targetId, mode, fallbackId, suffix) {
  if ((targetId === 'cfg-cwd' || targetId === 'cfg-overlay') &&
      ((typeof _startBusy !== 'undefined' && _startBusy) ||
       (typeof _formOpen !== 'undefined' && _formOpen) ||
       (typeof _opRunning !== 'undefined' && _opRunning))) {
    return;
  }
  _fpOnSelect = null; // this is form-fill mode, not callback mode
  _fpSetNameRow(null);
  fpTargetId = targetId;
  fpMode     = mode;
  fpSuffix   = suffix || '';
  const targetPath   = gid(targetId)?.value || '';
  const fallbackPath = (fallbackId && gid(fallbackId)?.value) || '';
  fpPath = mode === 'file' && targetPath
    ? _parentDir(targetPath)
    : (targetPath || fallbackPath || srvScratch || srvHome || '/');
  gid('fp-title').textContent = mode === 'dir' ? 'Select Directory' : 'Select File';
  const selDirBtn = gid('fp-select-dir-btn');
  if (selDirBtn) selDirBtn.style.display = mode === 'file' ? 'none' : '';
  loadFileBookmarks(); // for Go to, even if the Files tab was never visited
  fpNavigate(fpPath);
  gid('fp-modal').classList.add('open');
}

// openFilePickerForCallback opens the directory-picker modal and invokes
// onSelect(path, newName) with the chosen directory, instead of filling a
// form field like openFilePicker. Always dir mode. opts.name prefills an
// editable Name field (rename on move/copy); newName is undefined when the
// field is hidden or left empty.
function openFilePickerForCallback(initialPath, title, onSelect, opts) {
  fpTargetId  = '';
  fpMode      = 'dir';
  fpSuffix    = '';
  _fpOnSelect = onSelect;
  _fpSetNameRow(opts && opts.name);
  fpPath = initialPath || srvScratch || srvHome || '/';
  gid('fp-title').textContent = title || 'Select Directory';
  const selDirBtn = gid('fp-select-dir-btn');
  if (selDirBtn) selDirBtn.style.display = '';
  loadFileBookmarks();
  fpNavigate(fpPath);
  gid('fp-modal').classList.add('open');
}

// fpToggleGoto opens the picker's "Go to" menu under its button: the
// shortcuts (Root/$HOME/$SCRATCH) and the bookmarks.
function fpToggleGoto(ev) {
  ev.stopPropagation();
  const reopening = _rowMenuEl && _rowMenuEl.dataset.path === 'goto';
  closeRowMenu();
  if (reopening) return;
  const item = (path, label) =>
    '<div class="row-menu-item' + (path === fpPath ? ' on' : '') + '" title="' + escHtml(path) +
      '" onclick="closeRowMenu();fpNavigate(' + jsArg(path) + ')">' + escHtml(label) + '</div>';
  const shortcuts = [['/', '/ Root']];
  if (srvHome)    shortcuts.push([srvHome,    '$HOME']);
  if (srvScratch) shortcuts.push([srvScratch, '$SCRATCH']);
  let html = '<div class="row-menu-hdr">Shortcuts</div>' + shortcuts.map(s => item(...s)).join('');
  if (fileBookmarks.length) {
    html += '<div class="row-menu-sep"></div><div class="row-menu-hdr">Bookmarks</div>' +
      fileBookmarks.map(b => item(b.path, b.label || b.path)).join('');
  }
  const rect = ev.currentTarget.getBoundingClientRect();
  _openMenuAt({ top: rect.bottom + 4, above: rect.top - 4, left: rect.left }, html, 'goto');
  _rowMenuEl.classList.add('pick-menu');
}

function _renderFpBreadcrumb(path) { _renderBreadcrumb('fp-bc', path, 'fpNavigate'); }

let _fpController = null; // AbortController for the in-flight fpNavigate request

async function fpNavigate(path) {
  if (_fpController) _fpController.abort();
  _fpController = new AbortController();
  fpPath = path;
  const url = path ? 'api/fs?path=' + encodeURIComponent(path) : 'api/fs';
  try {
    const r = await fetch(url, { signal: _fpController.signal });
    if (!r.ok) {
      const msg = (await r.text()).trim();
      gid('fp-body').innerHTML =
        '<div class="modal-error">' + escHtml(msg || 'Error loading directory') + '</div>';
      return;
    }
    const entries = (await r.json()) || [];
    // Resolve actual path from API response
    if (entries.length > 0) {
      fpPath = entries[0].path.replace(/\/[^/]+$/, '') || '/';
    }
    _renderFpBreadcrumb(fpPath);
    _setVal('fp-path-input', fpPath);
    gid('fp-new-folder-btn').hidden = fpMode !== 'dir';
    const dirs  = entries.filter(e =>  e.is_dir && (showHiddenFiles || !e.name.startsWith('.')));
    const files = fpMode !== 'dir' ? entries.filter(e => !e.is_dir && (showHiddenFiles || !e.name.startsWith('.')) && (!fpSuffix || e.name.endsWith(fpSuffix))) : [];
    gid('fp-body').innerHTML =
      dirs.map(d =>
        '<div class="modal-row" onclick="fpNavigate(' + jsArg(d.path) + ')">' +
          '<span class="modal-row-icon">' + iconSvg('folder', 'icon-folder', true) + '</span>' +
          '<span class="modal-row-name">' + escHtml(d.name) + '</span>' +
          '<span class="modal-row-sel">' + iconSvg('chevron_right') + '</span>' +
        '</div>'
      ).join('') +
      files.map(f =>
        '<div class="modal-row" onclick="fpSelectDir(' + jsArg(f.path) + ')">' +
          '<span class="modal-row-icon">' + iconSvg('draft') + '</span>' +
          '<span class="modal-row-name">' + escHtml(f.name) + '</span>' +
          '<span class="modal-row-size">' + fmtSize(f.size) + '</span>' +
          '<span class="modal-row-sel">' +
            '<button class="btn btn-sm btn-primary" onclick="event.stopPropagation();fpSelectDir(' + jsArg(f.path) + ')">Select</button>' +
          '</span></div>'
      ).join('') ||
      '<div class="modal-empty">Empty directory</div>';
  } catch(err) {
    if (err.name === 'AbortError') return;
    gid('fp-body').innerHTML =
      '<div class="modal-error">Error loading directory</div>';
  }
}

// _fpSetNameRow shows the picker's Name field prefilled with name, or
// hides it when name is falsy.
function _fpSetNameRow(name) {
  gid('fp-name-row').hidden = !name;
  gid('fp-name-input').value = name || '';
}

gid('fp-name-input').addEventListener('keydown', e => {
  if (e.key === 'Enter') fpSelect();
});

function fpSelectDir(path) {
  if (_fpOnSelect) {
    const cb = _fpOnSelect;
    _fpOnSelect = null;
    const newName = gid('fp-name-row').hidden ? '' : gid('fp-name-input').value.trim();
    closeModal('fp-modal');
    cb(path, newName || undefined);
    return;
  }
  _setVal(fpTargetId, path);
  const e = gid(fpTargetId);
  if (e) e.dispatchEvent(new Event('input'));
  closeModal('fp-modal');
}
function fpSelect() { fpSelectDir(fpPath); }
