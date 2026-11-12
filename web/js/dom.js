// Tiny DOM builder. Children that are strings become text nodes, so data from
// the server (file names, tags, places) can never be interpreted as HTML.
export function h(tag, attrs = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k === 'dataset') Object.assign(el.dataset, v);
    else if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2), v);
    else if (k === 'style' && typeof v === 'object') Object.assign(el.style, v);
    else el.setAttribute(k, v === true ? '' : v);
  }
  append(el, children);
  return el;
}

function append(el, children) {
  for (const c of children) {
    if (c == null || c === false) continue;
    if (Array.isArray(c)) append(el, c);
    else el.append(c instanceof Node ? c : String(c));
  }
}

// add appends children with h() rules: null/false skipped, arrays flattened.
export function add(el, ...children) { append(el, children); return el; }

// fill replaces el's children with h() rules.
export function fill(el, ...children) { el.replaceChildren(); return add(el, ...children); }

export const thumbURL = (id, size = 's') => `/api/v1/media/${id}/thumb?size=${size}`;

const monthFmt = new Intl.DateTimeFormat(undefined, { year: 'numeric', month: 'long' });
const dayFmt = new Intl.DateTimeFormat(undefined, { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' });
const timeFmt = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });

// Local capture times are wall-clock strings ("2023-05-14T10:22:33"); format
// them as-is (no timezone conversion: they're already local to where taken).
function wall(s) {
  const [d, t = '00:00:00'] = s.split('T');
  const [y, m, day] = d.split('-').map(Number);
  const [hh, mm, ss] = t.split(':').map(Number);
  return new Date(y, m - 1, day, hh, mm, ss);
}

export function fmtDayKey(k) { // 20230514 -> "Sun, 14 May 2023"
  if (!k) return 'Unknown date';
  return dayFmt.format(new Date(Math.floor(k / 10000), Math.floor(k / 100) % 100 - 1, k % 100));
}
export function fmtMonthKey(k) {
  return monthFmt.format(new Date(Math.floor(k / 10000), Math.floor(k / 100) % 100 - 1, 1));
}
export const fmtLocal = (s) => s ? `${dayFmt.format(wall(s))}, ${timeFmt.format(wall(s))}` : 'Unknown date';

export function fmtBytes(n) {
  const u = ['B', 'KB', 'MB', 'GB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(i ? 1 : 0)} ${u[i]}`;
}

// Modal built on <dialog>. Resolves with the value passed to close(), or null.
export function modal(title, body, actions) {
  return new Promise((resolve) => {
    const dlg = h('dialog', { class: 'modal' });
    const close = (v) => { dlg.close(); dlg.remove(); resolve(v); };
    dlg.append(
      h('h2', {}, title),
      body,
      h('div', { class: 'row end' }, actions.map(([label, value, cls]) =>
        h('button', { type: 'button', class: cls, onclick: () => close(typeof value === 'function' ? value() : value) }, label))),
    );
    dlg.addEventListener('cancel', (e) => { e.preventDefault(); close(null); });
    document.body.append(dlg);
    dlg.showModal();
    dlg.querySelector('input, select, button')?.focus();
  });
}

export async function confirmDialog(title, text, okLabel = 'OK', danger = false) {
  return await modal(title, h('p', {}, text), [['Cancel', false], [okLabel, true, danger ? 'danger' : 'primary']]);
}

export async function promptDialog(title, label, value = '') {
  const input = h('input', { value, 'aria-label': label });
  const body = h('label', {}, label, input);
  input.addEventListener('keydown', (e) => { if (e.key === 'Enter') body.closest('dialog').querySelector('.primary').click(); });
  return await modal(title, body, [['Cancel', null], ['OK', () => input.value.trim() || null, 'primary']]);
}

let toastTimer;
// toast shows a short message; action = {label, fn} adds a button (e.g. Undo)
// and keeps the message up longer.
export function toast(msg, isError = false, action = null) {
  let el = document.getElementById('toast');
  if (!el) { el = h('div', { id: 'toast', role: 'status' }); document.body.append(el); }
  el.replaceChildren(msg);
  if (action) {
    el.append(h('button', { type: 'button', class: 'toast-action', onclick: () => { el.className = ''; action.fn(); } }, action.label));
  }
  el.className = (isError ? 'show error' : 'show') + (action ? ' has-action' : '');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.className = ''; }, action ? 8000 : 3500);
}
