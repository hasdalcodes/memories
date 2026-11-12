import { h, thumbURL, fmtDayKey } from '../dom.js';

// Index row layout from /api/v1/media/index.
export const ID = 0, DAY = 1, W = 2, H = 3, VIDEO = 4, UNCERTAIN = 5;

const TARGET = 180;   // desired tile edge, px
const GAP = 4;
const HEADER = 44;    // day header height
const OVERSCAN = 1200; // px rendered above/below the viewport

// createGrid renders a virtualized, day-grouped thumbnail grid into container.
// Only blocks near the viewport exist in the DOM, so 50k items stay smooth.
//
// opts.onOpen(index)        click on a tile (when not selecting)
// opts.selection            Set of ids (shared with the caller)
// opts.onSelectionChange()  called after the selection changes
export function createGrid(container, items, opts) {
  const sel = opts.selection;
  let blocks = [];      // {y, h, header?, day, start, end}
  let tile = TARGET, cols = 1;
  let lastClicked = -1;
  const rendered = new Map(); // block index -> element

  const inner = h('div', { class: 'grid-inner' });
  container.replaceChildren(inner);

  function layout() {
    const width = container.clientWidth || 800;
    cols = Math.max(2, Math.floor((width + GAP) / (TARGET + GAP)));
    tile = (width - GAP * (cols - 1)) / cols;
    blocks = [];
    let y = 0;
    let i = 0;
    while (i < items.length) {
      const day = items[i][DAY];
      let end = i;
      while (end < items.length && items[end][DAY] === day) end++;
      blocks.push({ y, h: HEADER, header: true, day, start: i, end });
      y += HEADER;
      for (let r = i; r < end; r += cols) {
        blocks.push({ y, h: tile + GAP, day, start: r, end: Math.min(r + cols, end) });
        y += tile + GAP;
      }
      i = end;
    }
    inner.style.height = `${y}px`;
    for (const el of rendered.values()) el.remove();
    rendered.clear();
    render();
  }

  // First block whose bottom is below y (binary search).
  function firstVisible(y) {
    let lo = 0, hi = blocks.length - 1, ans = blocks.length;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      if (blocks[mid].y + blocks[mid].h >= y) { ans = mid; hi = mid - 1; } else lo = mid + 1;
    }
    return ans;
  }

  function render() {
    const top = window.scrollY - (container.getBoundingClientRect().top + window.scrollY);
    const from = top - OVERSCAN, to = top + window.innerHeight + OVERSCAN;
    const keep = new Set();
    for (let b = firstVisible(from); b < blocks.length && blocks[b].y <= to; b++) {
      keep.add(b);
      if (!rendered.has(b)) {
        const el = buildBlock(blocks[b], b);
        rendered.set(b, el);
        inner.append(el);
      }
    }
    for (const [b, el] of rendered) {
      if (!keep.has(b)) { el.remove(); rendered.delete(b); }
    }
  }

  function buildBlock(bl) {
    const el = h('div', { class: bl.header ? 'grid-header' : 'grid-row', style: { top: `${bl.y}px`, height: `${bl.h}px` } });
    if (bl.header) {
      const count = bl.end - bl.start;
      el.append(
        h('span', { class: 'day' }, fmtDayKey(bl.day)),
        h('span', { class: 'muted' }, `${count} item${count === 1 ? '' : 's'}`),
        h('button', { type: 'button', class: 'link select-day', onclick: () => toggleRange(bl.start, bl.end) }, 'Select day'),
      );
      return el;
    }
    for (let i = bl.start; i < bl.end; i++) {
      const it = items[i];
      const t = h('div', {
        class: 'tile' + (sel.has(it[ID]) ? ' selected' : ''),
        dataset: { i: String(i), id: String(it[ID]) },
        style: { width: `${tile}px`, height: `${tile}px` },
        tabindex: '0',
      },
        h('img', { src: thumbURL(it[ID]), alt: '', loading: 'lazy', decoding: 'async', draggable: 'false' }),
        it[VIDEO] ? h('span', { class: 'badge video', title: 'Video' }, '▶') : null,
        it[UNCERTAIN] ? h('span', { class: 'badge uncertain', title: 'Date is a guess (from file name or file date)' }, '?') : null,
        h('button', { type: 'button', class: 'check', 'aria-label': 'Select', title: 'Select' }, '✓'),
      );
      el.append(t);
    }
    return el;
  }

  function toggleRange(start, end) {
    const ids = items.slice(start, end).map((x) => x[ID]);
    const allOn = ids.every((id) => sel.has(id));
    for (const id of ids) allOn ? sel.delete(id) : sel.add(id);
    changed();
  }

  function changed() {
    for (const t of inner.querySelectorAll('.tile')) t.classList.toggle('selected', sel.has(Number(t.dataset.id)));
    container.classList.toggle('selecting', sel.size > 0);
    opts.onSelectionChange?.();
  }

  function onClick(e) {
    const t = e.target.closest('.tile');
    if (!t) return;
    const i = Number(t.dataset.i);
    const id = items[i][ID];
    if (e.shiftKey && lastClicked >= 0) {
      const [a, b] = [Math.min(lastClicked, i), Math.max(lastClicked, i)];
      for (let k = a; k <= b; k++) sel.add(items[k][ID]);
      changed();
    } else if (e.target.closest('.check') || sel.size > 0 || e.ctrlKey || e.metaKey) {
      sel.has(id) ? sel.delete(id) : sel.add(id);
      changed();
    } else {
      opts.onOpen?.(i);
    }
    lastClicked = i;
  }

  function onKey(e) {
    if (e.key === 'Enter' && e.target.classList.contains('tile')) opts.onOpen?.(Number(e.target.dataset.i));
  }

  let raf = 0;
  const onScroll = () => { if (!raf) raf = requestAnimationFrame(() => { raf = 0; render(); }); };
  let lastWidth = container.clientWidth;
  const ro = new ResizeObserver(() => {
    if (container.clientWidth !== lastWidth) { lastWidth = container.clientWidth; layout(); }
  });

  inner.addEventListener('click', onClick);
  inner.addEventListener('keydown', onKey);
  window.addEventListener('scroll', onScroll, { passive: true });
  ro.observe(container);
  layout();
  changed();

  return {
    // Scroll so item i is visible (e.g. after closing the viewer).
    reveal(i) {
      const b = blocks.find((bl) => !bl.header && i >= bl.start && i < bl.end);
      if (!b) return;
      const abs = container.getBoundingClientRect().top + window.scrollY + b.y;
      if (abs < window.scrollY || abs + b.h > window.scrollY + window.innerHeight) {
        window.scrollTo({ top: abs - window.innerHeight / 3 });
      }
    },
    refreshSelection: changed,
    destroy() {
      window.removeEventListener('scroll', onScroll);
      ro.disconnect();
      cancelAnimationFrame(raf);
    },
  };
}
