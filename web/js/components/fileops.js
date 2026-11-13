import { api } from '../api.js';
import { h, fill, toast, modal, fmtLocal } from '../dom.js';

// Dialogs for file operations. Each one previews the change (nothing
// happens on disk) and only applies it on Confirm; the result toast offers
// Undo through the history.

const PREVIEW_ROWS = 50;
const plural = (n, one, many = one + 's') => `${n.toLocaleString()} ${n === 1 ? one : many}`;

// sheet is a dialog whose content and buttons the caller drives.
function sheet(title, cls = '') {
  const dlg = h('dialog', { class: 'modal wide ' + cls });
  const body = h('div', { class: 'stack' });
  const buttons = h('div', { class: 'row end' });
  dlg.append(h('h2', {}, title), body, buttons);
  let resolve;
  const done = new Promise((r) => { resolve = r; });
  const close = (v) => { if (dlg.open) dlg.close(); dlg.remove(); resolve(v); };
  dlg.addEventListener('cancel', (e) => { e.preventDefault(); close(null); });
  document.body.append(dlg);
  dlg.showModal();
  return {
    body, done, close,
    button(label, onclick, cls = '') {
      const b = h('button', { type: 'button', class: cls, onclick }, label);
      buttons.append(b);
      return b;
    },
  };
}

// undoOp reverts a change. When later changes touch the same files it asks
// to undo those too. Resolves true when something was undone.
export async function undoOp(op) {
  let r;
  try {
    r = await api(`/history/${op}/undo`, { method: 'POST', body: {} });
  } catch (e) {
    if (e.status !== 409 || !e.data?.later?.length) { toast(e.message, true); return false; }
    const later = e.data.later;
    const ok = await modal('Undo later changes too?',
      h('div', { class: 'stack' },
        h('p', {}, `${plural(later.length, 'later change')} touched the same files. They have to be undone first, newest first:`),
        h('ul', { class: 'later-list' }, later.map((o) => h('li', {}, o.summary, h('span', { class: 'muted small' }, ' · ' + new Date(o.created_at * 1000).toLocaleString()))))),
      [['Cancel', false], [`Undo all ${later.length + 1}`, true, 'primary']]);
    if (!ok) return false;
    try { r = await api(`/history/${op}/undo`, { method: 'POST', body: { with_later: true } }); } catch (e2) { toast(e2.message, true); return false; }
  }
  if (r.problems?.length) {
    await modal('Some items could not be put back', h('ul', {}, r.problems.slice(0, 20).map((p) => h('li', {}, p))), [['OK', true, 'primary']]);
  }
  return true;
}

// undoToast reports a change with an Undo button; after() runs once undone.
export function undoToast(msg, op, after) {
  if (!op) { toast(msg); return; }
  toast(msg, false, { label: 'Undo', fn: async () => { if (await undoOp(op)) { toast('Undone'); after?.(); } } });
}

// planTable renders a preview: from → to, problems, optional name inputs.
function planTable(plan, { names, editable = false, toLabel = 'New place', onEdit } = {}) {
  const rows = plan.items.slice(0, PREVIEW_ROWS).map((it) => {
    let to;
    const unchanged = it.problem === 'no change';
    if (it.problem && !(editable && unchanged)) to = h('span', { class: 'warn' }, 'Skipped: ' + it.problem);
    else if (editable || it.renamed) {
      const input = h('input', { value: names?.[it.id] ?? it.name, 'aria-label': `New name for ${it.from}` });
      input.addEventListener('input', () => { names[it.id] = input.value; onEdit?.(); });
      const where = it.to || it.from;
      const dir = where.slice(0, where.length - it.name.length);
      to = h('span', { class: 'row' }, h('span', { class: 'muted nowrap' }, dir), input,
        it.renamed ? h('span', { class: 'warn small nowrap', title: 'That name was taken' }, 'name taken') : null);
    } else to = it.to;
    return h('tr', { class: it.problem && !unchanged ? 'skipped' : '' }, h('td', { class: 'break' }, it.from), h('td', {}, '→'), h('td', { class: 'break' }, to));
  });
  return h('div', { class: 'stack' },
    h('div', { class: 'table-wrap plan' }, h('table', {},
      h('thead', {}, h('tr', {}, h('th', {}, 'Now'), h('th', {}), h('th', {}, toLabel))),
      h('tbody', {}, rows))),
    plan.items.length > PREVIEW_ROWS ? h('p', { class: 'muted small' }, `…and ${plural(plan.items.length - PREVIEW_ROWS, 'more item')}.`) : null,
    h('p', { class: 'small' }, `${plural(plan.ready, 'item')} will change` +
      (plan.items.length > plan.ready ? `, ${plural(plan.items.length - plan.ready, 'item')} skipped.` : '.')));
}

// previewer runs fetchPlan() (debounced) and shows the result in box;
// confirm is enabled while something would change.
function previewer(box, confirm, fetchPlan, render) {
  let timer, seq = 0, last = null;
  async function run() {
    const my = ++seq;
    confirm.disabled = true;
    try {
      const plan = await fetchPlan();
      if (my !== seq) return;
      last = plan;
      fill(box, render(plan));
      confirm.disabled = !(plan.ready ?? plan.items.length);
    } catch (e) {
      if (my === seq) fill(box, h('p', { class: 'error' }, e.message));
    }
  }
  return {
    now: run,
    soon() { clearTimeout(timer); confirm.disabled = true; timer = setTimeout(run, 300); },
    get plan() { return last; },
  };
}

// moveDialog moves ids into a folder of one of the user's library folders.
export async function moveDialog(ids, onDone) {
  let roots;
  try { roots = await api('/roots'); } catch (e) { toast(e.message, true); return; }
  const s = sheet(`Move ${plural(ids.length, 'item')}`);
  const root = h('select', { 'aria-label': 'Library folder' }, roots.map((r) =>
    h('option', { value: String(r.id), disabled: !r.writable || undefined }, r.name + (r.writable ? '' : ' (read-only)'))));
  const firstWritable = roots.find((r) => r.writable);
  if (firstWritable) root.value = String(firstWritable.id);
  const folder = h('input', { placeholder: 'e.g. 2024/Holidays (new folders are created)', list: 'move-folders', 'aria-label': 'Folder' });
  const list = h('datalist', { id: 'move-folders' });
  const box = h('div');
  const names = {};
  const loadFolders = async () => {
    try { const r = await api(`/roots/${root.value}/folders`); list.replaceChildren(...r.folders.map((f) => h('option', { value: f }))); } catch {}
  };
  s.body.append(h('div', { class: 'row wrap' }, h('label', {}, 'Library folder', root), h('label', { class: 'grow' }, 'Folder inside it', folder)), list, box);
  s.button('Cancel', () => s.close(null));
  const confirm = s.button('Move', async () => {
    confirm.disabled = true;
    try {
      const r = await api('/files/move', { method: 'POST', body: body() });
      s.close(r);
    } catch (e) { toast(e.message, true); confirm.disabled = false; }
  }, 'primary');
  const body = () => ({ ids, root_id: Number(root.value), folder: folder.value.trim(), names });
  const pv = previewer(box, confirm, () => api('/files/move/preview', { method: 'POST', body: body() }), (p) => planTable(p, { names, onEdit: () => { confirm.disabled = false; } }));
  root.addEventListener('change', () => { loadFolders(); pv.soon(); });
  folder.addEventListener('input', pv.soon);
  if (!firstWritable) fill(box, h('p', { class: 'warn' }, 'None of your library folders can be written to.'));
  else { loadFolders(); pv.now(); }
  folder.focus();
  const r = await s.done;
  if (r) { undoToast(`Moved ${plural(r.ready, 'item')}`, r.op, onDone); onDone?.(); }
}

// renameDialog renames ids with a pattern (each name can be changed).
export async function renameDialog(ids, onDone) {
  const s = sheet(`Rename ${plural(ids.length, 'item')}`);
  const pattern = h('input', { value: ids.length === 1 ? '{name}' : '{date}_{n}', 'aria-label': 'Name pattern' });
  const box = h('div');
  const names = {};
  s.body.append(
    h('label', {}, 'Pattern', pattern),
    h('p', { class: 'muted small' }, 'Tokens: {name} the current name, {date} 2024-05-03, {time} 14-05-09, {n} 001, 002… (in date order). The extension stays.'),
    box);
  s.button('Cancel', () => s.close(null));
  const confirm = s.button('Rename', async () => {
    confirm.disabled = true;
    try { s.close(await api('/files/rename', { method: 'POST', body: body() })); } catch (e) { toast(e.message, true); confirm.disabled = false; }
  }, 'primary');
  const body = () => ({ ids, pattern: pattern.value, names });
  const pv = previewer(box, confirm, () => api('/files/rename/preview', { method: 'POST', body: body() }),
    (p) => planTable(p, { names, editable: true, toLabel: 'New name', onEdit: () => { confirm.disabled = false; } }));
  pattern.addEventListener('input', () => { for (const k of Object.keys(names)) delete names[k]; pv.soon(); });
  pv.now();
  pattern.select();
  const r = await s.done;
  if (r) { undoToast(`Renamed ${plural(r.ready, 'item')}`, r.op, onDone); onDone?.(); }
}

// deleteDialog moves ids to the trash.
export async function deleteDialog(ids, onDone) {
  const s = sheet(`Delete ${plural(ids.length, 'item')}?`);
  const box = h('div');
  s.body.append(h('p', {}, 'The files move to the trash of their library folder. You can restore them from the Trash page until you empty it.'), box);
  s.button('Cancel', () => s.close(null));
  const confirm = s.button('Move to trash', async () => {
    confirm.disabled = true;
    try { s.close(await api('/files/delete', { method: 'POST', body: { ids } })); } catch (e) { toast(e.message, true); confirm.disabled = false; }
  }, 'danger');
  const pv = previewer(box, confirm, () => api('/files/delete/preview', { method: 'POST', body: { ids } }), (p) => planTable(p, { toLabel: 'Goes to' }));
  pv.now();
  const r = await s.done;
  if (r) { undoToast(`Moved ${plural(r.ready, 'item')} to the trash`, r.op, onDone); onDone?.(); }
}

// metaDialog changes the date (set or shift) or title/description of ids.
// opts.tab = 'date' | 'text'; opts.current = item detail for prefilling one item.
export async function metaDialog(ids, onDone, opts = {}) {
  const s = sheet(ids.length === 1 ? 'Edit info' : `Edit info of ${plural(ids.length, 'item')}`);
  let tab = opts.tab || 'date';
  const cur = opts.current;
  // Date
  const mode = h('select', { 'aria-label': 'Date change' }, h('option', { value: 'set' }, 'Set the date and time to'), h('option', { value: 'shift' }, 'Shift by'));
  const when = h('input', { type: 'datetime-local', step: '1', value: cur?.item?.taken_local || '', 'aria-label': 'New date and time' });
  const tz = h('input', { placeholder: ids.length === 1 && cur?.item?.tz ? cur.item.tz : 'each item\'s own', 'aria-label': 'Time zone', list: 'tz-list' });
  const sign = h('select', { 'aria-label': 'Direction' }, h('option', { value: '1' }, 'later +'), h('option', { value: '-1' }, 'earlier −'));
  const num = (label) => h('input', { type: 'number', min: '0', value: '0', class: 'num', 'aria-label': label });
  const days = num('Days'), hours = num('Hours'), mins = num('Minutes');
  const setRow = h('div', { class: 'row wrap' }, when, h('label', { class: 'inline' }, 'Time zone', tz));
  const shiftRow = h('div', { class: 'row wrap', hidden: true }, sign, days, 'd', hours, 'h', mins, 'min');
  if (ids.length > 1) mode.value = 'shift', setRow.hidden = true, shiftRow.hidden = false;
  const tzList = h('datalist', { id: 'tz-list' }, (Intl.supportedValuesOf?.('timeZone') || []).map((z) => h('option', { value: z })));
  const datePane = h('div', { class: 'stack' }, mode, setRow, shiftRow, tzList,
    h('p', { class: 'muted small' }, 'Times are the clock where the photo was taken.'));
  // Text
  const title = h('input', { value: cur?.title || '', maxlength: '2000', 'aria-label': 'Title' });
  const desc = h('textarea', { rows: '3', maxlength: '2000', 'aria-label': 'Description' }, cur?.description || '');
  const useTitle = h('input', { type: 'checkbox', checked: true, 'aria-label': 'Change the title' });
  const useDesc = h('input', { type: 'checkbox', checked: true, 'aria-label': 'Change the description' });
  const textPane = h('div', { class: 'stack' },
    h('label', {}, h('span', { class: 'row' }, useTitle, 'Title'), title),
    h('label', {}, h('span', { class: 'row' }, useDesc, 'Description'), desc),
    ids.length > 1 ? h('p', { class: 'muted small' }, 'Unticked fields are left as they are. An empty field clears it.') : null);
  const tabs = h('div', { class: 'row tabs', role: 'tablist' },
    ['date', 'text'].map((t) => h('button', { type: 'button', class: 'tab', role: 'tab', 'aria-selected': String(t === tab), dataset: { tab: t },
      onclick: () => { tab = t; show(); pv.now(); } }, t === 'date' ? 'Date' : 'Title & description')));
  const box = h('div');
  s.body.append(tabs, datePane, textPane, box);
  const show = () => {
    datePane.hidden = tab !== 'date';
    textPane.hidden = tab !== 'text';
    for (const b of tabs.children) b.setAttribute('aria-selected', String(b.dataset.tab === tab));
  };
  const body = () => {
    if (tab === 'date') {
      if (mode.value === 'set') {
        const v = when.value.length === 16 ? when.value + ':00' : when.value;
        return { ids, set_date: v, ...(tz.value.trim() ? { tz: tz.value.trim() } : {}) };
      }
      const secs = Number(sign.value) * ((Number(days.value) || 0) * 86400 + (Number(hours.value) || 0) * 3600 + (Number(mins.value) || 0) * 60);
      return { ids, shift_seconds: secs };
    }
    const b = { ids };
    if (useTitle.checked) b.title = title.value;
    if (useDesc.checked) b.description = desc.value;
    return b;
  };
  s.button('Cancel', () => s.close(null));
  const confirm = s.button('Save', async () => {
    confirm.disabled = true;
    try { s.close(await api('/media/metadata', { method: 'POST', body: body() })); } catch (e) { toast(e.message, true); confirm.disabled = false; }
  }, 'primary');
  const render = (p) => h('div', { class: 'stack' },
    h('div', { class: 'table-wrap plan' }, h('table', {},
      h('thead', {}, h('tr', {}, h('th', {}, 'File'), h('th', {}, 'Now'), h('th', {}, 'After'))),
      h('tbody', {}, p.items.slice(0, PREVIEW_ROWS).map((it) => h('tr', {},
        h('td', { class: 'break' }, it.name, it.note ? h('div', { class: 'warn small' }, it.note) : null),
        h('td', {}, fmtMeta(it.old)), h('td', { class: it.old === it.new ? 'muted' : '' }, fmtMeta(it.new))))))),
    p.items.length > PREVIEW_ROWS ? h('p', { class: 'muted small' }, `…and ${plural(p.items.length - PREVIEW_ROWS, 'more item')}.`) : null);
  const pv = previewer(box, confirm, async () => {
    const b = body();
    if (tab === 'date' && b.set_date === '') throw new Error('Pick a date and time.');
    if (tab === 'date' && b.shift_seconds === 0) throw new Error('Enter how much to shift by.');
    if (tab === 'text' && b.title === undefined && b.description === undefined) throw new Error('Tick at least one field.');
    const r = await api('/media/metadata/preview', { method: 'POST', body: b });
    return { ...r, ready: r.items.length };
  }, render);
  mode.addEventListener('change', () => { setRow.hidden = mode.value !== 'set'; shiftRow.hidden = mode.value !== 'shift'; pv.soon(); });
  for (const el of [when, tz, sign, days, hours, mins, title, desc, useTitle, useDesc]) el.addEventListener('input', pv.soon);
  show();
  pv.now();
  const r = await s.done;
  if (r) { undoToast(tab === 'date' ? 'Date changed' : 'Info saved', r.op, onDone); onDone?.(); }
}

// "2023-05-03T10:00:00 Europe/Paris" -> readable; texts pass through.
function fmtMeta(v) {
  const m = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d) (.+)$/.exec(v || '');
  return m ? `${fmtLocal(m[1])} (${m[2]})` : v;
}
