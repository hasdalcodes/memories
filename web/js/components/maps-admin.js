import { api } from '../api.js';
import { h, fill, fmtBytes, toast, confirmDialog } from '../dom.js';

// Admin panel for offline maps: the world base map, downloaded detail
// regions, and suggestions around photos that are not covered yet.

const dateFmt = new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short', year: 'numeric' });
const monthFmt = new Intl.DateTimeFormat(undefined, { month: 'short', year: 'numeric' });

// "20261111.pmtiles" -> "11 Nov 2026"
function fmtBuild(b) {
  const m = /^(\d{4})(\d{2})(\d{2})/.exec(b || '');
  return m ? dateFmt.format(new Date(+m[1], +m[2] - 1, +m[3])) : (b || '');
}

function fmtRange(from, to) {
  if (!from) return '';
  const a = monthFmt.format(new Date(from * 1000)), b = monthFmt.format(new Date(to * 1000));
  return a === b ? a : `${a} – ${b}`;
}

const STATUS = {
  queued: 'Waiting to download',
  downloading: 'Downloading',
  ready: 'Ready',
  failed: 'Failed',
  dismissed: 'Dismissed',
};

export function mountMapsAdmin(el) {
  const baseBox = h('div');
  const regionsBox = h('div');
  const suggestBox = h('div');
  el.append(
    h('h3', {}, 'World map'), baseBox,
    h('h3', {}, 'Detail regions'), regionsBox,
    h('h3', {}, 'Suggested regions'),
    h('p', { class: 'muted small' }, 'Places where you have photos but no detailed map yet. Sizes are estimated before anything is downloaded.'),
    suggestBox,
  );

  let timer = null;
  let destroyed = false;
  const estimates = new Map(); // suggestion key -> estimate promise

  async function refresh() {
    clearTimeout(timer);
    let regions;
    try { regions = await api('/admin/tiles/regions'); } catch (e) { toast(e.message, true); return; }
    if (destroyed) return;
    drawBase(regions.find((r) => r.kind === 'base'));
    drawRegions(regions.filter((r) => r.kind === 'detail'));
    if (regions.some((r) => r.status === 'queued' || r.status === 'downloading')) {
      timer = setTimeout(refresh, 2000);
    }
  }

  function statusCell(r) {
    const parts = [STATUS[r.status] || r.status];
    if (r.status === 'downloading') parts.push(h('progress', { max: '1', value: String(r.progress || 0) }), ` ${Math.round((r.progress || 0) * 100)}%`);
    if (r.status === 'failed') parts.push(h('div', { class: 'error small break' }, r.error));
    if ((r.status === 'queued' || r.status === 'downloading' || r.status === 'failed') && r.served) {
      parts.push(h('div', { class: 'muted small' }, `Still showing the map from ${fmtBuild(r.build)}`));
    }
    return parts;
  }

  async function act(fn, okMsg) {
    try { await fn(); if (okMsg) toast(okMsg); } catch (e) { toast(e.message, true); }
    refresh();
  }

  function drawBase(b) {
    if (!b) {
      fill(baseBox, h('p', { class: 'muted' }, 'The world map has not been downloaded.'),
        h('button', { type: 'button', class: 'primary', onclick: () => act(() => api('/admin/tiles/base', { method: 'POST' }), 'World map download started') }, 'Download world map'));
      return;
    }
    const busy = b.status === 'queued' || b.status === 'downloading';
    fill(baseBox, h('div', { class: 'table-wrap' }, h('table', {},
      h('thead', {}, h('tr', {}, h('th', {}, 'Map'), h('th', {}, 'Zoom'), h('th', {}, 'Size'), h('th', {}, 'Map data from'), h('th', {}, 'Status'), h('th', {}))),
      h('tbody', {}, h('tr', {},
        h('td', {}, 'Whole world'),
        h('td', {}, `0–${b.max_zoom}`),
        h('td', {}, b.served ? fmtBytes(b.bytes) : '—'),
        h('td', {}, b.served ? fmtBuild(b.build) : '—'),
        h('td', {}, statusCell(b)),
        h('td', { class: 'nowrap' }, busy ? null : h('button', { type: 'button', onclick: () => act(() => api(`/admin/tiles/regions/${b.id}/update`, { method: 'POST' }), 'Downloading the newest world map') },
          b.status === 'failed' && !b.served ? 'Retry' : 'Update')))))));
  }

  function drawRegions(rs) {
    const active = rs.filter((r) => r.status !== 'dismissed');
    const dismissed = rs.filter((r) => r.status === 'dismissed');
    const total = active.reduce((n, r) => n + (r.served ? r.bytes : 0), 0);
    fill(regionsBox,
      active.length ? h('div', { class: 'table-wrap' }, h('table', {},
        h('thead', {}, h('tr', {}, h('th', {}, 'Region'), h('th', {}, 'Zoom'), h('th', {}, 'Size'), h('th', {}, 'Map data from'), h('th', {}, 'Status'), h('th', {}))),
        h('tbody', {}, active.map((r) => {
          const busy = r.status === 'queued' || r.status === 'downloading';
          return h('tr', {},
            h('td', {}, h('strong', {}, r.name), h('div', { class: 'muted small' }, `${r.circles?.length || 0} spot${r.circles?.length === 1 ? '' : 's'}, ${r.radius_km} km around each`)),
            h('td', {}, `${r.min_zoom}–${r.max_zoom}`),
            h('td', {}, r.served ? fmtBytes(r.bytes) : '—'),
            h('td', {}, r.served ? fmtBuild(r.build) : '—'),
            h('td', {}, statusCell(r)),
            h('td', { class: 'nowrap' },
              busy ? null : h('button', { type: 'button', onclick: () => act(() => api(`/admin/tiles/regions/${r.id}/update`, { method: 'POST' }), `Downloading the newest map for “${r.name}”`) },
                r.status === 'failed' && !r.served ? 'Retry' : 'Update'),
              h('button', { type: 'button', class: 'link danger', onclick: async () => {
                if (!await confirmDialog('Delete region?', `The detailed map of “${r.name}” will be deleted${r.served ? ` (${fmtBytes(r.bytes)})` : ''}. Its photos will be suggested again.`, 'Delete', true)) return;
                act(() => api(`/admin/tiles/regions/${r.id}`, { method: 'DELETE' }), 'Region deleted').then(drawSuggestions);
              } }, 'Delete')));
        })))) : h('p', { class: 'muted' }, 'No detail regions yet.'),
      active.length ? h('p', { class: 'muted small' }, `Total: ${fmtBytes(total)}`) : null,
      dismissed.length ? h('details', { class: 'more-filters' },
        h('summary', {}, `Dismissed suggestions (${dismissed.length})`),
        h('div', { class: 'chips' }, dismissed.map((r) => h('span', { class: 'chip' }, r.name,
          h('button', { type: 'button', title: 'Suggest again', 'aria-label': `Suggest ${r.name} again`,
            onclick: () => act(() => api(`/admin/tiles/regions/${r.id}`, { method: 'DELETE' })).then(drawSuggestions) }, '×'))))) : null,
    );
  }

  async function drawSuggestions() {
    let sg;
    try { sg = await api('/admin/tiles/suggestions'); } catch (e) { toast(e.message, true); return; }
    if (destroyed) return;
    if (!sg.length) {
      fill(suggestBox, h('p', { class: 'muted' }, 'Every place with photos is covered (or dismissed).'));
      return;
    }
    fill(suggestBox, h('div', { class: 'suggestions' }, sg.map(suggestionCard)));
  }

  function suggestionCard(s) {
    const name = h('input', { value: s.name, 'aria-label': 'Region name' });
    const zoom = h('select', { 'aria-label': 'Max zoom' },
      [[12, 'z12 · main streets'], [13, 'z13 · most streets'], [14, 'z14 · all streets'], [15, 'z15 · buildings, footpaths']]
        .map(([z, label]) => h('option', { value: String(z), selected: z === s.max_zoom }, label)));
    if (![12, 13, 14, 15].includes(s.max_zoom)) zoom.prepend(h('option', { value: String(s.max_zoom), selected: true }, `z${s.max_zoom}`));
    const radius = h('select', { 'aria-label': 'Radius' },
      [...new Set([1, 2, 5, 10, 20, s.radius_km])].sort((a, b) => a - b)
        .map((r) => h('option', { value: String(r), selected: r === s.radius_km }, `${r} km radius`)));
    const size = h('span', { class: 'muted' }, 'Estimating size…');
    const download = h('button', { type: 'button', class: 'primary' }, 'Download');
    const body = () => ({ name: name.value.trim() || s.name, circles: s.circles, radius_km: Number(radius.value), max_zoom: Number(zoom.value) });

    let seq = 0;
    async function estimate() {
      const my = ++seq;
      size.textContent = 'Estimating size…';
      size.className = 'muted';
      const b = body();
      const key = JSON.stringify([b.circles, b.radius_km, b.max_zoom]);
      if (!estimates.has(key)) estimates.set(key, api('/admin/tiles/estimate', { method: 'POST', body: b }));
      try {
        const e = await estimates.get(key);
        if (my === seq) size.textContent = `About ${fmtBytes(e.bytes)} · ${e.tiles.toLocaleString()} tiles`;
      } catch (e) {
        estimates.delete(key);
        if (my === seq) { size.textContent = e.message; size.className = 'error small'; }
      }
    }
    zoom.addEventListener('change', estimate);
    radius.addEventListener('change', estimate);
    queueEstimate(estimate);

    const card = h('div', { class: 'panel suggestion' },
      h('div', { class: 'row wrap' }, name, h('span', { class: 'muted small' },
        `${s.photos.toLocaleString()} photo${s.photos === 1 ? '' : 's'}`, s.from ? ` · ${fmtRange(s.from, s.to)}` : '')),
      s.places.length > 1 ? h('div', { class: 'muted small' }, s.places.join(' · ')) : null,
      h('div', { class: 'row wrap' }, radius, zoom),
      h('div', { class: 'row wrap' }, size, h('span', { class: 'spacer' }),
        h('button', { type: 'button', onclick: () => act(async () => {
          await api('/admin/tiles/dismissals', { method: 'POST', body: body() });
          card.remove();
        }, 'Suggestion dismissed') }, 'Dismiss'),
        download),
    );
    download.addEventListener('click', () => act(async () => {
      download.disabled = true;
      try {
        await api('/admin/tiles/regions', { method: 'POST', body: body() });
      } catch (e) { download.disabled = false; throw e; }
      card.remove();
    }, `“${body().name}” queued for download`).then(drawSuggestions));
    return card;
  }

  // Estimates read the remote planet's directories; run them one at a time.
  let chain = Promise.resolve();
  function queueEstimate(fn) { chain = chain.then(() => destroyed ? null : fn()); }

  refresh();
  drawSuggestions();
  return { destroy() { destroyed = true; clearTimeout(timer); } };
}
