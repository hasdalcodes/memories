import { api } from '../api.js';
import { h, modal, toast } from '../dom.js';
import { moveDialog, renameDialog, deleteDialog, metaDialog, undoToast } from './fileops.js';

// addToAlbumDialog lets the user pick an existing album or create one, then
// adds ids to it. Resolves true if something was added.
export async function addToAlbumDialog(ids) {
  let albums;
  try { albums = await api('/albums'); } catch (e) { toast(e.message, true); return false; }
  const select = h('select', { 'aria-label': 'Album' },
    h('option', { value: '' }, '— New album —'),
    albums.map((a) => h('option', { value: String(a.id) }, `${a.name} (${a.count})`)));
  const name = h('input', { placeholder: 'New album name', 'aria-label': 'New album name' });
  select.addEventListener('change', () => { name.hidden = select.value !== ''; });
  if (albums.length) select.value = String(albums[0].id), name.hidden = true;
  const choice = await modal(`Add ${ids.length} item${ids.length === 1 ? '' : 's'} to album`,
    h('div', { class: 'stack' }, select, name),
    [['Cancel', null], ['Add', () => ({ album: select.value, name: name.value.trim() }), 'primary']]);
  if (!choice) return false;
  try {
    if (choice.album) {
      await api(`/albums/${choice.album}/items`, { method: 'POST', body: { media_ids: ids } });
      toast('Added to album');
    } else {
      if (!choice.name) { toast('Enter an album name', true); return false; }
      await api('/albums', { method: 'POST', body: { name: choice.name, media_ids: ids } });
      toast(`Created album “${choice.name}”`);
    }
    return true;
  } catch (e) {
    toast(e.message, true);
    return false;
  }
}

// tagDialog adds or removes comma-separated tags on ids.
export async function tagDialog(ids, onUndo) {
  const add = h('input', { placeholder: 'e.g. beach, family', list: 'tag-suggestions', 'aria-label': 'Tags to add' });
  const remove = h('input', { placeholder: 'Tags to remove', list: 'tag-suggestions', 'aria-label': 'Tags to remove' });
  const r = await modal(`Tag ${ids.length} item${ids.length === 1 ? '' : 's'}`,
    h('div', { class: 'stack' }, h('label', {}, 'Add', add), h('label', {}, 'Remove', remove)),
    [['Cancel', null], ['Apply', () => ({ add: split(add.value), remove: split(remove.value) }), 'primary']]);
  if (!r || (!r.add.length && !r.remove.length)) return false;
  try {
    const res = await api('/media/tags', { method: 'POST', body: { media_ids: ids, ...r } });
    undoToast('Tags updated', res?.op, onUndo);
    refreshTagSuggestions();
    return true;
  } catch (e) {
    toast(e.message, true);
    return false;
  }
}

const split = (s) => s.split(',').map((x) => x.trim()).filter(Boolean);

// A shared <datalist> so every tag input autocompletes existing tags.
export async function refreshTagSuggestions() {
  let dl = document.getElementById('tag-suggestions');
  if (!dl) { dl = h('datalist', { id: 'tag-suggestions' }); document.body.append(dl); }
  try {
    const tags = await api('/tags');
    dl.replaceChildren(...tags.map((t) => h('option', { value: t.name })));
  } catch { /* not logged in yet */ }
}

// selectionBar shows actions for the current selection; extra = [[label, fn(ids)]].
// onReload runs after a change that moves, renames or removes items.
export function selectionBar(selection, { onChange, onReload, extra = [] } = {}) {
  const count = h('strong');
  const ids = () => [...selection];
  const fileAction = (label, dialog, cls) => h('button', { type: 'button', class: cls, onclick: () => dialog(ids(), onReload) }, label);
  const bar = h('div', { class: 'selection-bar', hidden: true },
    count,
    h('button', { type: 'button', onclick: async () => { if (await addToAlbumDialog(ids())) onChange?.(); } }, 'Add to album'),
    h('button', { type: 'button', onclick: async () => { if (await tagDialog(ids(), onReload)) onChange?.(); } }, 'Tag'),
    fileAction('Edit info…', metaDialog),
    fileAction('Move…', moveDialog),
    fileAction('Rename…', renameDialog),
    fileAction('Delete…', deleteDialog, 'danger'),
    extra.map(([label, fn, cls]) => h('button', { type: 'button', class: cls, onclick: () => fn([...selection]) }, label)),
    h('button', { type: 'button', class: 'link', onclick: () => { selection.clear(); onChange?.(true); } }, 'Clear'),
  );
  return {
    el: bar,
    update() {
      bar.hidden = selection.size === 0;
      count.textContent = `${selection.size} selected`;
    },
  };
}
