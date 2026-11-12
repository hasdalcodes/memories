import { api } from '../api.js';
import { h, add, thumbURL, toast } from '../dom.js';
import { mountBrowser } from '../components/browser.js';

const enc = (p) => p.split('/').map(encodeURIComponent).join('/');

// #/folders              -> library roots
// #/folders/{root}/{path} -> subfolders + the media directly inside that folder
export async function renderFolders(el, { parts }) {
  const [rootID, ...rest] = parts;
  if (!rootID) return renderRoots(el);
  const path = rest.map(decodeURIComponent).join('/');

  let roots, data;
  try {
    [roots, data] = await Promise.all([api('/roots'), api(`/folders?root=${encodeURIComponent(rootID)}&path=${encodeURIComponent(path)}`)]);
  } catch (e) {
    el.append(h('p', { class: 'error' }, e.message));
    return;
  }
  const root = roots.find((r) => String(r.id) === rootID);

  // Breadcrumbs: Folders / Root / a / b
  const crumbs = [h('a', { href: '#/folders' }, 'Folders'), ' / ', h('a', { href: `#/folders/${rootID}` }, root?.name || 'Library')];
  let acc = '';
  for (const seg of path ? path.split('/') : []) {
    acc = acc ? `${acc}/${seg}` : seg;
    crumbs.push(' / ', h('a', { href: `#/folders/${rootID}/${enc(acc)}` }, seg));
  }

  const box = h('section', { class: 'browser' });
  add(el,
    h('nav', { class: 'crumbs', 'aria-label': 'Folder path' }, crumbs),
    data.folders.length ? h('div', { class: 'cards' }, data.folders.map((f) =>
      h('a', { class: 'card-link', href: `#/folders/${rootID}/${enc(f.path)}` },
        h('img', { src: thumbURL(f.cover_id), alt: '', loading: 'lazy' }),
        h('div', { class: 'card-title' }, f.name),
        h('div', { class: 'muted small' }, `${f.count.toLocaleString()} item${f.count === 1 ? '' : 's'}`)))) : null,
    box,
  );
  const base = new URLSearchParams({ root: rootID, recursive: '0' });
  if (path) base.set('folder', path);
  return mountBrowser(box, { base, empty: data.folders.length ? 'No files directly in this folder.' : 'This folder is empty.' });
}

async function renderRoots(el) {
  let roots;
  try { roots = await api('/roots'); } catch (e) { toast(e.message, true); return; }
  el.append(h('h1', {}, 'Folders'));
  if (!roots.length) {
    el.append(h('p', { class: 'muted' }, 'No library folders yet. ', h('a', { href: '#/settings' }, 'Add one in Settings'), '.'));
    return;
  }
  el.append(h('div', { class: 'cards' }, roots.map((r) =>
    h('a', { class: 'card-link', href: `#/folders/${r.id}` },
      h('div', { class: 'card-title' }, r.name),
      h('div', { class: 'muted small break' }, r.path),
      h('div', { class: 'muted small' }, `${r.items.toLocaleString()} items`, r.owner_email ? ` · ${r.owner_email}` : '')))));
}
