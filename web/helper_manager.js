/* ── Helper manager ──────────────────────── */
// A modal with two tabs: the helpers the sources offer, and the helpers installed by directory.
// The lists come from GET /api/helpers/manager. Add, Upgrade and Remove post to
// /api/helpers/{add,upgrade,remove} and follow the task's log.
let _hm = null;       // last response of /api/helpers/manager
let _hmTab = 'available';
let _hmShownAvail = [];
let _hmShownInstalled = [];

function openHelperManager() {
  gid('hm-search').value = '';
  hmSwitchTab('available');
  gid('hm-modal').classList.add('open');
  hmLoad();
}

// hmLoad fetches the manager lists and draws them. A quiet load keeps the
// current lists on screen until the new ones arrive, so a change does not blank
// the modal; on failure it shows the error as a load does.
async function hmLoad(quiet) {
  if (!quiet || !_hm) {
    gid('hm-available-list').innerHTML = '<div class="modal-empty">Loading…</div>';
    gid('hm-installed-list').innerHTML = '<div class="modal-empty">Loading…</div>';
  }
  try {
    const r = await fetch('api/helpers/manager');
    if (!r.ok) throw new Error(await refusal(r));
    _hm = await r.json();
  } catch (e) {
    _hm = null;
    gid('hm-available-list').innerHTML = '<div class="modal-empty">' + escHtml(errText(e)) + '</div>';
    gid('hm-installed-list').innerHTML = '';
    return;
  }
  hmRender();
}

function hmSwitchTab(tab) {
  _hmTab = tab;
  ['available', 'installed'].forEach(t => {
    gid('hm-tab-' + t + '-btn').classList.toggle('active', t === tab);
    gid('hm-tab-' + t).classList.toggle('active', t === tab);
  });
  hmRender();
}

function _hmBadge(state) {
  if (state === 'newer') return '<span class="badge badge-amber">newer version</span>';
  if (state === 'added') return '<span class="badge badge-green">added</span>';
  return '';
}

// _hmNeeds is the badge of a copy this client is too old for.
function _hmNeeds(label, release) {
  return release ? '<span class="badge badge-grey">' + label + ' CNT ' + escHtml(release) + '</span>' : '';
}

// _hmOfferState is the state of an offered helper in the layer an Add would go
// to: the selected layer, else the default one. It is "added" or "newer" when
// that layer already holds the helper, and "" when it does not. With no
// known layer it is the state across every layer.
function _hmOfferState(offer) {
  const layer = _hmLayer || _hm.default_layer || '';
  if (!layer) return offer.state;
  for (const g of _hm.installed) {
    if (g.layer !== layer) continue;
    const s = g.scripts.find(x => x.name === offer.name && x.added);
    if (s) return s.newer ? 'newer' : 'added';
  }
  return '';
}

function hmRender() {
  if (!_hm) return;
  const terms = searchTerms(gid('hm-search').value);
  const match = h => !terms.length || matchesAllTerms(h.name + ' ' + (h.description || ''), terms);

  // Available
  _hmShownAvail = _hm.offered.filter(match);
  let html = '';
  if (_hm.offered_error) {
    html += '<div class="modal-empty">' + escHtml(_hm.offered_error) + '</div>';
  } else if (!_hmShownAvail.length) {
    html += '<div class="modal-empty">' + (terms.length ? 'No matches.' : 'No helpers offered.') + '</div>';
  }
  html += _hmShownAvail.map((h, i) => {
    const state = _hmOfferState(h);
    const needs = state ? '' : h.needs;
    return '<div class="modal-row">' +
      '<span class="modal-row-name"><span class="oc-row-name">' + escHtml(h.name) + '</span>' +
        (h.description ? '<span class="oc-description">' + escHtml(h.description) + '</span>' : '') + '</span>' +
      '<span class="modal-row-size">' + _hmBadge(state) + _hmNeeds('needs', needs) + '</span>' +
      (state || needs ? '' : '<button class="btn btn-sm btn-primary" onclick="hmAdd(' + i + ')">Add</button>') +
    '</div>';
  }).join('');
  gid('hm-available-list').innerHTML = html;

  // Installed
  _hmShownInstalled = [];
  html = '';
  for (const g of _hm.installed) {
    const rows = g.scripts.filter(match);
    if (!rows.length) continue;
    html += '<div class="oc-group-hdr">' + escHtml(g.layer) + '</div>';
    for (const s of rows) {
      const i = _hmShownInstalled.push({ layer: g.layer, script: s }) - 1;
      html += '<div class="modal-row">' +
        '<span class="modal-row-name"><span class="oc-row-name">' + escHtml(s.name) + '</span>' +
          (s.description ? '<span class="oc-description">' + escHtml(s.description) + '</span>' : '') + '</span>' +
        '<span class="modal-row-size">' +
          (s.hidden_by ? '<span class="badge badge-grey" title="' + escHtml(s.hidden_by) + '">hidden</span>' : '') +
          _hmNeeds('newer needs', s.needs) + '</span>' +
        (s.newer ? '<button class="btn btn-sm btn-upgrade" onclick="hmUpgrade(' + i + ')">Upgrade</button>' : '') +
        (s.added ? '<button class="btn btn-sm btn-flat btn-icon btn-icon-danger" title="Remove" onclick="hmRemove(' + i + ')">' + iconSvg('delete') + '</button>' : '') +
      '</div>';
    }
  }
  if (!html) html = '<div class="modal-empty">' + (terms.length ? 'No matches.' : 'No helpers installed.') + '</div>';
  gid('hm-installed-list').innerHTML = html;

  const outdated = _hm.installed.reduce((n, g) => n + g.scripts.filter(s => s.newer).length, 0);
  gid('hm-tab-installed-btn').textContent = 'Installed' + (outdated ? ' (' + outdated + ' to upgrade)' : '');
  gid('hm-upgrade-all').hidden = !outdated || _hmTab !== 'installed';

  const layers = _hm.layers || [];
  if (!layers.includes(_hmLayer)) _hmLayer = '';
  gid('hm-layer').innerHTML = escHtml(_hmLayer || 'default') + iconSvg('expand_more');
  gid('hm-layer-wrap').hidden = layers.length < 2 || _hmTab !== 'available';
}

// _hmLayer is the layer an Add goes to. "" is the default one.
let _hmLayer = '';

// hmToggleLayer opens the "Add to" menu under its button.
function hmToggleLayer(ev) {
  ev.stopPropagation();
  const reopening = _rowMenuEl && _rowMenuEl.dataset.path === 'layer';
  closeRowMenu();
  if (reopening) return;
  const html = ['', ...(_hm.layers || [])].map(l =>
    '<div class="row-menu-item' + (l === _hmLayer ? ' on' : '') + '" onclick="closeRowMenu();hmSetLayer(' + jsArg(l) + ')">' +
      escHtml(l || 'default') + '</div>').join('');
  const rect = ev.currentTarget.getBoundingClientRect();
  _openMenuAt({ top: rect.bottom + 4, above: rect.top - 4, left: rect.left }, html, 'layer');
  _rowMenuEl.classList.add('pick-menu');
}

function hmSetLayer(layer) {
  _hmLayer = layer;
  hmRender();
}

// hmPost posts a change and follows its task, then quietly reloads the manager
// lists and the Start page's helper list. The server has already dropped its
// cached helper list, so neither reload is forced, and the scheduler options
// on the Start page are left alone.
async function hmPost(title, url, body) {
  let r;
  try {
    r = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
  } catch (e) { showProgressError(title, errText(e)); return; }
  if (!r.ok) { showProgressError(title, await refusal(r)); return; }
  const { id } = await r.json();
  openLogProgress(title, id, async () => {
    await hmLoad(true);
    _helpersLoaded = false;
    await loadHelpers();
  });
}

// A layer the server cannot parse is sent as no layer.
function _hmLayerArg(layer) { return layer === 'unknown' ? '' : layer; }

function hmAdd(i) {
  const h = _hmShownAvail[i];
  hmPost('Adding ' + h.name, 'api/helpers/add', { names: [h.name], layer: _hmLayer });
}

function hmUpgrade(i) {
  const { layer, script } = _hmShownInstalled[i];
  hmPost('Upgrading ' + script.name, 'api/helpers/upgrade', { names: [script.name], layer: _hmLayerArg(layer) });
}

async function hmRemove(i) {
  const { layer, script } = _hmShownInstalled[i];
  const ok = await askConfirm('Remove helper "' + script.name + '" from the ' + layer + ' layer? A helper already running keeps its own copy.',
    { title: 'Remove helper', okLabel: 'Remove', danger: true });
  if (!ok) return;
  hmPost('Removing ' + script.name, 'api/helpers/remove', { names: [script.name], layer: _hmLayerArg(layer) });
}

// hmKeptReason says why an upgrade leaves an added helper as it is.
function hmKeptReason(p) {
  switch (p.action) {
    case 'edited':     return 'edited since it was added';
    case 'dropped':    return 'no source offers it any more';
    case 'unwritable': return 'you cannot write the ' + p.layer + ' layer';
    case 'newer':      return 'the new copy needs CNT ' + p.needs;
  }
  return 'it cannot be read';
}

// hmUpgradeAll shows what an upgrade of every added helper would do, and asks before it does it.
async function hmUpgradeAll() {
  let plan;
  try {
    const r = await fetch('api/helpers/upgrade', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ dry_run: true }),
    });
    if (!r.ok) throw new Error(await refusal(r));
    plan = (await r.json()).items;
  } catch (e) { showProgressError('Upgrading helpers', errText(e)); return; }

  const replace = plan.filter(p => p.action === 'replace');
  const kept = plan.filter(p => p.action !== 'replace' && p.action !== 'current')
    .map(p => '  ' + p.name + ': ' + hmKeptReason(p)).join('\n');
  if (!replace.length) {
    showNotice('Nothing to replace.' + (kept ? '\n\nKept:\n' + kept : ''), 'Upgrade helpers');
    return;
  }
  let msg = 'Replace ' + (replace.length === 1 ? '1 helper' : replace.length + ' helpers') + '?\n' +
    replace.map(p => '  ' + p.name + '  (' + p.layer + ')').join('\n');
  if (kept) msg += '\n\nKept:\n' + kept;
  if (!(await askConfirm(msg, { title: 'Upgrade helpers', okLabel: 'Upgrade' }))) return;
  hmPost('Upgrading helpers', 'api/helpers/upgrade', {});
}
