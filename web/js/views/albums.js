import { api } from '../api.js';
import { h, thumbURL, toast, promptDialog, confirmDialog } from '../dom.js';
import { mountBrowser } from '../components/browser.js';
import { shareDialog } from '../components/share.js';

const sharedText = (n) => n ? `Shared with ${n} ${n === 1 ? 'person' : 'people'}` : '';

// #/albums -> album cards; #/albums/{id} -> album contents
export async function renderAlbums(el, { parts, navigate }) {
  if (parts[0]) return renderAlbum(el, parts[0], navigate);
  let albums;
  try { albums = await api('/albums'); } catch (e) { toast(e.message, true); return; }
  el.append(h('div', { class: 'row' },
    h('h1', {}, 'Albums'),
    h('span', { class: 'spacer' }),
    h('button', { type: 'button', class: 'primary', onclick: async () => {
      const name = await promptDialog('New album', 'Name');
      if (!name) return;
      try {
        const a = await api('/albums', { method: 'POST', body: { name } });
        navigate(`#/albums/${a.id}`);
      } catch (e) { toast(e.message, true); }
    } }, 'New album')));
  if (!albums.length) {
    el.append(h('p', { class: 'muted' }, 'No albums yet. Select photos in the gallery and choose “Add to album”.'));
    return;
  }
  el.append(h('div', { class: 'cards' }, albums.map((a) =>
    h('a', { class: 'card-link', href: `#/albums/${a.id}` },
      a.cover_id ? h('img', { src: thumbURL(a.cover_id), alt: '', loading: 'lazy' }) : h('div', { class: 'card-empty' }),
      h('div', { class: 'card-title' }, a.name),
      h('div', { class: 'muted small' }, `${a.count.toLocaleString()} item${a.count === 1 ? '' : 's'}`),
      a.shared_with ? h('div', { class: 'muted small' }, sharedText(a.shared_with)) : null))));
}

async function renderAlbum(el, id, navigate) {
  let album;
  try { album = (await api('/albums')).find((a) => String(a.id) === id); } catch (e) { toast(e.message, true); return; }
  if (!album) { el.append(h('p', {}, 'Album not found. ', h('a', { href: '#/albums' }, 'All albums'))); return; }

  const title = h('h1', {}, album.name);
  const shareNote = h('span', { class: 'muted small' }, sharedText(album.shared_with));
  const box = h('section', { class: 'browser' });
  el.append(
    h('nav', { class: 'crumbs' }, h('a', { href: '#/albums' }, 'Albums'), ' / ', album.name),
    h('div', { class: 'row wrap' }, title, shareNote, h('span', { class: 'spacer' }),
      h('button', { type: 'button', onclick: async () => {
        const n = await shareDialog('album', album.id, album.name);
        if (n != null) shareNote.textContent = sharedText(n);
      } }, 'Share…'),
      h('button', { type: 'button', onclick: async () => {
        const name = await promptDialog('Rename album', 'Name', album.name);
        if (!name) return;
        try {
          await api(`/albums/${id}`, { method: 'PATCH', body: { name } });
          album.name = name;
          title.textContent = name;
        } catch (e) { toast(e.message, true); }
      } }, 'Rename'),
      h('button', { type: 'button', class: 'danger', onclick: async () => {
        if (!await confirmDialog('Delete album?', `“${album.name}” will be deleted. The photos stay in your library.`, 'Delete album', true)) return;
        try {
          await api(`/albums/${id}`, { method: 'DELETE' });
          navigate('#/albums');
        } catch (e) { toast(e.message, true); }
      } }, 'Delete album')),
    box,
  );
  return mountBrowser(box, {
    base: new URLSearchParams({ album: id }),
    empty: 'This album is empty. Select photos in the gallery and choose “Add to album”.',
    actions: [
      ['Set as cover', async (ids, reload) => {
        if (ids.length !== 1) { toast('Select exactly one item for the cover', true); return; }
        try { await api(`/albums/${id}`, { method: 'PATCH', body: { cover_id: ids[0] } }); toast('Cover updated'); } catch (e) { toast(e.message, true); }
      }],
      ['Remove from album', async (ids, reload) => {
        try {
          await api(`/albums/${id}/items/remove`, { method: 'POST', body: { media_ids: ids } });
          toast(`Removed ${ids.length} from album`);
          reload();
        } catch (e) { toast(e.message, true); }
      }, 'danger'],
    ],
  });
}
