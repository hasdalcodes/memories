import { api } from '../api.js';
import { h, fill, toast, thumbURL, fmtBytes, confirmDialog, modal } from '../dom.js';
import { undoToast } from '../components/fileops.js';

// #/trash — deleted files, kept inside each library folder until emptied.
export async function renderTrash(el) {
  const head = h('div', { class: 'row wrap trash-head' });
  const box = h('div');
  el.append(h('h1', {}, 'Trash'), head, box);
  const selected = new Set();
  let items = [];
  let bytes = 0;

  async function load() {
    let r;
    try { r = await api('/trash'); } catch (e) { toast(e.message, true); return; }
    ({ items, bytes } = r);
    for (const id of [...selected]) if (!items.some((t) => t.id === id)) selected.delete(id);
    render();
  }

  function render() {
    fill(head,
      h('span', { class: 'muted' }, items.length
        ? `${items.length.toLocaleString()} item${items.length === 1 ? '' : 's'} · ${fmtBytes(bytes)}`
        : 'The trash is empty.'),
      h('span', { class: 'spacer' }),
      items.length ? [
        h('button', { type: 'button', disabled: !selected.size || undefined, onclick: () => restore([...selected]) }, `Restore selected${selected.size ? ` (${selected.size})` : ''}`),
        h('button', { type: 'button', onclick: () => restore(null) }, 'Restore all'),
        h('button', { type: 'button', class: 'danger', disabled: !selected.size || undefined, onclick: () => purge([...selected]) }, 'Delete selected forever'),
        h('button', { type: 'button', class: 'danger', onclick: () => purge(null) }, 'Empty trash'),
      ] : null);
    fill(box, items.length ? h('div', { class: 'table-wrap' }, h('table', { class: 'trash' },
      h('thead', {}, h('tr', {},
        h('th', {}, h('input', { type: 'checkbox', 'aria-label': 'Select all', checked: selected.size === items.length || undefined,
          onchange: (e) => { selected.clear(); if (e.target.checked) for (const t of items) selected.add(t.id); render(); } })),
        h('th', {}), h('th', {}, 'Name'), h('th', {}, 'Was in'), h('th', {}, 'Size'), h('th', {}, 'Deleted'))),
      h('tbody', {}, items.map((t) => h('tr', {},
        h('td', {}, h('input', { type: 'checkbox', 'aria-label': `Select ${t.name}`, checked: selected.has(t.id) || undefined,
          onchange: (e) => { if (e.target.checked) selected.add(t.id); else selected.delete(t.id); render(); } })),
        h('td', {}, h('img', { class: 'trash-thumb', src: thumbURL(t.id), alt: '', loading: 'lazy' })),
        h('td', { class: 'break' }, t.name),
        h('td', { class: 'break muted' }, t.from.slice(0, t.from.length - t.name.length).replace(/\/\s*$/, '')),
        h('td', { class: 'nowrap' }, fmtBytes(t.size)),
        h('td', { class: 'nowrap' }, new Date(t.trashed_at * 1000).toLocaleString())))))) : null);
  }

  async function restore(ids) {
    let r;
    try { r = await api('/trash/restore', { method: 'POST', body: ids ? { ids } : undefined }); } catch (e) { toast(e.message, true); return; }
    if (r.problems.length) await modal('Some items could not be restored', h('ul', {}, r.problems.slice(0, 20).map((p) => h('li', {}, p))), [['OK', true, 'primary']]);
    selected.clear();
    undoToast('Restored', r.op, load);
    load();
  }

  async function purge(ids) {
    const n = ids ? ids.length : items.length;
    const size = fmtBytes((ids ? items.filter((t) => ids.includes(t.id)) : items).reduce((s, t) => s + t.size, 0));
    if (!await confirmDialog(ids ? 'Delete forever?' : 'Empty the trash?',
      `${n.toLocaleString()} file${n === 1 ? '' : 's'} (${size}) will be deleted from disk for good. Changes in the history that need them can no longer be undone.`,
      'Delete forever', true)) return;
    try {
      const r = await api('/trash/empty', { method: 'POST', body: ids ? { ids } : undefined });
      toast(`Deleted ${r.deleted.toLocaleString()} file${r.deleted === 1 ? '' : 's'} (${fmtBytes(r.bytes)})`);
    } catch (e) { toast(e.message, true); }
    selected.clear();
    load();
  }

  await load();
  return { destroy() {} };
}
