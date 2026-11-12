import { api } from '../api.js';
import { h, fill, thumbURL, fmtLocal, toast, confirmDialog, promptDialog } from '../dom.js';
import { buildFilters, toServerQuery } from '../components/browser.js';
import { openViewer } from '../components/viewer.js';
import { shareDialog } from '../components/share.js';
import { createTimeline, rangeOf, withRange, withoutRange } from '../components/timeline.js';

// #/map?filters&from&to&trip=ID — photos on an offline map: a heat map when
// zoomed out, photo thumbnails when zoomed in, the trail through everything
// in time order (coloured by trip), a timeline whose range dims everything
// outside it, a trips panel, a "without location" panel for placing photos,
// and photo-by-photo playback.

const THUMB_ZOOM = 7;    // heat map below, thumbnails from here
const PALETTE = ['#4e79a7', '#f28e2b', '#e15759', '#59a14f', '#b07aa1', '#76b7b2', '#edc948', '#ff9da7', '#9c755f', '#2f9e8f'];
const NO_TRIP = '#8a8a84';
const SPEEDS = [[0.5, '0.5 s'], [1, '1 s'], [2, '2 s'], [4, '4 s']];
const DIM = 0.2;         // opacity factor outside the timeline range
const ID = 0, LAT = 1, LON = 2, T = 3, DAYK = 4, SRC = 5; // point fields
const SRC_CAMERA = 0;

// ---- library loading (once per page) ----
let libsPromise = null;
function loadLibs() {
  libsPromise ??= (async () => {
    if (!document.querySelector('link[data-maplibre]')) {
      document.head.append(h('link', { rel: 'stylesheet', href: '/vendor/maplibre-gl/maplibre-gl.css', 'data-maplibre': '' }));
    }
    const [ml] = await Promise.all([
      import('/vendor/maplibre-gl/maplibre-gl.mjs'),
      window.basemaps ? null : new Promise((ok, fail) => {
        const s = h('script', { src: '/vendor/protomaps-basemaps/basemaps.js' });
        s.onload = ok;
        s.onerror = () => fail(new Error('Could not load the map style'));
        document.head.append(s);
      }),
    ]);
    return ml;
  })();
  libsPromise.catch(() => { libsPromise = null; });
  return libsPromise;
}

const dateFmt = new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short', year: 'numeric' });
const fmtDay = (unix) => dateFmt.format(new Date(unix * 1000));
const isoToKey = (s) => s ? Number(s.slice(0, 10).replaceAll('-', '')) : null;
const withoutTrip = (p) => { const c = new URLSearchParams(p); c.delete('trip'); return c; };
// What the server filters by on the map: everything but the range and trip.
const serverParams = (p) => withoutRange(withoutTrip(p));

// ctx.share = {kind, id, info, route} shows an album or trip someone shared
// with the user instead: view only, no filters, no trips panel.
export async function renderMap(el, ctx) {
  let { params, navigate } = ctx;
  const share = ctx.share || null;
  const route = share ? share.route : '#/map';
  const darkQuery = matchMedia('(prefers-color-scheme: dark)');
  const go = (p) => navigate(route + (p.toString() ? '?' + p : ''));
  // Query for the list endpoints: filters (+ the share scope).
  const scoped = () => {
    const q = toServerQuery(serverParams(params));
    if (share) q.set('shared_' + share.kind, String(share.id));
    return q;
  };

  // ---- layout ----
  const filterSlot = h('div', { class: 'map-filters' });
  const canvas = h('div', { class: 'map-canvas' });
  const notice = h('div', { class: 'map-notice', hidden: true });
  const banner = h('div', { class: 'map-banner', hidden: true });
  const timelineBox = h('div', { class: 'map-timeline' });
  const tripsBox = h('div', { class: 'trips-list' });
  const unlocBox = h('div', { class: 'unloc' });
  const panelToggle = h('button', { type: 'button', class: 'trips-toggle' }, 'Panel');
  const tabTrips = h('button', { type: 'button', role: 'tab', class: 'tab', onclick: () => showTab('trips') }, 'Trips');
  const tabUnloc = h('button', { type: 'button', role: 'tab', class: 'tab', onclick: () => showTab('unloc') }, 'Without location');
  const tripsTab = h('div', { class: 'tab-body' }, tripsBox,
    h('div', { class: 'trips-footer' }, h('button', { type: 'button', class: 'link danger', onclick: resetTrips }, 'Undo all trip edits')));
  const unlocTab = h('div', { class: 'tab-body', hidden: true }, unlocBox);
  const panel = h('aside', { class: 'trips-panel', 'aria-label': 'Trips and photos without location' },
    h('div', { class: 'row tabs', role: 'tablist' }, tabTrips, tabUnloc, h('span', { class: 'spacer' }),
      h('button', { type: 'button', class: 'link', title: 'Hide the panel', onclick: () => togglePanel(false) }, 'Hide')),
    tripsTab, unlocTab);
  const playback = buildPlayback();
  const stage = h('div', { class: 'map-stage' }, canvas, notice, banner, playback.card, playback.bar);
  const mapBody = h('div', { class: 'map-body' }, h('div', { class: 'map-main' }, stage, timelineBox), panel);
  if (share) { panel.remove(); mapBody.classList.add('no-panel'); }
  el.append(h('h1', { class: 'sr-only' }, 'Map'), h('div', { class: 'map-page' }, share ? null : filterSlot, mapBody));

  function togglePanel(show = mapBody.classList.contains('panel-hidden')) {
    mapBody.classList.toggle('panel-hidden', !show);
    try { localStorage.setItem('map.trips', show ? '1' : '0'); } catch {}
    map?.resize();
  }
  panelToggle.onclick = () => togglePanel();
  let stored = null;
  try { stored = localStorage.getItem('map.trips'); } catch {}
  if (stored === '0' || (stored === null && innerWidth <= 700)) mapBody.classList.add('panel-hidden');

  let tab = 'trips';
  function showTab(t, open = true) {
    tab = t;
    tripsTab.hidden = t !== 'trips';
    unlocTab.hidden = t !== 'unloc';
    tabTrips.setAttribute('aria-selected', String(t === 'trips'));
    tabUnloc.setAttribute('aria-selected', String(t === 'unloc'));
    if (open && mapBody.classList.contains('panel-hidden')) togglePanel(true);
  }
  showTab('trips', false);

  function drawFilters() {
    if (share) return;
    const bar = buildFilters(params, go);
    bar.querySelector('.row')?.append(panelToggle);
    fill(filterSlot, bar);
  }
  drawFilters();

  // ---- state ----
  let destroyed = false;
  const gone = () => destroyed || !canvas.isConnected; // navigated away while loading
  let ml, map;
  let sources = null;        // /tiles/sources
  let points = [];           // [id, lat, lon, t, dayKey, src] oldest first
  let tripOf = [];           // trip id per point (0 = none)
  let inRange = [];          // per point: inside the timeline range
  let trips = [];            // /trips
  let tripIndex = new Map(); // id -> index (colour)
  let unloc = { items: [], total: 0 };
  const unlocSel = new Set();
  let selected = Number(params.get('trip')) || 0;
  let range = { from: null, to: null }; // day keys
  const markers = new Map(); // key -> Marker
  let pollTimer = null;
  let markerFrame = 0;
  let byTime = null;         // cluster "latest" time -> point index
  let ghost = null;          // suggestion preview marker
  let pickCancel = null;     // active pick-then-click mode
  const colorOf = (tid) => tid && tripIndex.has(tid) ? PALETTE[tripIndex.get(tid) % PALETTE.length] : NO_TRIP;

  const timeline = createTimeline(timelineBox, {
    onRange: (from, to) => go(withRange(params, from, to)),
    onHover: (r) => highlightDays(r),
  });

  try {
    ml = await loadLibs();
  } catch (e) {
    fill(canvas, h('p', { class: 'error map-error' }, e.message));
    return { destroy() { timeline.destroy(); } };
  }
  if (gone()) return { destroy() {} };

  try {
    sources = await api('/tiles/sources');
  } catch (e) {
    sources = { base: null, detail: [], base_status: null };
    if (e.status !== 503) toast(e.message, true);
  }

  map = new ml.Map({
    container: canvas,
    style: buildStyle(),
    center: [0, 20],
    zoom: 1,
    attributionControl: { compact: true },
    maxZoom: 18,
  });
  canvas._map = map; // for browser tests
  map.addControl(new ml.NavigationControl({ visualizePitch: false }), 'top-right');
  map.addControl(new ml.ScaleControl(), 'bottom-right');
  map.on('style.load', addOverlays);
  map.on('render', scheduleMarkers);
  map.on('error', (e) => { if (e?.error?.status !== 204) console.warn('map:', e?.error?.message || e); });
  const onTheme = () => map.setStyle(buildStyle(), { diff: false });
  darkQuery.addEventListener('change', onTheme);
  if (!share) setupDrop();
  showBaseStatus();

  readRange();
  await Promise.all([loadPoints(), loadTrips(), loadDays(), loadUnlocated()]);
  if (gone()) { darkQuery.removeEventListener('change', onTheme); map.remove(); return { destroy() {} }; }
  applyData(true);

  // ---- style ----
  function buildStyle() {
    const dark = darkQuery.matches;
    const bm = window.basemaps;
    const flavor = bm.namedFlavor(dark ? 'dark' : 'light');
    const style = {
      version: 8,
      glyphs: location.origin + '/vendor/basemaps-assets/fonts/{fontstack}/{range}.pbf',
      sprite: location.origin + '/vendor/basemaps-assets/sprites/v4/' + (dark ? 'dark' : 'light'),
      sources: {},
      layers: [],
    };
    const add = (tj) => {
      style.sources[tj.id] = { type: 'vector', tiles: tj.tiles, minzoom: tj.minzoom, maxzoom: tj.maxzoom, bounds: tj.bounds, attribution: tj.attribution };
      let ls = bm.layers(tj.id, flavor, { lang: 'en' });
      if (tj.id !== 'base') ls = ls.filter((l) => l.type !== 'background');
      style.layers.push(...ls.map((l) => ({ ...l, id: `${tj.id}:${l.id}` })));
    };
    if (sources?.base) add(sources.base);
    else style.layers.push({ id: 'background', type: 'background', paint: { 'background-color': flavor.background } });
    // Detail regions are drawn on top of the (coarser) world map.
    for (const d of sources?.detail || []) add(d);
    return style;
  }

  function showBaseStatus() {
    clearTimeout(pollTimer);
    const st = sources?.base_status;
    if (sources?.base) { drawNotice(); return; }
    notice.hidden = false;
    if (!st) {
      fill(notice, 'The world map has not been downloaded yet. ', h('a', { href: '#/settings' }, 'An admin can start it in Settings.'));
    } else if (st.status === 'failed') {
      fill(notice, `The world map download failed: ${st.error}. An admin can retry it in Settings.`);
    } else {
      fill(notice, `Downloading the world map… ${Math.round((st.progress || 0) * 100)}%. Photos are shown meanwhile.`);
    }
    if (!st || st.status !== 'failed') pollTimer = setTimeout(pollBase, 3000);
  }

  async function pollBase() {
    if (destroyed) return;
    try {
      const s = await api('/tiles/sources');
      const gotBase = !sources?.base && s.base;
      sources = s;
      if (gotBase) map.setStyle(buildStyle(), { diff: false });
    } catch { /* keep polling */ }
    showBaseStatus();
  }

  function drawNotice() {
    if (!sources?.base) return; // the download notice wins
    const n = unloc.total;
    notice.hidden = !n;
    if (n) {
      fill(notice, `${n.toLocaleString()} matching item${n === 1 ? ' has' : 's have'} no location. `,
        h('button', { type: 'button', class: 'link', onclick: () => showTab('unloc') }, 'Place them'));
    }
  }

  // ---- data ----
  function readRange() {
    const r = rangeOf(params);
    range = { from: isoToKey(r.from), to: isoToKey(r.to) };
  }

  async function loadPoints() {
    try {
      points = (await api('/map/points?' + scoped())).items;
    } catch (e) { toast(e.message, true); points = []; }
  }

  async function loadTrips() {
    if (share) { // a shared trip colours its trail; an album has no trips
      const i = share.info;
      trips = share.kind === 'trip' && i.start != null ? [{ id: i.id, name: i.name, start: i.start, end: i.end, bbox: i.bbox }] : [];
    } else {
      try { trips = await api('/trips'); } catch (e) { toast(e.message, true); trips = []; }
    }
    tripIndex = new Map(trips.map((t, i) => [t.id, i]));
  }

  async function loadDays() {
    try {
      timeline.setDays((await api('/media/days?' + scoped())).days);
      const r = rangeOf(params);
      timeline.setRange(r.from, r.to);
    } catch (e) { toast(e.message, true); }
  }

  // The list follows the filters and the range (it is a list, not a map).
  async function loadUnlocated() {
    if (share) return; // placing photos is for the owner
    try { unloc = await api('/map/unlocated?' + toServerQuery(withoutTrip(params))); } catch (e) { toast(e.message, true); unloc = { items: [], total: 0 }; }
    const present = new Set(unloc.items.map((u) => u.id));
    for (const id of unlocSel) if (!present.has(id)) unlocSel.delete(id);
  }

  function assignTrips() {
    tripOf = new Array(points.length).fill(0);
    let j = 0;
    for (let i = 0; i < points.length; i++) {
      const t = points[i][T];
      while (j < trips.length && trips[j].end < t) j++;
      if (j < trips.length && trips[j].start <= t) tripOf[i] = trips[j].id;
    }
  }

  function assignRange() {
    const { from, to } = range;
    inRange = points.map((p) => (from == null || p[DAYK] >= from) && (to == null || p[DAYK] <= to));
  }

  // Unwrap longitudes so lines take the short way across the antimeridian.
  function unwrap(prevLon, lon) {
    while (lon - prevLon > 180) lon -= 360;
    while (lon - prevLon < -180) lon += 360;
    return lon;
  }

  function trailData() {
    const features = [];
    let run = null, prevLon = null;
    for (let i = 0; i < points.length; i++) {
      const p = points[i];
      const tid = tripOf[i], inr = inRange[i] ? 1 : 0;
      const ulon = prevLon == null ? p[LON] : unwrap(prevLon, p[LON]);
      if (i > 0 && tripOf[i - 1] !== tid) {
        features.push({ type: 'Feature', properties: { kind: 'jump', in: inr && inRange[i - 1] ? 1 : 0 },
          geometry: { type: 'LineString', coordinates: [[prevLon, points[i - 1][LAT]], [ulon, p[LAT]]] } });
        run = null;
      }
      if (!run || run.tid !== tid || run.in !== inr) {
        const prev = run?.coords.at(-1); // keep runs connected where only the range changes
        run = { tid, in: inr, coords: prev ? [prev] : [] };
        features.push({ type: 'Feature', properties: { kind: 'trip', trip: tid, color: colorOf(tid), in: inr },
          geometry: { type: 'LineString', coordinates: run.coords } });
      }
      run.coords.push([ulon, p[LAT]]);
      prevLon = ulon;
    }
    return { type: 'FeatureCollection', features: features.filter((f) => f.geometry.coordinates.length > 1) };
  }

  function pointData() {
    return { type: 'FeatureCollection', features: points.map((p, i) => ({
      type: 'Feature', properties: { id: p[ID], t: p[T], day: p[DAYK], src: p[SRC], in: inRange[i] ? 1 : 0 },
      geometry: { type: 'Point', coordinates: [p[LON], p[LAT]] } })) };
  }

  function addOverlays() {
    if (!map.getSource('photos')) {
      map.addSource('trail', { type: 'geojson', data: trailData() });
      map.addSource('heat', { type: 'geojson', data: pointData() });
      map.addSource('photos', { type: 'geojson', data: pointData(), cluster: true, clusterRadius: 56, clusterMaxZoom: 16,
        clusterProperties: { latest: ['max', ['get', 't']], inr: ['+', ['get', 'in']] } });
    }
    map.addLayer({ id: 'heat', type: 'heatmap', source: 'heat', maxzoom: THUMB_ZOOM + 1, paint: {
      'heatmap-weight': ['case', ['==', ['get', 'in'], 1], 1, 0.15],
      'heatmap-radius': ['interpolate', ['linear'], ['zoom'], 0, 6, THUMB_ZOOM, 22],
      'heatmap-opacity': ['interpolate', ['linear'], ['zoom'], THUMB_ZOOM - 1, 0.85, THUMB_ZOOM + 1, 0],
      'heatmap-intensity': ['interpolate', ['linear'], ['zoom'], 0, 0.6, THUMB_ZOOM, 1.5],
      'heatmap-color': ['interpolate', ['linear'], ['heatmap-density'],
        0, 'rgba(47,111,223,0)', 0.15, 'rgba(47,111,223,0.3)', 0.45, 'rgba(47,111,223,0.6)', 0.75, 'rgba(242,142,43,0.8)', 1, 'rgba(225,87,89,0.9)'],
    } });
    map.addLayer({ id: 'trail-jump', type: 'line', source: 'trail', filter: ['==', ['get', 'kind'], 'jump'],
      layout: { 'line-cap': 'round' },
      paint: { 'line-color': NO_TRIP, 'line-width': 1.5, 'line-dasharray': [2, 3], 'line-opacity': jumpOpacity() } });
    map.addLayer({ id: 'trail', type: 'line', source: 'trail', filter: ['==', ['get', 'kind'], 'trip'],
      layout: { 'line-cap': 'round', 'line-join': 'round' },
      paint: { 'line-color': ['get', 'color'], 'line-width': ['interpolate', ['linear'], ['zoom'], 2, 2, 12, 4], 'line-opacity': trailOpacity() } });
    // Photos of the timeline bar under the pointer.
    map.addLayer({ id: 'hover-days', type: 'circle', source: 'heat', filter: ['==', ['get', 'day'], -1], paint: {
      'circle-radius': 7, 'circle-color': '#f28e2b', 'circle-stroke-color': '#fff', 'circle-stroke-width': 2 } });
    // Invisible layer so cluster features are rendered and can be queried.
    map.addLayer({ id: 'photos-hit', type: 'circle', source: 'photos', minzoom: THUMB_ZOOM,
      paint: { 'circle-radius': 1, 'circle-opacity': 0 } });
    scheduleMarkers();
  }

  function trailOpacity() {
    const trip = selected ? ['case', ['==', ['get', 'trip'], selected], 0.95, 0.15] : 0.85;
    return ['*', trip, ['case', ['==', ['get', 'in'], 1], 1, DIM]];
  }
  function jumpOpacity() { return ['*', selected ? 0.2 : 0.6, ['case', ['==', ['get', 'in'], 1], 1, DIM]]; }

  function restyle() {
    if (!map.getLayer('trail')) return;
    map.setPaintProperty('trail', 'line-opacity', trailOpacity());
    map.setPaintProperty('trail-jump', 'line-opacity', jumpOpacity());
  }

  // applyData redraws everything from points/trips/range.
  function applyData(fit) {
    assignTrips();
    assignRange();
    restyle();
    if (map.getSource('photos')) {
      map.getSource('trail').setData(trailData());
      map.getSource('heat').setData(pointData());
      map.getSource('photos').setData(pointData());
    }
    clearMarkers();
    drawTrips();
    drawUnlocated();
    drawNotice();
    playback.setSequence();
    tripPreset();
    if (fit) fitView();
  }

  function fitView() {
    const t = trips.find((x) => x.id === selected);
    if (t?.bbox) return fitBox(t.bbox);
    let pts = points.filter((_, i) => inRange[i]);
    if (!pts.length) pts = points;
    if (!pts.length) return;
    let b = [Infinity, Infinity, -Infinity, -Infinity];
    for (const p of pts) b = [Math.min(b[0], p[LON]), Math.min(b[1], p[LAT]), Math.max(b[2], p[LON]), Math.max(b[3], p[LAT])];
    fitBox(b);
  }

  function fitBox(b) {
    if (b[0] === b[2] && b[1] === b[3]) map.jumpTo({ center: [b[0], b[1]], zoom: 13 });
    else map.fitBounds([[b[0], b[1]], [b[2], b[3]]], { padding: { top: 70, left: 60, right: 70, bottom: 130 }, maxZoom: 14, duration: 0 });
  }

  // ---- timeline sync ----
  function highlightDays(r) {
    if (!map.getLayer('hover-days')) return;
    map.setFilter('hover-days', r ? ['all', ['>=', ['get', 'day'], r[0]], ['<=', ['get', 'day'], r[1]]] : ['==', ['get', 'day'], -1]);
  }

  function tripPreset() {
    if (!selected) { timeline.setTripRange(null); return; }
    let a = Infinity, b = -Infinity;
    points.forEach((p, i) => { if (tripOf[i] === selected && p[DAYK]) { a = Math.min(a, p[DAYK]); b = Math.max(b, p[DAYK]); } });
    timeline.setTripRange(a <= b ? [a, b] : null);
  }

  // ---- thumbnail markers ----
  function scheduleMarkers() {
    if (markerFrame) return;
    markerFrame = requestAnimationFrame(() => { markerFrame = 0; updateMarkers(); });
  }

  function updateMarkers() {
    if (destroyed || !map.getSource('photos')) return;
    if (map.getZoom() < THUMB_ZOOM) { clearMarkers(); return; }
    if (!byTime) { byTime = new Map(); points.forEach((p, i) => byTime.set(p[T], i)); }
    const keep = new Set();
    for (const f of map.querySourceFeatures('photos')) {
      const p = f.properties;
      const key = p.cluster ? 'c' + p.cluster_id : 'p' + p.id;
      if (keep.has(key)) continue;
      keep.add(key);
      if (markers.has(key)) continue;
      markers.set(key, makeMarker(p, f.geometry.coordinates));
    }
    for (const [key, m] of markers) if (!keep.has(key)) { m.remove(); markers.delete(key); }
  }

  function makeMarker(p, coords) {
    const i = p.cluster ? byTime.get(p.latest) : byTime.get(p.t);
    const id = p.cluster ? points[i]?.[ID] : p.id;
    const dim = p.cluster ? p.inr === 0 : p.in === 0;
    const el = h('button', { type: 'button', class: 'photo-marker' + (dim ? ' dim' : ''), 'aria-label': p.cluster ? `${p.point_count} photos` : 'Photo',
      title: p.cluster ? '' : share ? 'Click to open' : 'Click to open · drag to move', style: { backgroundImage: `url("${thumbURL(id)}")` } },
      p.cluster ? h('span', { class: 'count' }, p.point_count_abbreviated) : null,
      !p.cluster && p.src !== SRC_CAMERA ? h('span', { class: 'src-badge', title: p.src === 1 ? 'Estimated location' : 'Placed by hand' }, p.src === 1 ? '≈' : '✎') : null);
    let dragged = false;
    el.addEventListener('click', (e) => {
      e.stopPropagation();
      if (dragged) { dragged = false; return; }
      p.cluster ? openCluster(p.cluster_id, coords) : openPhoto(p.id);
    });
    const day = points[i]?.[DAYK];
    el.addEventListener('mouseenter', () => timeline.highlight(day || null));
    el.addEventListener('mouseleave', () => timeline.highlight(null));
    const movable = !p.cluster && !share;
    const marker = new ml.Marker({ element: el, draggable: movable }).setLngLat(coords).addTo(map);
    if (movable) {
      marker.on('dragstart', () => { dragged = true; });
      marker.on('dragend', () => movePin(p, coords, marker));
    }
    return marker;
  }

  async function movePin(p, from, marker) {
    const to = marker.getLngLat();
    if (p.src === SRC_CAMERA && !await confirmDialog('Move this photo?',
      'Its location came from the camera. The new spot is saved in your library only (the file is not changed), and the camera location can be restored from the photo\'s info.', 'Move')) {
      marker.setLngLat(from);
      return;
    }
    await placeIDs([p.id], to.lat, to.lng, { undo: () => p.src === SRC_CAMERA
      ? api('/media/location/restore', { method: 'POST', body: { ids: [p.id] } })
      : api('/media/location', { method: 'POST', body: { ids: [p.id], lat: from[1], lon: from[0] } }), label: 'Photo moved' });
  }

  function clearMarkers() {
    byTime = null;
    for (const m of markers.values()) m.remove();
    markers.clear();
  }

  async function openCluster(clusterId, center) {
    const src = map.getSource('photos');
    const zoom = await src.getClusterExpansionZoom(clusterId);
    if (zoom <= 16 && zoom > map.getZoom()) {
      map.easeTo({ center, zoom: zoom + 0.1 });
      return;
    }
    // Same spot: no zoom level separates them, show them in the viewer.
    const leaves = await src.getClusterLeaves(clusterId, Infinity, 0);
    openViewer(leaves.sort((a, b) => a.properties.t - b.properties.t).map((l) => l.properties.id), 0, { onClose: reloadAll });
  }

  function openPhoto(id) {
    // Within the selected trip when the photo belongs to it, else everything on the map.
    const inTrip = selected ? points.filter((_, i) => tripOf[i] === selected).map((p) => p[ID]) : [];
    const ids = inTrip.includes(id) ? inTrip : points.map((p) => p[ID]);
    openViewer(ids, Math.max(0, ids.indexOf(id)), { onClose: (last) => { playback.jumpToId(ids[last]); } });
  }

  // ---- trips panel ----
  function drawTrips() {
    const counts = new Map(), inCounts = new Map();
    tripOf.forEach((tid, i) => {
      if (!tid) return;
      counts.set(tid, (counts.get(tid) || 0) + 1);
      if (inRange[i]) inCounts.set(tid, (inCounts.get(tid) || 0) + 1);
    });
    const shown = trips.filter((t) => counts.has(t.id));
    if (!shown.length) {
      fill(tripsBox, h('p', { class: 'muted' }, points.length ? 'None of these photos belong to a trip.' : 'No photos with a location match.'));
      return;
    }
    const ranged = range.from != null || range.to != null;
    fill(tripsBox, h('ol', { class: 'trips' }, shown.map((t) => {
      const sel = t.id === selected;
      const dates = fmtDay(t.start) === fmtDay(t.end) ? fmtDay(t.start) : `${fmtDay(t.start)} – ${fmtDay(t.end)}`;
      return h('li', { class: 'trip' + (sel ? ' selected' : '') + (ranged && !inCounts.has(t.id) ? ' dim' : '') },
        h('button', { type: 'button', class: 'trip-head', 'aria-pressed': String(sel), onclick: () => selectTrip(sel ? 0 : t.id) },
          h('span', { class: 'swatch', style: { background: colorOf(t.id) } }),
          h('span', { class: 'trip-text' },
            h('span', { class: 'trip-name' }, t.name),
            h('span', { class: 'muted small' }, `${dates} · ${counts.get(t.id).toLocaleString()} on map` +
              (t.items > t.located ? ` · ${t.items - t.located} without location` : '') +
              (t.shared_with ? ` · shared with ${t.shared_with}` : '')))),
        sel ? tripActions(t) : null);
    })));
    tripsBox.querySelector('.trip.selected')?.scrollIntoView({ block: 'nearest' });
  }

  function tripActions(t) {
    const q = new URLSearchParams(serverParams(params));
    q.set('from', new Date(t.start * 1000).toISOString().replace('.000', ''));
    q.set('to', new Date(t.end * 1000).toISOString().replace('.000', ''));
    const prev = trips[trips.indexOf(t) - 1], next = trips[trips.indexOf(t) + 1];
    return h('div', { class: 'trip-actions row wrap' },
      h('button', { type: 'button', onclick: () => playback.play(true) }, '▶ Play'),
      h('a', { class: 'button-link', href: '#/gallery?' + q }, 'Open in gallery'),
      h('button', { type: 'button', class: 'link', onclick: () => editTrip(async () => { await shareDialog('trip', t.id, t.name); }) }, 'Share…'),
      h('button', { type: 'button', class: 'link', onclick: () => editTrip(async () => {
        const name = await promptDialog('Rename trip', 'Name', t.name);
        if (!name || name === t.name) return false;
        await api(`/trips/${t.id}`, { method: 'PATCH', body: { name } });
      }) }, 'Rename'),
      prev ? h('button', { type: 'button', class: 'link', title: `Merge with “${prev.name}”`, onclick: () => merge(t, prev) }, 'Merge with previous') : null,
      next ? h('button', { type: 'button', class: 'link', title: `Merge with “${next.name}”`, onclick: () => merge(t, next) }, 'Merge with next') : null,
      h('button', { type: 'button', class: 'link danger', onclick: () => editTrip(async () => {
        if (!await confirmDialog('Remove trip?', `“${t.name}” will no longer be a trip. Its photos stay in your library and on the map.`, 'Remove trip', true)) return false;
        await api(`/trips/${t.id}`, { method: 'DELETE' });
        selected = 0;
      }) }, 'Remove'));
  }

  async function merge(a, b) {
    await editTrip(async () => {
      if (!await confirmDialog('Merge trips?', `“${a.name}” and “${b.name}” become one trip.`, 'Merge')) return false;
      const r = await api('/trips/merge', { method: 'POST', body: { ids: [a.id, b.id] } });
      selected = r.id;
    });
  }

  // editTrip runs a change, then reloads trips and keeps the URL in sync.
  async function editTrip(fn) {
    try {
      if (await fn() === false) return;
    } catch (e) { toast(e.message, true); return; }
    await loadTrips();
    if (selected && !tripIndex.has(selected)) selected = 0;
    syncTripParam();
    applyData(false);
  }

  async function resetTrips() {
    if (!await confirmDialog('Undo all trip edits?', 'Every renamed, merged, split or removed trip goes back to the automatic trips.', 'Undo edits', true)) return;
    await editTrip(async () => { await api('/trips/reset', { method: 'POST' }); selected = 0; });
  }

  function selectTrip(id) {
    selected = id;
    syncTripParam();
    afterSelect();
  }

  function afterSelect() {
    restyle();
    drawTrips();
    playback.setSequence();
    tripPreset();
    if (selected) fitView();
  }

  function syncTripParam() {
    const p = new URLSearchParams(params);
    if (selected) p.set('trip', String(selected)); else p.delete('trip');
    params = p;
    const hash = '#/map' + (p.toString() ? '?' + p : '');
    if (location.hash !== hash) history.replaceState(null, '', hash);
  }

  // ---- without location ----
  function drawUnlocated() {
    const items = unloc.items;
    if (!items.length) {
      fill(unlocBox, h('p', { class: 'muted unloc-empty' }, 'Every matching photo has a location.'));
      return;
    }
    const withGuess = items.filter((u) => u.guess);
    const targets = () => unlocSel.size ? [...unlocSel] : [];
    const acceptIds = () => (unlocSel.size ? items.filter((u) => unlocSel.has(u.id) && u.guess) : withGuess).map((u) => u.id);
    const search = placeSearch(targets);
    const allBox = h('input', { type: 'checkbox', 'aria-label': 'Select all', checked: unlocSel.size === items.length || undefined,
      onchange: (e) => { unlocSel.clear(); if (e.target.checked) items.forEach((u) => unlocSel.add(u.id)); drawUnlocated(); } });
    const nAccept = acceptIds().length;
    fill(unlocBox,
      h('p', { class: 'muted small' }, unloc.total > items.length
        ? `${unloc.total.toLocaleString()} items without location; showing the first ${items.length.toLocaleString()}.`
        : `${items.length.toLocaleString()} item${items.length === 1 ? '' : 's'} without location. Drag a photo onto the map, or select photos and pick a spot.`),
      h('div', { class: 'row wrap unloc-tools' },
        h('label', { class: 'check-label' }, allBox, unlocSel.size ? `${unlocSel.size} selected` : 'Select all'),
        h('button', { type: 'button', disabled: !nAccept || undefined, onclick: () => acceptGuesses(acceptIds()) },
          `Accept ${nAccept ? nAccept.toLocaleString() + ' ' : ''}suggestion${nAccept === 1 ? '' : 's'}`),
        h('button', { type: 'button', disabled: !unlocSel.size || undefined, onclick: () => pickSpot(targets()) }, 'Pick spot on map')),
      search,
      h('ol', { class: 'unloc-list' }, items.map(unlocRow)));
  }

  function unlocRow(u) {
    const sel = unlocSel.has(u.id);
    const thumb = h('img', { src: thumbURL(u.id), alt: '', loading: 'lazy', draggable: 'true' });
    const li = h('li', { class: 'unloc-row' + (sel ? ' selected' : ''), draggable: 'true' },
      h('input', { type: 'checkbox', checked: sel || undefined, 'aria-label': 'Select', onchange: (e) => {
        if (e.target.checked) unlocSel.add(u.id); else unlocSel.delete(u.id);
        drawUnlocated();
      } }),
      h('button', { type: 'button', class: 'unloc-thumb', title: 'Open', onclick: () => {
        const ids = unloc.items.map((x) => x.id);
        openViewer(ids, ids.indexOf(u.id), { onClose: reloadAll });
      } }, thumb),
      h('div', { class: 'unloc-text' },
        h('div', { class: 'small' }, fmtLocal(u.taken_local), u.date_uncertain ? h('span', { class: 'warn' }, ' (date is a guess)') : null),
        u.guess
          ? h('div', { class: 'muted small' }, `Suggested: ${u.guess.place || `${u.guess.lat.toFixed(4)}, ${u.guess.lon.toFixed(4)}`} · ${Math.round(u.guess.confidence * 100)}% sure`)
          : h('div', { class: 'muted small' }, u.date_uncertain ? 'No suggestion: the date is a guess' : 'No suggestion: no located photo within the time window')),
      u.guess ? h('button', { type: 'button', class: 'link', onclick: () => acceptGuesses([u.id]) }, 'Accept') : null);
    li.addEventListener('dragstart', (e) => {
      const ids = sel && unlocSel.size ? [...unlocSel] : [u.id];
      e.dataTransfer.setData('application/x-memories-ids', JSON.stringify(ids));
      e.dataTransfer.setData('text/plain', `${ids.length} photo(s)`);
      e.dataTransfer.effectAllowed = 'move';
      if (ids.length > 1) {
        const badge = h('div', { class: 'drag-badge' }, `${ids.length} photos`);
        document.body.append(badge);
        e.dataTransfer.setDragImage(badge, 10, 10);
        setTimeout(() => badge.remove());
      }
    });
    if (u.guess) {
      li.addEventListener('mouseenter', () => showGhost(u.guess));
      li.addEventListener('mouseleave', () => showGhost(null));
    }
    return li;
  }

  function showGhost(g) {
    ghost?.remove();
    ghost = null;
    if (!g || !map) return;
    ghost = new ml.Marker({ element: h('div', { class: 'ghost-marker', title: 'Suggested spot' }) }).setLngLat([g.lon, g.lat]).addTo(map);
    const b = map.getBounds();
    if (!b.contains([g.lon, g.lat])) map.easeTo({ center: [g.lon, g.lat], duration: 400 });
  }

  function placeSearch(targets) {
    const results = h('ul', { class: 'place-results', hidden: true });
    const input = h('input', { type: 'search', placeholder: 'Find a place to put the selected photos…', 'aria-label': 'Find a place' });
    let timer, seq = 0;
    input.addEventListener('input', () => {
      clearTimeout(timer);
      timer = setTimeout(async () => {
        const q = input.value.trim();
        const my = ++seq;
        if (q.length < 2) { results.hidden = true; return; }
        let list;
        try { list = await api('/places?q=' + encodeURIComponent(q)); } catch (e) { toast(e.message, true); return; }
        if (my !== seq) return;
        results.hidden = !list.length;
        fill(results, list.map((m) => h('li', {}, h('button', { type: 'button', onclick: async () => {
          const ids = targets();
          map.flyTo({ center: [m.lon, m.lat], zoom: Math.max(map.getZoom(), 11) });
          results.hidden = true;
          if (!ids.length) { toast(`Showing ${m.name}. Select photos to place them here.`); return; }
          if (!await confirmDialog('Place photos?', `Put ${ids.length} photo${ids.length === 1 ? '' : 's'} at ${m.name}, ${m.country}?`, 'Place')) return;
          placeIDs(ids, m.lat, m.lon);
        } }, h('strong', {}, m.name), ` ${m.country}`, m.population ? h('span', { class: 'muted small' }, ` · ${m.population.toLocaleString()} people`) : null))));
      }, 250);
    });
    return h('div', { class: 'place-search' }, input, results);
  }

  async function acceptGuesses(ids) {
    if (!ids.length) return;
    try {
      const r = await api('/media/location/accept', { method: 'POST', body: { ids } });
      toast(`${r.changed} location${r.changed === 1 ? '' : 's'} accepted`, false,
        { label: 'Undo', fn: () => undoWith(() => api('/media/location/restore', { method: 'POST', body: { ids } })) });
    } catch (e) { toast(e.message, true); return; }
    for (const id of ids) unlocSel.delete(id);
    reloadAll();
  }

  // placeIDs puts items at a spot. Default undo clears what was placed.
  async function placeIDs(ids, lat, lon, opts = {}) {
    try {
      const r = await api('/media/location', { method: 'POST', body: { ids, lat, lon } });
      const undo = opts.undo || (() => api('/media/location/restore', { method: 'POST', body: { ids } }));
      toast(opts.label || `${r.changed} photo${r.changed === 1 ? '' : 's'} placed`, false, { label: 'Undo', fn: () => undoWith(undo) });
    } catch (e) { toast(e.message, true); return; }
    for (const id of ids) unlocSel.delete(id);
    reloadAll();
  }

  async function undoWith(fn) {
    try { await fn(); toast('Undone'); } catch (e) { toast(e.message, true); }
    reloadAll();
  }

  function pickSpot(ids) {
    if (!ids.length) return;
    pickCancel?.();
    banner.hidden = false;
    fill(banner, `Click the map to place ${ids.length} photo${ids.length === 1 ? '' : 's'}. `,
      h('button', { type: 'button', class: 'link', onclick: () => pickCancel?.() }, 'Cancel'));
    map.getCanvas().style.cursor = 'crosshair';
    const onClick = (e) => { pickCancel(); placeIDs(ids, e.lngLat.lat, e.lngLat.lng); };
    const onKey = (e) => { if (e.key === 'Escape') pickCancel(); };
    map.once('click', onClick);
    document.addEventListener('keydown', onKey);
    pickCancel = () => {
      map.off('click', onClick);
      document.removeEventListener('keydown', onKey);
      map.getCanvas().style.cursor = '';
      banner.hidden = true;
      pickCancel = null;
    };
  }

  function setupDrop() {
    const accepts = (e) => [...e.dataTransfer.types].includes('application/x-memories-ids');
    canvas.addEventListener('dragover', (e) => {
      if (!accepts(e)) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = 'move';
      canvas.classList.add('drop-target');
    });
    canvas.addEventListener('dragleave', () => canvas.classList.remove('drop-target'));
    canvas.addEventListener('drop', (e) => {
      canvas.classList.remove('drop-target');
      if (!accepts(e)) return;
      e.preventDefault();
      let ids;
      try { ids = JSON.parse(e.dataTransfer.getData('application/x-memories-ids')); } catch { return; }
      const r = canvas.getBoundingClientRect();
      const at = map.unproject([e.clientX - r.left, e.clientY - r.top]);
      placeIDs(ids, at.lat, at.lng);
    });
  }

  async function reloadAll() {
    await Promise.all([loadPoints(), loadTrips(), loadDays(), loadUnlocated()]);
    if (destroyed) return;
    if (selected && !tripIndex.has(selected)) { selected = 0; syncTripParam(); }
    applyData(false);
  }

  // ---- playback (photo by photo) ----
  function buildPlayback() {
    let seq = [];       // indexes into points
    let pos = 0;
    let playing = false;
    let timer = null;
    let anim = 0;
    let marker = null;
    const detailCache = new Map();

    const btn = (label, title, fn) => h('button', { type: 'button', title, 'aria-label': title, onclick: fn }, label);
    const playBtn = btn('▶', 'Play', () => (playing ? pause() : play()));
    const slider = h('input', { type: 'range', min: '0', max: '0', value: '0', 'aria-label': 'Position', class: 'play-slider' });
    const speed = h('select', { 'aria-label': 'Time per photo' }, SPEEDS.map(([v, l]) => h('option', { value: String(v), selected: v === 1 }, l)));
    const counter = h('span', { class: 'muted small nowrap' });
    const bar = h('div', { class: 'playback' },
      btn('⏮', 'Previous photo', () => { pause(); step(-1); }), playBtn, btn('⏭', 'Next photo', () => { pause(); step(1); }),
      slider, counter, speed);
    const card = h('div', { class: 'play-card', hidden: true });
    slider.addEventListener('input', () => { pause(); goTo(Number(slider.value), false); });
    try { speed.value = localStorage.getItem('map.speed') || '1'; } catch {}
    speed.addEventListener('change', () => { try { localStorage.setItem('map.speed', speed.value); } catch {} });

    // The sequence is what is in range (and in the selected trip).
    function setSequence() {
      pause();
      seq = [];
      for (let i = 0; i < points.length; i++) if (inRange[i] && (!selected || tripOf[i] === selected)) seq.push(i);
      slider.max = String(Math.max(0, seq.length - 1));
      bar.hidden = seq.length < 2;
      pos = 0;
      slider.value = '0';
      counter.textContent = seq.length ? `1 / ${seq.length.toLocaleString()}` : '';
      card.hidden = true;
      cancelAnimationFrame(anim); // a running glide would touch the removed marker
      marker?.remove();
      marker = null;
    }

    function play(fromStart = false) {
      if (seq.length < 2) return;
      if (fromStart || pos >= seq.length - 1) goTo(0, true);
      playing = true;
      playBtn.textContent = '⏸';
      playBtn.title = 'Pause';
      playBtn.setAttribute('aria-label', 'Pause');
      if (!marker) goTo(pos, true);
      schedule();
    }

    function pause() {
      playing = false;
      clearTimeout(timer);
      playBtn.textContent = '▶';
      playBtn.title = 'Play';
      playBtn.setAttribute('aria-label', 'Play');
    }

    function schedule() {
      clearTimeout(timer);
      if (!playing) return;
      timer = setTimeout(() => {
        if (pos >= seq.length - 1) { pause(); return; }
        step(1);
        schedule();
      }, Number(speed.value) * 1000);
    }

    function step(d) { goTo(Math.max(0, Math.min(seq.length - 1, pos + d)), false, true); }

    function goTo(p, jump, animate = false) {
      if (!seq.length) return;
      const from = marker?.getLngLat();
      pos = p;
      slider.value = String(p);
      counter.textContent = `${(p + 1).toLocaleString()} / ${seq.length.toLocaleString()}`;
      const pt = points[seq[p]];
      let to = [pt[LON], pt[LAT]];
      if (from) to = [unwrap(from.lng, pt[LON]), pt[LAT]];
      if (!marker) marker = new ml.Marker({ element: h('div', { class: 'play-marker' }) }).setLngLat(to).addTo(map);
      cancelAnimationFrame(anim);
      const far = from ? Math.abs(from.lng - to[0]) + Math.abs(from.lat - to[1]) > 5 : true;
      if (animate && from && !far) {
        const dur = Math.min(700, Number(speed.value) * 600);
        const t0 = performance.now();
        const tick = (now) => {
          const k = Math.min(1, (now - t0) / dur);
          marker.setLngLat([from.lng + (to[0] - from.lng) * k, from.lat + (to[1] - from.lat) * k]);
          if (k < 1) anim = requestAnimationFrame(tick);
        };
        anim = requestAnimationFrame(tick);
      } else {
        marker.setLngLat(to);
      }
      follow(to, far || jump);
      timeline.highlight(pt[DAYK] || null);
      showCard(pt[ID]);
    }

    function follow(to, far) {
      const c = map.project(to);
      const { clientWidth: w, clientHeight: hgt } = canvas;
      const inside = c.x > w * 0.2 && c.x < w * 0.8 && c.y > hgt * 0.2 && c.y < hgt * 0.8;
      if (inside && !far) return;
      if (far) map.flyTo({ center: to, zoom: Math.max(map.getZoom(), 11), speed: 2.4 });
      else map.easeTo({ center: to, duration: 600 });
    }

    async function showCard(id) {
      card.hidden = false;
      const img = h('img', { src: thumbURL(id, 'm'), alt: '' });
      const text = h('div', { class: 'play-text' }, h('div', { class: 'muted small' }, '…'));
      const i = seq[pos];
      const tid = tripOf[i];
      const canSplit = !share && tid && i > 0 && tripOf[i - 1] === tid;
      const trip = trips.find((t) => t.id === tid);
      fill(card,
        h('button', { type: 'button', class: 'play-thumb', title: 'Open', onclick: () => openSequenceViewer() }, img),
        text,
        canSplit ? h('button', { type: 'button', class: 'link small', title: 'This photo starts a new trip', onclick: () => splitHere(tid, id) }, 'Split trip here') : null);
      let d = detailCache.get(id);
      if (!d) {
        try { d = await api(`/media/${id}`); detailCache.set(id, d); } catch { return; }
      }
      if (points[seq[pos]]?.[ID] !== id) return; // moved on meanwhile
      const m = d.item;
      fill(text,
        h('div', { class: 'small' }, fmtLocal(m.taken_local)),
        h('div', { class: 'muted small' }, [m.district, [m.city, m.country].filter(Boolean).join(', ')].filter(Boolean).join(' · ') || ' '),
        trip ? h('div', { class: 'small' }, h('span', { class: 'swatch', style: { background: colorOf(trip.id) } }), trip.name) : null);
    }

    function openSequenceViewer() {
      pause();
      const ids = seq.map((i) => points[i][ID]);
      openViewer(ids, pos, { onClose: (last) => goTo(last, true) });
    }

    async function splitHere(tid, id) {
      pause();
      await editTrip(async () => {
        if (!await confirmDialog('Split trip?', 'This photo and everything after it become a new trip.', 'Split')) return false;
        await api(`/trips/${tid}/split`, { method: 'POST', body: { media_id: id } });
      });
    }

    function jumpToId(id) {
      const p = seq.findIndex((i) => points[i][ID] === id);
      if (p >= 0) goTo(p, true);
    }

    function destroy() { pause(); cancelAnimationFrame(anim); marker?.remove(); }

    return { bar, card, setSequence, play, jumpToId, destroy };
  }

  // ---- controller ----
  return {
    async update(r) {
      const old = params;
      params = r.params;
      navigate = r.navigate;
      const newSel = Number(params.get('trip')) || 0;
      const filtersChanged = serverParams(old).toString() !== serverParams(params).toString();
      const rangeChanged = JSON.stringify(rangeOf(old)) !== JSON.stringify(rangeOf(params));
      if (filtersChanged || rangeChanged) drawFilters();
      selected = newSel;
      readRange();
      if (filtersChanged) {
        await Promise.all([loadPoints(), loadDays(), loadUnlocated()]);
        if (!destroyed) applyData(true);
      } else if (rangeChanged) {
        const r2 = rangeOf(params);
        timeline.setRange(r2.from, r2.to);
        await loadUnlocated();
        if (!destroyed) applyData(false);
      } else {
        afterSelect();
      }
    },
    destroy() {
      destroyed = true;
      clearTimeout(pollTimer);
      pickCancel?.();
      darkQuery.removeEventListener('change', onTheme);
      playback.destroy();
      timeline.destroy();
      clearMarkers();
      ghost?.remove();
      map?.remove();
    },
  };
}
