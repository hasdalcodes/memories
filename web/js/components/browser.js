import { api } from '../api.js';
import { h, toast } from '../dom.js';
import { createGrid, ID } from './grid.js';
import { openViewer } from './viewer.js';
import { selectionBar, refreshTagSuggestions } from './actions.js';
import { createTimeline, rangeOf, withRange, withoutRange } from './timeline.js';

// Filter params the server understands (see internal/api/filter.go), plus
// "year" which the UI expands into from/to.
const KEYS = ['q', 'kind', 'year', 'from', 'to', 'country', 'city', 'camera', 'tag', 'gps', 'uncertain'];

// toServerQuery converts UI params into /media/* query params.
export function toServerQuery(params) {
  const q = new URLSearchParams();
  for (const [k, v] of params) if (v !== '' && k !== 'year') q.append(k, v);
  const year = params.get('year');
  if (year && !params.get('from') && !params.get('to')) {
    q.set('from', `${year}-01-01`);
    q.set('to', `${year}-12-31`);
  }
  return q;
}

// mountBrowser renders a filterable, selectable grid of media into el.
//
// opts.base       URLSearchParams always applied (e.g. album=3, root=1&folder=x)
// opts.params     URLSearchParams of user filters (from the URL hash)
// opts.onParams   (params) => void — called when filters change (to update the URL)
// opts.filters    show the filter bar
// opts.actions    extra selection actions [[label, fn(ids, reload), cls]]
// opts.empty      text when nothing matches
// opts.timeline   show the timeline (default: with the filter bar)
// opts.readOnly   no selection or edit actions (items shared by someone else)
export function mountBrowser(el, opts) {
  const selection = new Set();
  let grid = null;
  let viewer = null; // open viewer, closed when the view is destroyed
  let items = [];
  const status = h('div', { class: 'muted browser-status' });
  const gridEl = h('div', { class: 'grid' });
  const bar = selectionBar(selection, {
    onChange: (cleared) => { if (cleared) grid?.refreshSelection(); bar.update(); },
    onReload: () => reload(),
    extra: (opts.actions || []).map(([label, fn, cls]) => [label, (ids) => fn(ids, reload), cls]),
  });
  const filterBar = opts.filters ? buildFilters(opts.params, opts.onParams) : null;
  const timelineBox = (opts.timeline ?? opts.filters) ? timelineStrip(opts.params, opts.onParams, opts.base) : null;
  el.classList.toggle('read-only', !!opts.readOnly);
  el.replaceChildren(...[filterBar, timelineBox?.el, opts.readOnly ? null : bar.el, status, gridEl].filter(Boolean));
  if (!opts.readOnly) refreshTagSuggestions();

  async function reload() {
    const q = toServerQuery(opts.params || new URLSearchParams());
    for (const [k, v] of opts.base || []) q.append(k, v);
    status.textContent = 'Loading…';
    try {
      ({ items } = await api('/media/index?' + q));
    } catch (e) {
      status.textContent = '';
      toast(e.message, true);
      return;
    }
    // Drop selections that no longer match the view.
    const present = new Set(items.map((x) => x[ID]));
    for (const id of selection) if (!present.has(id)) selection.delete(id);
    bar.update();
    status.textContent = items.length ? `${items.length.toLocaleString()} item${items.length === 1 ? '' : 's'}` : (opts.empty || 'Nothing here yet.');
    grid?.destroy();
    grid = createGrid(gridEl, items, {
      selection,
      onSelectionChange: () => bar.update(),
      onOpen: (i) => {
        viewer = openViewer(items.map((x) => x[ID]), i, {
          onClose: (last) => { viewer = null; grid?.reveal(last); },
          onChanged: () => reload(), // items were moved, deleted or added
        });
      },
    });
  }

  reload();
  return { reload, destroy: () => { viewer?.close(); grid?.destroy(); timelineBox?.destroy(); } };
}

export function buildFilters(params, onParams) {
  const form = h('form', { class: 'filters', role: 'search' });
  const set = (k, v) => {
    const p = new URLSearchParams(params);
    if (v === '' || v == null) p.delete(k); else p.set(k, v);
    if (k === 'year') { p.delete('from'); p.delete('to'); }
    if ((k === 'from' || k === 'to') && v) p.delete('year');
    onParams(p);
  };

  let debounce;
  const q = h('input', { type: 'search', name: 'q', placeholder: 'Search names, places, cameras, tags…', value: params.get('q') || '', 'aria-label': 'Search' });
  q.addEventListener('input', () => { clearTimeout(debounce); debounce = setTimeout(() => set('q', q.value.trim()), 350); });

  const select = (k, label, options) => {
    const s = h('select', { name: k, 'aria-label': label },
      h('option', { value: '' }, label),
      options.map(([v, text]) => h('option', { value: v }, text)));
    s.value = params.get(k) || '';
    if (s.value !== (params.get(k) || '')) { // value from URL not in options (yet): keep it visible
      s.append(h('option', { value: params.get(k) }, params.get(k)));
      s.value = params.get(k);
    }
    s.addEventListener('change', () => set(k, s.value));
    return s;
  };
  const date = (k, label) => {
    const d = h('input', { type: 'date', name: k, value: params.get(k) || '', 'aria-label': label, title: label });
    d.addEventListener('change', () => set(k, d.value));
    return d;
  };

  const facetSlot = h('span', { class: 'facet-slot' });
  const more = h('details', { class: 'more-filters', open: ['from', 'to', 'gps', 'uncertain', 'camera'].some((k) => params.has(k)) || undefined },
    h('summary', {}, 'More filters'),
    h('div', { class: 'row wrap' },
      date('from', 'From date'), h('span', { class: 'muted' }, '–'), date('to', 'To date'),
      select('gps', 'Location: any', [['yes', 'With location'], ['no', 'Without location']]),
      h('label', { class: 'check-label' },
        h('input', { type: 'checkbox', checked: params.get('uncertain') === '1', onchange: (e) => set('uncertain', e.target.checked ? '1' : '') }),
        'Only guessed dates'),
      h('span', { class: 'camera-slot' })),
  );
  const active = KEYS.some((k) => params.has(k));
  form.append(
    h('div', { class: 'row wrap' },
      q,
      select('kind', 'Photos & videos', [['photo', 'Photos'], ['video', 'Videos']]),
      facetSlot,
      active ? h('button', { type: 'button', class: 'link', onclick: () => onParams(new URLSearchParams()) }, 'Clear filters') : null),
    more,
  );
  form.addEventListener('submit', (e) => e.preventDefault());

  // Facet dropdowns are filled once the server answers.
  api('/media/facets').then((f) => {
    const opt = (list) => list.map((x) => [x.value, `${x.value} (${x.count})`]);
    facetSlot.replaceWith(
      select('year', 'Any year', opt(f.years)),
      select('country', 'Any country', opt(f.countries)),
      select('city', 'Any city', opt(f.cities)),
      select('tag', 'Any tag', f.tags.map((t) => [t.name, `${t.name} (${t.count})`])),
    );
    form.querySelector('.camera-slot').replaceWith(select('camera', 'Any camera', opt(f.cameras)));
  }).catch((e) => toast(e.message, true));
  return form;
}

// timelineStrip: a collapsible timeline over the gallery; its range is the
// from/to filter (so it carries over to the map).
function timelineStrip(params, onParams, base) {
  let open = true;
  try { open = localStorage.getItem('gallery.timeline') !== '0'; } catch {}
  const body = h('div');
  const el = h('details', { class: 'timeline-strip', open: open || undefined }, h('summary', {}, 'Timeline'), body);
  el.addEventListener('toggle', () => { try { localStorage.setItem('gallery.timeline', el.open ? '1' : '0'); } catch {} });
  const tl = createTimeline(body, { onRange: (from, to) => onParams(withRange(params, from, to)) });
  const q = toServerQuery(withoutRange(params));
  for (const [k, v] of base || []) q.append(k, v);
  api('/media/days?' + q).then((r) => {
    tl.setDays(r.days);
    const { from, to } = rangeOf(params);
    tl.setRange(from, to);
  }).catch((e) => toast(e.message, true));
  return { el, destroy: () => tl.destroy() };
}
