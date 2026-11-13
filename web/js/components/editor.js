import { api } from '../api.js';
import { h, toast, thumbURL, modal } from '../dom.js';
import { undoToast } from './fileops.js';

// openEditor edits a photo: turn, straighten, crop, light and colour,
// presets. The original is never changed: saving writes a copy next to it.
// onSaved(newId) runs after a copy was saved.

const ASPECTS = [['free', 'Free'], ['orig', 'Original'], ['1', '1:1'], ['1.3333', '4:3'], ['1.5', '3:2'], ['1.7778', '16:9']];
const SLIDERS = [
  ['exposure', 'Exposure', -2, 2, 0.1],
  ['contrast', 'Contrast', -1, 1, 0.05],
  ['saturation', 'Saturation', -1, 1, 0.05],
  ['warmth', 'Warmth', -1, 1, 0.05],
];
const PRESETS = [['', 'None'], ['bw', 'Black & white'], ['sepia', 'Sepia'], ['vivid', 'Vivid'], ['faded', 'Faded']];
const blank = () => ({ rotate: 0, flip_h: false, flip_v: false, straighten: 0, crop: null, exposure: 0, contrast: 0, saturation: 0, warmth: 0, preset: '' });

export function openEditor(detail, { onSaved } = {}) {
  const id = detail.item.id;
  const name = detail.item.path.split('/').pop();
  let p = blank();
  let cropping = false;
  let aspect = 'free';
  let comparing = false;
  let timer = null, seq = 0;

  const img = h('img', { class: 'editor-img', alt: 'Edited preview', draggable: 'false' });
  const before = h('img', { class: 'editor-img', alt: 'Original', src: thumbURL(id, 'm'), hidden: true });
  const cropBox = h('div', { class: 'crop-box', hidden: true },
    ...['nw', 'ne', 'sw', 'se'].map((c) => h('span', { class: 'crop-handle ' + c, dataset: { corner: c } })));
  const frame = h('div', { class: 'editor-frame' }, img, cropBox);
  const busy = h('div', { class: 'editor-busy', hidden: true }, 'Rendering…');
  const stage = h('div', { class: 'editor-stage' }, h('figure', { class: 'compare-before', hidden: true }, before, h('figcaption', {}, 'Before')),
    h('figure', {}, frame, h('figcaption', { class: 'after-label', hidden: true }, 'After')), busy);

  const range = (key, label, min, max, step) => {
    const out = h('output', {}, '0');
    const input = h('input', { type: 'range', min: String(min), max: String(max), step: String(step), value: String(p[key]), 'aria-label': label, dataset: { key } });
    input.addEventListener('input', () => {
      p[key] = Number(input.value);
      out.textContent = fmt(p[key]);
      if (key === 'straighten') p.crop = null;
      refresh(true);
    });
    input.addEventListener('dblclick', () => { input.value = '0'; input.dispatchEvent(new Event('input')); });
    return h('label', { class: 'slider' }, h('span', { class: 'row' }, label, h('span', { class: 'spacer' }), out), input);
  };
  const fmt = (v) => (v > 0 ? '+' : '') + (Math.round(v * 100) / 100);

  const turn = (fn) => () => { fn(); p.crop = null; refresh(); };
  const aspectSel = h('select', { 'aria-label': 'Crop shape' }, ASPECTS.map(([v, l]) => h('option', { value: v }, l)));
  aspectSel.addEventListener('change', () => { aspect = aspectSel.value; if (cropping) { fitAspect(); drawCrop(); } });
  const cropBtn = h('button', { type: 'button', 'aria-pressed': 'false', onclick: () => setCropping(!cropping) }, 'Crop');
  const presetRow = h('div', { class: 'chips' }, PRESETS.map(([v, l]) =>
    h('button', { type: 'button', class: 'chip-btn' + (v === p.preset ? ' active' : ''), dataset: { preset: v }, onclick: () => { p.preset = v; markPreset(); refresh(); } }, l)));
  const markPreset = () => { for (const b of presetRow.children) b.classList.toggle('active', b.dataset.preset === p.preset); };
  const compareBtn = h('button', { type: 'button', 'aria-pressed': 'false', onclick: () => {
    comparing = !comparing;
    compareBtn.setAttribute('aria-pressed', String(comparing));
    stage.classList.toggle('comparing', comparing);
    stage.querySelector('.compare-before').hidden = !comparing;
    before.hidden = !comparing;
    stage.querySelector('.after-label').hidden = !comparing;
  } }, 'Compare');
  const saveBtn = h('button', { type: 'button', class: 'primary', onclick: save }, 'Save copy…');

  const panel = h('aside', { class: 'editor-panel' },
    h('section', {}, h('h3', {}, 'Turn'),
      h('div', { class: 'row wrap' },
        h('button', { type: 'button', title: 'Rotate left', onclick: turn(() => { p.rotate = (p.rotate + 270) % 360; }) }, '⟲ Left'),
        h('button', { type: 'button', title: 'Rotate right', onclick: turn(() => { p.rotate = (p.rotate + 90) % 360; }) }, '⟳ Right'),
        h('button', { type: 'button', title: 'Mirror left to right', onclick: turn(() => { p.flip_h = !p.flip_h; }) }, '⇋ Mirror'),
        h('button', { type: 'button', title: 'Flip upside down', onclick: turn(() => { p.flip_v = !p.flip_v; }) }, '⇅ Flip')),
      range('straighten', 'Straighten (°)', -45, 45, 0.5)),
    h('section', {}, h('h3', {}, 'Crop'),
      h('div', { class: 'row wrap' }, cropBtn, aspectSel,
        h('button', { type: 'button', class: 'link', onclick: () => { p.crop = null; if (cropping) { fitAspect(); drawCrop(); } else refresh(); } }, 'Reset'))),
    h('section', {}, h('h3', {}, 'Light & colour'), SLIDERS.map((s) => range(...s))),
    h('section', {}, h('h3', {}, 'Look'), presetRow),
  );
  const root = h('div', { class: 'editor', role: 'dialog', 'aria-modal': 'true', 'aria-label': `Edit ${name}`, tabindex: '-1' },
    h('div', { class: 'viewer-bar' },
      h('strong', {}, 'Edit'), h('span', { class: 'muted break' }, name),
      h('span', { class: 'spacer' }),
      compareBtn,
      h('button', { type: 'button', onclick: reset }, 'Reset all'),
      h('button', { type: 'button', onclick: () => close() }, 'Cancel'),
      saveBtn),
    h('div', { class: 'editor-body' }, stage, panel));

  function query(withCrop) {
    const q = new URLSearchParams({ size: '1024' });
    for (const k of ['rotate', 'straighten', 'exposure', 'contrast', 'saturation', 'warmth']) if (p[k]) q.set(k, String(p[k]));
    if (p.flip_h) q.set('flip_h', '1');
    if (p.flip_v) q.set('flip_v', '1');
    if (p.preset) q.set('preset', p.preset);
    if (withCrop && p.crop) q.set('crop', [p.crop.x, p.crop.y, p.crop.w, p.crop.h].map((v) => v.toFixed(4)).join(','));
    return q;
  }

  // refresh loads a new preview (debounced for sliders).
  function refresh(debounce = false) {
    clearTimeout(timer);
    const go = () => {
      const my = ++seq;
      busy.hidden = false;
      const next = new Image();
      next.onload = () => {
        if (my !== seq) return;
        img.src = next.src;
        busy.hidden = true;
        if (cropping) { if (!p.crop) fitAspect(); drawCrop(); }
      };
      next.onerror = () => { if (my === seq) { busy.hidden = true; toast('Preview failed', true); } };
      next.src = `/api/v1/media/${id}/edit/preview?${query(!cropping)}`;
    };
    if (debounce) timer = setTimeout(go, 200); else go();
  }

  function reset() {
    p = blank();
    for (const input of panel.querySelectorAll('input[type=range]')) {
      input.value = '0';
      input.closest('label').querySelector('output').textContent = '0';
    }
    markPreset();
    setCropping(false);
    refresh();
  }

  function setCropping(on) {
    cropping = on;
    cropBtn.setAttribute('aria-pressed', String(on));
    cropBtn.textContent = on ? 'Done cropping' : 'Crop';
    cropBox.hidden = !on;
    refresh(); // with the crop shown as a frame, or applied
  }

  // ratio of the crop in normalized units (w/h), or null when free.
  function normRatio() {
    if (aspect === 'free' || !img.naturalWidth) return null;
    const r = aspect === 'orig' ? img.naturalWidth / img.naturalHeight : Number(aspect);
    return r * img.naturalHeight / img.naturalWidth;
  }

  // fitAspect makes the largest centred crop of the chosen shape.
  function fitAspect() {
    const r = normRatio();
    if (!r) { p.crop = p.crop || { x: 0, y: 0, w: 1, h: 1 }; return; }
    let w = 1, hh = w / r;
    if (hh > 1) { hh = 1; w = r; }
    p.crop = { x: (1 - w) / 2, y: (1 - hh) / 2, w, h: hh };
  }

  function drawCrop() {
    const c = p.crop || { x: 0, y: 0, w: 1, h: 1 };
    Object.assign(cropBox.style, { left: `${c.x * 100}%`, top: `${c.y * 100}%`, width: `${c.w * 100}%`, height: `${c.h * 100}%` });
  }

  // Dragging the frame moves it; dragging a corner resizes it.
  cropBox.addEventListener('pointerdown', (e) => {
    e.preventDefault();
    const box = img.getBoundingClientRect();
    const start = { x: e.clientX, y: e.clientY, c: { ...(p.crop || { x: 0, y: 0, w: 1, h: 1 }) } };
    const corner = e.target.dataset.corner;
    cropBox.setPointerCapture(e.pointerId);
    const clamp = (v, lo, hi) => Math.min(hi, Math.max(lo, v));
    const move = (ev) => {
      const dx = (ev.clientX - start.x) / box.width, dy = (ev.clientY - start.y) / box.height;
      const c = { ...start.c };
      if (!corner) {
        c.x = clamp(c.x + dx, 0, 1 - c.w);
        c.y = clamp(c.y + dy, 0, 1 - c.h);
      } else {
        const r = normRatio();
        const west = corner.includes('w'), north = corner.includes('n');
        const ax = west ? c.x + c.w : c.x, ay = north ? c.y + c.h : c.y; // fixed opposite corner
        let w = clamp(west ? c.w - dx : c.w + dx, 0.03, west ? ax : 1 - ax);
        let hh = clamp(north ? c.h - dy : c.h + dy, 0.03, north ? ay : 1 - ay);
        if (r) { // keep the shape: follow the larger change, then fit
          if (w / r > hh) hh = w / r; else w = hh * r;
          const maxW = west ? ax : 1 - ax, maxH = north ? ay : 1 - ay;
          if (w > maxW) { w = maxW; hh = w / r; }
          if (hh > maxH) { hh = maxH; w = hh * r; }
        }
        c.w = w; c.h = hh;
        c.x = west ? ax - w : ax;
        c.y = north ? ay - hh : ay;
      }
      p.crop = c;
      drawCrop();
    };
    const up = () => { cropBox.removeEventListener('pointermove', move); cropBox.removeEventListener('pointerup', up); };
    cropBox.addEventListener('pointermove', move);
    cropBox.addEventListener('pointerup', up);
  });

  async function save() {
    if (cropping) setCropping(false);
    const body = { ...p };
    if (!body.crop || (body.crop.w > 0.999 && body.crop.h > 0.999)) delete body.crop;
    const changed = JSON.stringify({ ...blank(), ...body, crop: body.crop || null }) !== JSON.stringify(blank());
    if (!changed) { toast('Nothing changed yet', true); return; }
    const ext = /\.(cr2|cr3|crw|nef|nrw|arw|srf|sr2|orf|rw2|raf|pef|dng)$/i.test(name) ? '.jpg' : name.slice(name.lastIndexOf('.'));
    const copyName = name.slice(0, name.lastIndexOf('.')) + '-edit' + ext;
    const after = `/api/v1/media/${id}/edit/preview?${query(true).toString().replace('size=1024', 'size=512')}`;
    const ok = await modal('Save an edited copy?', h('div', { class: 'stack' },
      h('div', { class: 'before-after' },
        h('figure', {}, h('img', { src: thumbURL(id, 'm'), alt: 'Before' }), h('figcaption', {}, 'Before')),
        h('figure', {}, h('img', { src: after, alt: 'After' }), h('figcaption', {}, 'After'))),
      h('p', {}, `Saves “${copyName}” next to the original (a number is added if that name is taken). The original stays as it is.`),
      h('p', { class: 'muted small' }, 'The copy keeps the date, place, title, tags and albums.')),
    [['Cancel', false], ['Save copy', true, 'primary']]);
    if (!ok) return;
    saveBtn.disabled = true;
    busy.hidden = false;
    busy.textContent = 'Saving…';
    try {
      const r = await api(`/media/${id}/edit`, { method: 'POST', body });
      close();
      undoToast('Saved an edited copy', r.op, () => onSaved?.(null));
      onSaved?.(r.media_id);
    } catch (e) {
      toast(e.message, true);
      saveBtn.disabled = false;
      busy.hidden = true;
      busy.textContent = 'Rendering…';
    }
  }

  // Keys stay in the editor (the viewer behind it must not page or close).
  function onKey(e) {
    if (document.querySelector('dialog[open]')) return;
    e.stopPropagation();
    if (e.key === 'Escape') close();
  }
  function close() {
    document.removeEventListener('keydown', onKey, true);
    root.remove();
  }
  document.addEventListener('keydown', onKey, true);
  document.body.append(root);
  root.focus();
  refresh();
  return { close };
}
