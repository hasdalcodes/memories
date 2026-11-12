import { h, fill } from '../dom.js';

// Timeline: a histogram of items per day (where taken) with a draggable
// range selection, presets and zoom.
//
//   const tl = createTimeline(el, { onRange(from, to), onHover(range) })
//   tl.setDays([[20230512, 12], ...])   items per local day
//   tl.setRange('2023-05-01', '2023-05-31') | tl.setRange(null, null)
//   tl.setTripRange([fromKey, toKey] | null)  enables the "Current trip" preset
//   tl.highlight(dayKey | null)          marks the bar containing that day
//
// onRange gets 'YYYY-MM-DD' strings (or nulls for "all time"); onHover gets
// [fromKey, toKey] day keys of the bar under the pointer, or null.

const DAY = 86400000;
const keyToNum = (k) => Date.UTC(Math.floor(k / 10000), Math.floor(k / 100) % 100 - 1, k % 100) / DAY;
const numToDate = (n) => new Date(n * DAY);
const numToKey = (n) => { const d = numToDate(n); return d.getUTCFullYear() * 10000 + (d.getUTCMonth() + 1) * 100 + d.getUTCDate(); };
const numToISO = (n) => numToDate(n).toISOString().slice(0, 10);
export const isoToNum = (s) => s && /^\d{4}-\d{2}-\d{2}/.test(s) ? Date.UTC(+s.slice(0, 4), +s.slice(5, 7) - 1, +s.slice(8, 10)) / DAY : null;

const fmt = {
  day: new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' }),
  month: new Intl.DateTimeFormat(undefined, { month: 'short', year: 'numeric', timeZone: 'UTC' }),
  monthShort: new Intl.DateTimeFormat(undefined, { month: 'short', timeZone: 'UTC' }),
  dayShort: new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short', timeZone: 'UTC' }),
};

// Bucket units: start-of-bucket and next-bucket functions on day numbers.
const UNITS = {
  day: { start: (n) => n, next: (n) => n + 1 },
  week: { start: (n) => n - ((numToDate(n).getUTCDay() + 6) % 7), next: (n) => n + 7 }, // Monday weeks
  month: {
    start: (n) => { const d = numToDate(n); return Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), 1) / DAY; },
    next: (n) => { const d = numToDate(n); return Date.UTC(d.getUTCFullYear(), d.getUTCMonth() + 1, 1) / DAY; },
  },
  year: {
    start: (n) => Date.UTC(numToDate(n).getUTCFullYear(), 0, 1) / DAY,
    next: (n) => Date.UTC(numToDate(n).getUTCFullYear() + 1, 0, 1) / DAY,
  },
};

function pickUnit(span) {
  if (span <= 150) return 'day';
  if (span <= 150 * 7) return 'week';
  if (span <= 150 * 30.5) return 'month';
  return 'year';
}

function bucketLabel(unit, a, b) {
  if (unit === 'day') return fmt.day.format(numToDate(a));
  if (unit === 'week') return `${fmt.dayShort.format(numToDate(a))} – ${fmt.day.format(numToDate(b - 1))}`;
  if (unit === 'month') return fmt.month.format(numToDate(a));
  return String(numToDate(a).getUTCFullYear());
}

const CHART_H = 64, AXIS_H = 16, PAD = 6;

export function createTimeline(el, { onRange, onHover } = {}) {
  const canvas = h('canvas', { class: 'tl-canvas', role: 'img', 'aria-label': 'Photos over time' });
  const tip = h('div', { class: 'tl-tip', hidden: true });
  const info = h('span', { class: 'tl-info muted small' });
  const presets = h('div', { class: 'tl-presets row wrap' });
  const root = h('div', { class: 'timeline' }, h('div', { class: 'tl-chart' }, canvas, tip), h('div', { class: 'row wrap tl-bar' }, presets, h('span', { class: 'spacer' }), info));
  el.append(root);

  let days = [];          // [[num, count]] sorted
  let dataMin = 0, dataMax = 0;
  let view = null;        // [from, to] day numbers shown
  let range = null;       // [from, to] selected (inclusive) or null
  let tripRange = null;   // [from, to] day numbers
  let hl = null;          // highlighted day number
  let buckets = [];       // [{a, b, n}] b exclusive
  let unit = 'month';
  let drag = null;        // {mode, start, orig}
  let hoverBucket = null;

  const css = (name, fallback) => getComputedStyle(root).getPropertyValue(name).trim() || fallback;

  function layout() {
    const w = Math.max(100, canvas.clientWidth);
    const dpr = devicePixelRatio || 1;
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round((CHART_H + AXIS_H) * dpr);
    return { w, dpr };
  }

  const xOf = (n, w) => PAD + ((n - view[0]) / (view[1] + 1 - view[0])) * (w - 2 * PAD);
  const nOf = (x, w) => Math.floor(view[0] + ((x - PAD) / (w - 2 * PAD)) * (view[1] + 1 - view[0]));

  function rebucket() {
    if (!view) return;
    unit = pickUnit(view[1] - view[0] + 1);
    const u = UNITS[unit];
    buckets = [];
    const index = new Map();
    for (let a = u.start(view[0]); a <= view[1]; a = u.next(a)) {
      index.set(a, buckets.length);
      buckets.push({ a, b: u.next(a), n: 0 });
    }
    for (const [n, c] of days) {
      if (n < view[0] || n > view[1]) continue;
      const i = index.get(u.start(n));
      if (i != null) buckets[i].n += c;
    }
  }

  function draw() {
    const { w, dpr } = layout();
    const g = canvas.getContext('2d');
    g.setTransform(dpr, 0, 0, dpr, 0, 0);
    g.clearRect(0, 0, w, CHART_H + AXIS_H);
    if (!view || !buckets.length) {
      g.fillStyle = css('--muted', '#888');
      g.font = '12px system-ui, sans-serif';
      g.fillText(days.length ? '' : 'No dated items', PAD, CHART_H / 2);
      return;
    }
    const accent = css('--accent', '#2f6fdf'), muted = css('--muted', '#888'), line = css('--line', '#ddd'), fg = css('--fg', '#222');
    const maxN = Math.max(1, ...buckets.map((b) => b.n));
    // Bars (square-root scale so small days stay visible next to big ones).
    for (const bk of buckets) {
      if (!bk.n) continue;
      const x0 = xOf(Math.max(bk.a, view[0]), w), x1 = xOf(Math.min(bk.b, view[1] + 1), w);
      const bh = Math.max(2, Math.sqrt(bk.n / maxN) * (CHART_H - 8));
      const inSel = !range || (bk.b > range[0] && bk.a <= range[1]);
      g.fillStyle = inSel ? accent : muted;
      g.globalAlpha = inSel ? 0.9 : 0.35;
      g.fillRect(x0 + 0.5, CHART_H - bh, Math.max(1, x1 - x0 - 1), bh);
    }
    g.globalAlpha = 1;
    // Highlight (hover sync from the map).
    if (hl != null && hl >= view[0] && hl <= view[1]) {
      const u = UNITS[unit], a = u.start(hl), b = u.next(a);
      g.fillStyle = css('--warn', '#e69500');
      g.globalAlpha = 0.35;
      g.fillRect(xOf(a, w), 0, Math.max(2, xOf(b, w) - xOf(a, w)), CHART_H);
      g.globalAlpha = 1;
    }
    // Selection: dim outside, handles at the edges.
    if (range) {
      const x0 = xOf(Math.max(range[0], view[0]), w), x1 = xOf(Math.min(range[1] + 1, view[1] + 1), w);
      g.fillStyle = css('--bg', '#fff');
      g.globalAlpha = 0.55;
      g.fillRect(0, 0, Math.max(0, x0), CHART_H);
      g.fillRect(x1, 0, w - x1, CHART_H);
      g.globalAlpha = 1;
      g.strokeStyle = accent;
      g.lineWidth = 2;
      for (const x of [x0, x1]) {
        if (x < 0 || x > w) continue;
        g.beginPath(); g.moveTo(x, 0); g.lineTo(x, CHART_H); g.stroke();
        g.fillStyle = accent;
        g.fillRect(x - 3, CHART_H / 2 - 8, 6, 16);
      }
    }
    // Axis.
    g.strokeStyle = line;
    g.lineWidth = 1;
    g.beginPath(); g.moveTo(0, CHART_H + 0.5); g.lineTo(w, CHART_H + 0.5); g.stroke();
    g.fillStyle = fg;
    g.font = '11px system-ui, sans-serif';
    const span = view[1] - view[0] + 1;
    const tickUnit = span > 365 * 2.5 ? 'year' : span > 75 ? 'month' : 'day';
    const tu = UNITS[tickUnit];
    let lastX = -Infinity;
    for (let a = tu.start(view[0]); a <= view[1]; a = tu.next(a)) {
      if (a < view[0]) continue;
      const x = xOf(a, w);
      const d = numToDate(a);
      const label = tickUnit === 'year' ? String(d.getUTCFullYear())
        : tickUnit === 'month' ? (d.getUTCMonth() === 0 ? String(d.getUTCFullYear()) : fmt.monthShort.format(d))
        : (d.getUTCDate() === 1 ? fmt.monthShort.format(d) : String(d.getUTCDate()));
      const tw = g.measureText(label).width;
      if (x - lastX < tw + 10) continue;
      g.fillRect(x, CHART_H, 1, 4);
      g.fillText(label, x + 2, CHART_H + AXIS_H - 3);
      lastX = x;
    }
  }

  function countIn(a, b) {
    let n = 0;
    for (const [d, c] of days) if (d >= a && d <= b) n += c;
    return n;
  }

  function drawInfo() {
    const total = countIn(-Infinity, Infinity);
    if (!range) info.textContent = days.length ? `All time · ${total.toLocaleString()} items` : '';
    else {
      const a = fmt.day.format(numToDate(range[0])), b = fmt.day.format(numToDate(range[1]));
      info.textContent = `${a === b ? a : `${a} – ${b}`} · ${countIn(range[0], range[1]).toLocaleString()} of ${total.toLocaleString()} items`;
    }
    const years = [...new Set(days.map(([n]) => numToDate(n).getUTCFullYear()))];
    const btn = (label, title, active, fn) => h('button', { type: 'button', class: 'chip-btn' + (active ? ' active' : ''), title, onclick: fn }, label);
    const isYear = (y) => range && range[0] === Date.UTC(y, 0, 1) / DAY && range[1] === Date.UTC(y, 11, 31) / DAY;
    const zoomed = view && (view[0] > dataMin || view[1] < dataMax);
    fill(presets,
      btn('All time', 'Clear the range', !range, () => commit(null)),
      years.map((y) => btn(String(y), `Only ${y}`, isYear(y), () => commit([Date.UTC(y, 0, 1) / DAY, Date.UTC(y, 11, 31) / DAY]))),
      tripRange ? btn('Current trip', 'The selected trip\'s days', range && range[0] === tripRange[0] && range[1] === tripRange[1], () => commit(tripRange.slice())) : null,
      range && !zoomed && range[1] - range[0] < (dataMax - dataMin) / 3 ? btn('Zoom to range', 'Show finer bars for the selected range', false, () => zoomTo(range)) : null,
      zoomed ? btn('Zoom out', 'Show all time', false, () => zoomTo(null)) : null,
    );
  }

  function zoomTo(r) {
    if (r) {
      const pad = Math.max(1, Math.round((r[1] - r[0]) * 0.1));
      view = [Math.max(dataMin, r[0] - pad), Math.min(dataMax, r[1] + pad)];
    } else view = [dataMin, dataMax];
    rebucket(); draw(); drawInfo();
  }

  function commit(r) {
    range = r;
    draw(); drawInfo();
    onRange?.(r ? numToISO(r[0]) : null, r ? numToISO(r[1]) : null);
  }

  // ---- pointer interaction ----
  function bucketAt(x, w) {
    const n = nOf(x, w);
    return buckets.find((b) => n >= b.a && n < b.b) || null;
  }

  canvas.addEventListener('pointerdown', (e) => {
    if (!view || e.button !== 0) return;
    const w = canvas.clientWidth, x = e.offsetX, n = nOf(x, w);
    canvas.setPointerCapture(e.pointerId);
    if (range) {
      const x0 = xOf(range[0], w), x1 = xOf(range[1] + 1, w);
      if (Math.abs(x - x0) < 8) { drag = { mode: 'from', x }; return; }
      if (Math.abs(x - x1) < 8) { drag = { mode: 'to', x }; return; }
      if (x > x0 && x < x1) { drag = { mode: 'move', x, start: n, orig: range.slice() }; return; }
    }
    drag = { mode: 'new', x, start: n, moved: false };
  });

  canvas.addEventListener('pointermove', (e) => {
    const w = canvas.clientWidth, x = e.offsetX;
    if (!view) return;
    const n = Math.max(view[0], Math.min(view[1], nOf(x, w)));
    if (drag) {
      if (Math.abs(x - drag.x) > 3) drag.moved = true;
      if (drag.mode === 'new' && drag.moved) range = [Math.min(drag.start, n), Math.max(drag.start, n)];
      else if (drag.mode === 'from') range = [Math.min(n, range[1]), range[1]];
      else if (drag.mode === 'to') range = [range[0], Math.max(n, range[0])];
      else if (drag.mode === 'move') {
        const d = n - drag.start;
        range = [drag.orig[0] + d, drag.orig[1] + d];
      }
      draw();
      return;
    }
    const bk = bucketAt(x, w);
    canvas.style.cursor = range && (Math.abs(x - xOf(range[0], w)) < 8 || Math.abs(x - xOf(range[1] + 1, w)) < 8) ? 'ew-resize' : 'crosshair';
    if (bk !== hoverBucket) {
      hoverBucket = bk;
      onHover?.(bk ? [numToKey(bk.a), numToKey(bk.b - 1)] : null);
    }
    if (!bk) { tip.hidden = true; return; }
    tip.hidden = false;
    tip.textContent = `${bucketLabel(unit, bk.a, bk.b)} · ${bk.n.toLocaleString()} item${bk.n === 1 ? '' : 's'}`;
    tip.style.left = `${Math.min(Math.max(0, x - tip.offsetWidth / 2), w - tip.offsetWidth)}px`;
  });

  const endDrag = (e) => {
    if (!drag) return;
    const w = canvas.clientWidth;
    if (drag.mode === 'new' && !drag.moved) {
      // A click selects the bar under the pointer (click it again to clear).
      const bk = bucketAt(e.offsetX, w);
      if (bk) {
        const r = [bk.a, bk.b - 1];
        drag = null;
        commit(range && range[0] === r[0] && range[1] === r[1] ? null : r);
        return;
      }
    }
    drag = null;
    commit(range);
  };
  canvas.addEventListener('pointerup', endDrag);
  canvas.addEventListener('pointercancel', () => { drag = null; draw(); });
  canvas.addEventListener('pointerleave', () => {
    tip.hidden = true;
    if (hoverBucket) { hoverBucket = null; onHover?.(null); }
  });

  const ro = new ResizeObserver(() => draw());
  ro.observe(canvas);
  const scheme = matchMedia('(prefers-color-scheme: dark)');
  const redraw = () => draw();
  scheme.addEventListener('change', redraw);

  return {
    setDays(d) {
      days = d.map(([k, c]) => [keyToNum(k), c]);
      if (days.length) {
        dataMin = days[0][0];
        dataMax = days[days.length - 1][0];
        if (dataMax - dataMin < 6) { dataMin -= 3; dataMax += 3; }
        view = [dataMin, dataMax];
      } else view = null;
      rebucket(); draw(); drawInfo();
    },
    setRange(from, to) {
      const a = isoToNum(from), b = isoToNum(to);
      range = a == null && b == null ? null : [a ?? dataMin, b ?? dataMax];
      draw(); drawInfo();
    },
    setTripRange(r) { tripRange = r ? [keyToNum(r[0]), keyToNum(r[1])] : null; drawInfo(); },
    highlight(k) { hl = k ? keyToNum(k) : null; draw(); },
    destroy() { ro.disconnect(); scheme.removeEventListener('change', redraw); root.remove(); },
  };
}

// rangeOf turns URL params into the timeline range ('YYYY-MM-DD' strings).
export function rangeOf(params) {
  const y = params.get('year');
  let from = params.get('from') || '', to = params.get('to') || '';
  if (y && !from && !to) { from = `${y}-01-01`; to = `${y}-12-31`; }
  return { from: from.slice(0, 10) || null, to: to.slice(0, 10) || null };
}

// withRange returns params with the timeline range applied.
export function withRange(params, from, to) {
  const p = new URLSearchParams(params);
  p.delete('year');
  if (from) p.set('from', from); else p.delete('from');
  if (to) p.set('to', to); else p.delete('to');
  return p;
}

// withoutRange drops every date-range parameter (the timeline itself always
// shows all time).
export function withoutRange(params) {
  const p = new URLSearchParams(params);
  for (const k of ['from', 'to', 'year']) p.delete(k);
  return p;
}
