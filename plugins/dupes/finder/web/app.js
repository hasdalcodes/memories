// Duplicates page (plugin "dupes"): find look-alike photos, review them in
// groups around a suggested keeper, and move the others to the Trash.
import { api } from '/js/api.js';
import { h, fill, toast, thumbURL, fmtBytes, fmtLocal, modal } from '/js/dom.js';
import { undoToast } from '/js/components/fileops.js';

const STRICT = [[4, 'strict'], [8, 'normal'], [12, 'loose'], [16, 'very loose']];
const strictLabel = (d) => (STRICT.find(([n]) => d <= n) || STRICT[STRICT.length - 1])[1];
const PAGE = 30;
const STORE = 'dupes.distance';

function savedDistance(def) {
  try { const v = parseInt(localStorage.getItem(STORE), 10); return Number.isFinite(v) ? v : def; } catch { return def; }
}

const fmtSeconds = (s) => s < 60 ? `${s} s` : s < 3600 ? `${Math.round(s / 60)} min` : s < 86400 ? `${Math.round(s / 3600)} h` : `${Math.round(s / 86400)} d`;
const fmtMeters = (m) => m < 1000 ? `${Math.round(m)} m` : `${(m / 1000).toFixed(m < 10000 ? 1 : 0)} km`;
const plural = (n, one, many) => `${n.toLocaleString()} ${n === 1 ? one : many}`;

export async function render(el, { api: base }) {
  const css = h('link', { rel: 'stylesheet', href: new URL('app.css', import.meta.url).href });
  document.head.append(css);
  const call = (path, opts) => api(base + path, opts);

  const statusBox = h('div', { class: 'dupes-status' });
  const controls = h('div', { class: 'row wrap dupes-controls' });
  const summary = h('div', { class: 'row wrap dupes-summary' });
  const list = h('div', { class: 'dupes-list' });
  const more = h('button', { type: 'button', hidden: true, onclick: () => loadGroups(true) }, 'Show more groups');
  el.append(h('h1', {}, 'Duplicates'),
    h('p', { class: 'muted' }, 'Photos that look alike, in any of your folders. In each group the best copy is picked to keep; the others can go to the Trash (you can undo it). The kept photo takes over their tags, albums and any missing location, date, title or description.'),
    statusBox, controls, summary, list, more);

  let st = null;
  let distance = 8;
  let groups = [];
  let total = 0;
  let jobTimer = null;
  let gone = false;
  // Per group (by key): the user's choice, when it differs from the suggestion.
  const choice = new Map();

  // --- status and hashing ---------------------------------------------------
  async function loadStatus() {
    try { st = await call('/status'); } catch (e) { toast(e.message, true); return; }
    if (!choice.size && !groups.length) distance = Math.min(savedDistance(st.default_distance), st.max_distance);
    drawStatus();
    drawControls();
    if (st.job) watchJob(st.job);
  }

  function drawStatus(progress) {
    const searching = progress !== undefined;
    const parts = [plural(st.photos, 'photo', 'photos')];
    if (st.photos) parts.push(`${st.hashed.toLocaleString()} checked`);
    if (st.stale) parts.push(`${st.stale.toLocaleString()} not checked yet`);
    if (st.failed) parts.push(`${st.failed.toLocaleString()} could not be read`);
    fill(statusBox,
      h('div', { class: 'row wrap' },
        h('span', {}, parts.join(' · ')),
        st.last_run ? h('span', { class: 'muted small' }, 'Last search ' + new Date(st.last_run * 1000).toLocaleString()) : null,
        h('span', { class: 'spacer' }),
        h('button', { type: 'button', class: 'primary', disabled: searching || !st.photos || undefined, onclick: startScan },
          searching ? 'Searching…' : st.hashed ? 'Find duplicates again' : 'Find duplicates')),
      searching ? h('progress', { max: '1', value: String(progress || 0), class: 'dupes-progress', 'aria-label': 'Search progress' }) : null,
      !st.hashed && !searching ? h('p', { class: 'muted' }, st.photos
        ? 'Press “Find duplicates” to compare your photos. The first search looks at every photo, so it can take a few minutes; later ones only look at new or changed photos.'
        : 'There are no photos in your library yet.') : null);
  }

  async function startScan() {
    try {
      const r = await call('/scan', { method: 'POST' });
      watchJob(r.job);
    } catch (e) { toast(e.message, true); }
  }

  async function watchJob(id) {
    clearTimeout(jobTimer);
    if (gone) return;
    let job;
    try { job = await api(`/jobs/${id}`); } catch (e) { toast(e.message, true); return; }
    if (job.status === 'running' || job.status === 'queued') {
      drawStatus(job.progress);
      jobTimer = setTimeout(() => watchJob(id), 700);
      return;
    }
    if (job.status === 'failed') toast('The search failed: ' + (job.error || 'unknown error'), true);
    try { st = await call('/status'); } catch { /* keep the old one */ }
    st.job = null;
    drawStatus();
    drawControls();
    choice.clear();
    loadGroups();
  }

  // --- strictness and summary ------------------------------------------------
  let slideTimer = null;
  function drawControls() {
    if (!st?.hashed) { fill(controls); return; }
    const out = h('output', { class: 'nowrap' });
    const showVal = () => { out.textContent = `${strictLabel(distance)} (≤ ${distance} of 64 bits differ)`; };
    const slider = h('input', { type: 'range', min: '0', max: String(st.max_distance), step: '1', value: String(distance), 'aria-label': 'Strictness' });
    slider.addEventListener('input', () => {
      distance = +slider.value;
      showVal();
      try { localStorage.setItem(STORE, String(distance)); } catch { /* private window */ }
      clearTimeout(slideTimer);
      slideTimer = setTimeout(() => { choice.clear(); loadGroups(); }, 250);
    });
    showVal();
    fill(controls,
      h('label', { class: 'row dupes-strict' }, h('span', {}, 'Strict'), slider, h('span', {}, 'Loose')), out,
      h('span', { class: 'spacer' }),
      h('button', { type: 'button', class: 'link', onclick: showDismissed }, 'Not-duplicates list…'));
  }

  function drawSummary(r) {
    if (!r.total) { fill(summary, h('p', { class: 'muted' }, 'No duplicates found at this strictness.')); return; }
    fill(summary,
      h('span', {}, `${plural(r.total, 'group', 'groups')} · ${plural(r.removable, 'photo', 'photos')} can be removed (${fmtBytes(r.bytes)})`),
      h('span', { class: 'spacer' }),
      h('button', { type: 'button', class: 'danger', disabled: !r.removable || undefined, onclick: removeAll }, 'Remove all suggested…'));
  }

  // --- groups -----------------------------------------------------------------
  async function loadGroups(append = false) {
    if (!st?.hashed) { fill(list); fill(summary); more.hidden = true; return; }
    const offset = append ? groups.length : 0;
    let r;
    try { r = await call(`/groups?distance=${distance}&offset=${offset}&limit=${PAGE}`); } catch (e) { toast(e.message, true); return; }
    if (r.distance !== distance) return; // the slider moved meanwhile
    groups = append ? groups.concat(r.groups) : r.groups;
    total = r.total;
    drawSummary(r);
    if (!append) list.replaceChildren();
    for (const g of r.groups) list.append(groupCard(g));
    more.hidden = groups.length >= total;
    more.textContent = `Show more groups (${(total - groups.length).toLocaleString()} left)`;
  }

  const stateOf = (g) => choice.get(g.key) || { keep: g.keep, remove: new Set(g.members.filter((m) => !m.keeper && !m.read_only).map((m) => m.id)) };

  function groupCard(g) {
    const card = h('section', { class: 'panel dupes-group', 'data-key': String(g.key) });
    const redraw = () => card.replaceWith(groupCard(g));
    const s = stateOf(g);
    const setState = (ns) => { choice.set(g.key, ns); redraw(); };
    const removing = g.members.filter((m) => s.remove.has(m.id));
    const bytes = removing.reduce((n, m) => n + m.size, 0);

    const tiles = g.members.map((m) => {
      const isKeep = m.id === s.keep;
      const keepRadio = h('input', { type: 'radio', name: `keep-${g.key}`, checked: isKeep || undefined, 'aria-label': `Keep ${m.name}`,
        onchange: () => { const rm = new Set(s.remove); rm.delete(m.id); setState({ keep: m.id, remove: rm }); } });
      const rmBox = h('input', { type: 'checkbox', checked: s.remove.has(m.id) || undefined, disabled: isKeep || !!m.read_only || undefined,
        'aria-label': `Remove ${m.name}`, title: m.read_only ? `Can't be removed: ${m.read_only}` : '',
        onchange: (e) => { const rm = new Set(s.remove); if (e.target.checked) rm.add(m.id); else rm.delete(m.id); setState({ keep: s.keep, remove: rm }); } });
      const facts = [];
      if (m.identical) facts.push(h('span', { class: 'chip dupes-chip good' }, 'identical file'));
      if (m.edited_copy) facts.push(h('span', { class: 'chip dupes-chip' }, 'edited copy'));
      if (!m.keeper && !m.identical) facts.push(h('span', { class: 'chip dupes-chip' }, m.distance === 0 ? 'looks the same' : `${m.distance} bit${m.distance === 1 ? '' : 's'} apart`));
      if (m.seconds != null) facts.push(h('span', { class: 'chip dupes-chip' }, m.seconds <= 2 ? 'same moment' : fmtSeconds(m.seconds) + ' apart'));
      if (m.meters != null) facts.push(h('span', { class: 'chip dupes-chip' }, m.meters <= 100 ? 'same place' : fmtMeters(m.meters) + ' away'));
      return h('figure', { class: 'dupes-tile' + (isKeep ? ' keep' : s.remove.has(m.id) ? ' remove' : '') },
        h('button', { type: 'button', class: 'dupes-thumb', title: 'Compare', onclick: () => compare(g, s.keep, m.id === s.keep ? null : m.id) },
          h('img', { src: thumbURL(m.id), alt: m.name, loading: 'lazy' })),
        h('figcaption', {},
          h('div', { class: 'row wrap dupes-pick' },
            h('label', { class: 'row' }, keepRadio, 'Keep'),
            isKeep ? null : h('label', { class: 'row' }, rmBox, 'Remove')),
          h('strong', { class: 'break' }, m.name),
          h('div', { class: 'muted small break' }, m.folder),
          h('div', { class: 'small' }, `${m.width && m.height ? `${m.width}×${m.height} · ` : ''}${fmtBytes(m.size)}`),
          h('div', { class: 'small' }, fmtLocal(m.taken_local), m.date_uncertain ? h('span', { class: 'warn' }, ' (guessed)') : null),
          h('div', { class: 'small muted' }, [m.camera, m.has_gps ? (m.gps_source === 'exif' ? 'camera location' : 'location') : 'no location'].filter(Boolean).join(' · ')),
          m.read_only ? h('div', { class: 'small warn' }, `Can't be removed: ${m.read_only}`) : null,
          facts.length ? h('div', { class: 'chips' }, facts) : null,
          m.id === s.keep ? null : h('button', { type: 'button', class: 'link small', onclick: () => notDup([s.keep, m.id], `${m.name} is no longer shown with this photo.`) }, 'Not a duplicate')));
    });

    card.append(
      h('div', { class: 'row wrap' },
        g.badges.map((b) => h('span', { class: 'chip dupes-chip' + (b === 'dates far apart' ? ' warnchip' : ' good') }, b)),
        h('span', { class: 'spacer' }),
        h('button', { type: 'button', onclick: () => compare(g, s.keep, null) }, 'Compare'),
        h('button', { type: 'button', onclick: () => notDup(g.members.map((m) => m.id), 'This group is no longer shown.') }, 'Not duplicates'),
        h('button', { type: 'button', class: 'danger', disabled: !removing.length || undefined, onclick: () => removeGroup(g, s) },
          removing.length ? `Remove ${removing.length} (${fmtBytes(bytes)})` : 'Nothing to remove')),
      h('div', { class: 'dupes-tiles' }, tiles));
    return card;
  }

  async function notDup(ids, msg) {
    try { await call('/dismiss', { method: 'POST', body: { ids } }); } catch (e) { toast(e.message, true); return; }
    toast(msg, false, { label: 'Undo', fn: async () => {
      const pairs = [];
      ids.forEach((a, i) => ids.slice(i + 1).forEach((b) => pairs.push([a, b])));
      await call('/undismiss', { method: 'POST', body: { pairs } });
      loadGroups();
    } });
    loadGroups();
  }

  function mergeText(m) {
    const parts = [];
    if (m.tags) parts.push(`tags (${m.tags})`);
    if (m.albums) parts.push(`albums (${m.albums})`);
    if (m.location) parts.push(`location (${m.location})`);
    if (m.date) parts.push(`date (${m.date})`);
    if (m.text) parts.push(`title or description (${m.text})`);
    return parts.length ? 'Kept photos take over ' + parts.join(', ') + '.' : 'Nothing needs to be taken over by the kept photos.';
  }

  async function confirmRemove(title, dry) {
    if (!dry.removed) {
      await modal(title, h('div', { class: 'stack' }, h('p', {}, 'Nothing can be removed.'),
        dry.problems.length ? h('ul', {}, dry.problems.slice(0, 20).map((p) => h('li', {}, p))) : null), [['OK', true, 'primary']]);
      return false;
    }
    return await modal(title, h('div', { class: 'stack' },
      h('p', {}, `${plural(dry.removed, 'photo', 'photos')} (${fmtBytes(dry.bytes)}) will be moved to the Trash. You can undo this, or restore them from the Trash until it is emptied.`),
      h('p', {}, mergeText(dry.merged)),
      dry.problems.length ? h('div', {}, h('p', { class: 'warn' }, `${plural(dry.problems.length, 'photo stays', 'photos stay')}:`),
        h('ul', { class: 'small' }, dry.problems.slice(0, 20).map((p) => h('li', {}, p)))) : null),
    [['Cancel', false], ['Move to Trash', true, 'danger']]);
  }

  async function finish(r) {
    if (r.problems.length) toast(`${r.problems.length} could not be removed: ${r.problems[0]}`, true);
    undoToast(`Moved ${plural(r.removed, 'duplicate', 'duplicates')} to the Trash`, r.op, () => { choice.clear(); reload(); });
    choice.clear();
    reload();
  }

  async function removeGroup(g, s) {
    const sets = [{ keep: s.keep, remove: [...s.remove] }];
    try {
      const dry = await call('/remove', { method: 'POST', body: { sets, dry_run: true } });
      if (!await confirmRemove('Remove duplicates?', dry)) return;
      finish(await call('/remove', { method: 'POST', body: { sets } }));
    } catch (e) { toast(e.message, true); }
  }

  async function removeAll() {
    const overrides = {};
    for (const [key, s] of choice) overrides[key] = { keep: s.keep, remove: [...s.remove] };
    const body = { distance, overrides };
    try {
      const dry = await call('/remove-all', { method: 'POST', body: { ...body, dry_run: true } });
      if (!await confirmRemove('Remove all suggested duplicates?', dry)) return;
      finish(await call('/remove-all', { method: 'POST', body }));
    } catch (e) { toast(e.message, true); }
  }

  async function reload() {
    try { st = await call('/status'); drawStatus(); } catch { /* keep */ }
    loadGroups();
  }

  // --- not-duplicates list --------------------------------------------------
  async function showDismissed() {
    let r;
    try { r = await call('/dismissed'); } catch (e) { toast(e.message, true); return; }
    const body = h('div', { class: 'stack' });
    const draw = () => fill(body, r.pairs.length ? h('ul', { class: 'dupes-dismissed' }, r.pairs.map((p) => h('li', { class: 'row' },
      h('img', { src: thumbURL(p.a), alt: '' }), h('img', { src: thumbURL(p.b), alt: '' }),
      h('span', { class: 'break small' }, `${p.a_name} · ${p.b_name}`),
      h('span', { class: 'spacer' }),
      h('button', { type: 'button', class: 'link', onclick: async () => {
        try { await call('/undismiss', { method: 'POST', body: { pairs: [[p.a, p.b]] } }); } catch (e) { toast(e.message, true); return; }
        r.pairs = r.pairs.filter((x) => x !== p);
        draw();
        loadGroups();
      } }, 'Bring back'))))
      : h('p', { class: 'muted' }, 'Nothing has been marked as “not duplicates”.'));
    draw();
    const all = r.pairs.length ? ['Bring all back', async () => {
      await call('/undismiss', { method: 'POST', body: { pairs: r.pairs.map((p) => [p.a, p.b]) } });
      loadGroups();
    }] : null;
    const actions = [['Close', null, 'primary']];
    if (all) actions.unshift([all[0], () => { all[1](); return true; }]);
    const dlg = modal('Not duplicates', body, actions);
    document.querySelector('dialog.modal:last-of-type')?.classList.add('wide');
    await dlg;
  }

  // --- side-by-side compare --------------------------------------------------
  function compare(g, keepID, otherID) {
    const byID = new Map(g.members.map((m) => [m.id, m]));
    const others = g.members.filter((m) => m.id !== keepID);
    let right = otherID ?? others[0]?.id;
    const view = { scale: 1, x: 0, y: 0 };
    const dlg = h('dialog', { class: 'dupes-compare', 'aria-label': 'Compare photos' });
    const panes = [h('div', { class: 'dupes-pane' }), h('div', { class: 'dupes-pane' })];
    const infos = [h('div', { class: 'small' }), h('div', { class: 'small' })];
    const picker = h('div', { class: 'chips' });
    const zoomOut = h('output', { class: 'small muted' });

    const apply = () => {
      for (const p of panes) {
        const img = p.querySelector('img');
        if (img) img.style.transform = `translate(${view.x}px, ${view.y}px) scale(${view.scale})`;
      }
      zoomOut.textContent = `${Math.round(view.scale * 100)}%`;
    };
    const describe = (m) => [h('strong', { class: 'break' }, m.name), h('div', { class: 'muted break' }, m.folder),
      h('div', {}, `${m.width}×${m.height} · ${fmtBytes(m.size)} · ${fmtLocal(m.taken_local)}`)];
    const show = () => {
      const ids = [keepID, right];
      ids.forEach((id, i) => {
        const m = byID.get(id);
        fill(panes[i], m ? h('img', { src: thumbURL(id, 'm'), alt: m.name, draggable: 'false' }) : null);
        fill(infos[i], m ? [h('span', { class: 'chip dupes-chip' + (i === 0 ? ' good' : '') }, i === 0 ? 'Keep' : 'Other'), ...describe(m)] : null);
      });
      fill(picker, others.length > 1 ? others.map((m) => h('button', { type: 'button', class: 'chip-btn' + (m.id === right ? ' active' : ''),
        onclick: () => { right = m.id; show(); } }, m.name)) : null);
      apply();
    };
    const zoom = (f, cx = 0, cy = 0) => {
      const ns = Math.min(8, Math.max(1, view.scale * f));
      const k = ns / view.scale;
      view.x = cx - (cx - view.x) * k;
      view.y = cy - (cy - view.y) * k;
      view.scale = ns;
      if (ns === 1) view.x = view.y = 0;
      apply();
    };
    for (const p of panes) {
      p.addEventListener('wheel', (e) => {
        e.preventDefault();
        const r = p.getBoundingClientRect();
        zoom(e.deltaY < 0 ? 1.25 : 0.8, e.clientX - r.left - r.width / 2, e.clientY - r.top - r.height / 2);
      }, { passive: false });
      let drag = null;
      p.addEventListener('pointerdown', (e) => { drag = { x: e.clientX - view.x, y: e.clientY - view.y }; p.setPointerCapture(e.pointerId); });
      p.addEventListener('pointermove', (e) => { if (drag && view.scale > 1) { view.x = e.clientX - drag.x; view.y = e.clientY - drag.y; apply(); } });
      p.addEventListener('pointerup', () => { drag = null; });
    }
    const close = () => { dlg.close(); dlg.remove(); };
    dlg.addEventListener('cancel', (e) => { e.preventDefault(); close(); });
    dlg.append(
      h('div', { class: 'row wrap' }, h('h2', {}, 'Compare'), picker, h('span', { class: 'spacer' }),
        h('button', { type: 'button', onclick: () => zoom(0.8), 'aria-label': 'Zoom out' }, '−'), zoomOut,
        h('button', { type: 'button', onclick: () => zoom(1.25), 'aria-label': 'Zoom in' }, '+'),
        h('button', { type: 'button', onclick: () => { view.scale = 1; view.x = view.y = 0; apply(); } }, 'Fit'),
        h('button', { type: 'button', class: 'primary', onclick: close }, 'Close')),
      h('div', { class: 'dupes-panes' }, panes[0], panes[1]),
      h('div', { class: 'dupes-panes info' }, infos[0], infos[1]),
      h('p', { class: 'muted small' }, 'Scroll or use + and − to zoom; drag to move. Both photos follow.'));
    document.body.append(dlg);
    dlg.showModal();
    show();
  }

  await loadStatus();
  await loadGroups();
  return { destroy() { gone = true; clearTimeout(jobTimer); clearTimeout(slideTimer); css.remove(); } };
}
