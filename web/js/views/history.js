import { api } from '../api.js';
import { h, toast } from '../dom.js';
import { undoOp } from '../components/fileops.js';

const KIND = {
  move: 'Move', rename: 'Rename', delete: 'Delete', restore: 'Restore', edit: 'Edit',
  date: 'Date', location: 'Location', text: 'Title', tags: 'Tags', dedupe: 'Duplicates',
};

// #/history — every change to files and metadata, newest first, with undo.
export async function renderHistory(el) {
  const list = h('ol', { class: 'history' });
  const more = h('button', { type: 'button', hidden: true, onclick: () => load(last) }, 'Show older changes');
  el.append(
    h('h1', {}, 'History'),
    h('p', { class: 'muted' }, 'Changes to your files and their details. Undoing an old change also offers to undo later changes to the same files.'),
    list, more);
  let last = 0;

  async function load(before) {
    let ops;
    try { ops = await api('/history' + (before ? `?before=${before}` : '')); } catch (e) { toast(e.message, true); return; }
    if (!before) list.replaceChildren();
    if (!ops.length && !before) list.append(h('li', { class: 'muted' }, 'No changes yet.'));
    for (const o of ops) list.append(entry(o));
    last = ops.length ? ops[ops.length - 1].id : last;
    more.hidden = ops.length < 50;
  }

  function entry(o) {
    let state;
    if (o.undone_at) state = h('span', { class: 'muted small' }, 'Undone ' + new Date(o.undone_at * 1000).toLocaleString());
    else if (o.lost) state = h('span', { class: 'muted small', title: o.lost }, 'Can no longer be undone: ' + o.lost);
    else state = h('button', { type: 'button', onclick: async () => { if (await undoOp(o.id)) { toast('Undone'); load(0); } } }, 'Undo');
    return h('li', { class: 'history-item' + (o.undoable ? '' : ' done') },
      h('span', { class: 'chip kind' }, KIND[o.kind] || o.kind),
      h('div', { class: 'grow' },
        h('div', {}, o.summary),
        h('div', { class: 'muted small' }, new Date(o.created_at * 1000).toLocaleString())),
      state);
  }

  await load(0);
  return { destroy() {} };
}
