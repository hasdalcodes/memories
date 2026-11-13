import { api } from '../api.js';
import { h, fill, thumbURL, fmtLocal, fmtBytes, toast } from '../dom.js';
import { addToAlbumDialog } from './actions.js';
import { metaDialog, moveDialog, renameDialog, deleteDialog } from './fileops.js';
import { openEditor } from './editor.js';

const SOURCES = { exif: 'from camera metadata', filename: 'guessed from the file name', mtime: 'guessed from the file date' };
const GPS_SOURCES = { exif: 'from camera GPS', interpolated: 'estimated from nearby photos', manual: 'placed by hand' };

// openViewer shows ids[index] full-screen with prev/next navigation.
// onClose(index) receives the index the user ended on.
export function openViewer(ids, index, { onClose, onChanged } = {}) {
  ids = [...ids];
  let i = index;
  let changed = false; // files moved, deleted or added: the grid reloads on close
  let current = null; // detail of the shown item
  let infoOpen = localStorage.getItem('viewer.info') === '1';
  let token = 0; // discards responses for items the user already navigated past

  const stage = h('div', { class: 'viewer-stage' });
  const info = h('aside', { class: 'viewer-info', hidden: !infoOpen });
  info.addEventListener('refresh', (e) => renderInfo(e.detail)); // after a location change
  const counter = h('span', { class: 'muted' });
  const download = h('a', { class: 'button-link', title: 'Download the original file', download: '' }, 'Download');
  const editBtn = h('button', { type: 'button', hidden: true, onclick: () => current && openEditor(current, { onSaved: added }) }, 'Edit');
  const deleteBtn = h('button', { type: 'button', hidden: true, onclick: () => current && deleteDialog([current.item.id], removed) }, 'Delete');
  const prev = h('button', { type: 'button', class: 'nav prev', 'aria-label': 'Previous', onclick: () => go(-1) }, '‹');
  const next = h('button', { type: 'button', class: 'nav next', 'aria-label': 'Next', onclick: () => go(1) }, '›');
  const root = h('div', { class: 'viewer', role: 'dialog', 'aria-modal': 'true', tabindex: '-1' },
    h('div', { class: 'viewer-bar' },
      counter,
      h('span', { class: 'spacer' }),
      editBtn, deleteBtn, download,
      h('button', { type: 'button', onclick: toggleInfo, title: 'Info (i)' }, 'Info'),
      h('button', { type: 'button', onclick: close, title: 'Close (Esc)' }, 'Close'),
    ),
    h('div', { class: 'viewer-body' }, prev, stage, next, info),
  );

  function toggleInfo() {
    infoOpen = !infoOpen;
    info.hidden = !infoOpen;
    try { localStorage.setItem('viewer.info', infoOpen ? '1' : '0'); } catch {}
  }

  function go(d) {
    const n = i + d;
    if (n < 0 || n >= ids.length) return;
    i = n;
    show();
  }

  // close(true) skips onClose — used when the whole view is being torn down.
  function close(silent) {
    if (!root.isConnected) return;
    document.removeEventListener('keydown', onKey);
    stage.querySelector('video')?.pause();
    root.remove();
    document.body.classList.remove('no-scroll');
    if (silent !== true) onClose?.(i);
    if (changed) onChanged?.();
  }

  // After a delete: drop the item and show its neighbour.
  function removed() {
    changed = true;
    const gone = current?.item.id;
    const at = ids.indexOf(gone);
    if (at < 0) return show();
    ids.splice(at, 1);
    if (!ids.length) return close();
    i = Math.min(at, ids.length - 1);
    show();
  }

  // After an edited copy was saved: show it next to the original.
  function added(newId) {
    changed = true;
    if (newId == null) { // the copy was undone
      show();
      return;
    }
    ids.splice(i + 1, 0, newId);
    i++;
    show();
  }

  async function refreshInfo() {
    changed = true;
    const id = ids[i];
    try { const d = await api(`/media/${id}`); if (ids[i] === id) { current = d; renderInfo(d); } } catch (e) { toast(e.message, true); }
  }

  function onKey(e) {
    if (e.target.matches('input, select, textarea')) {
      if (e.key === 'Escape') root.focus(); // leave the field; a second Esc closes
      return;
    }
    if (e.key === 'Escape') close();
    else if (e.key === 'ArrowLeft') go(-1);
    else if (e.key === 'ArrowRight') go(1);
    else if (e.key === 'i') toggleInfo();
  }

  async function show() {
    const my = ++token;
    const id = ids[i];
    counter.textContent = `${i + 1} / ${ids.length}`;
    download.href = `/api/v1/media/${id}/original?download=1`;
    prev.disabled = i === 0;
    next.disabled = i === ids.length - 1;
    stage.querySelector('video')?.pause();
    // Show the medium thumbnail instantly; details/original follow.
    stage.replaceChildren(h('img', { src: thumbURL(id, 'm'), alt: '' }));
    for (const n of [ids[i - 1], ids[i + 1]]) if (n) new Image().src = thumbURL(n, 'm'); // preload neighbors

    let d;
    try { d = await api(`/media/${id}`); } catch (e) { if (my === token) toast(e.message, true); return; }
    if (my !== token) return;
    current = d;
    renderInfo(d);
    const own = d.owned !== false;
    editBtn.hidden = !own || !d.editable;
    deleteBtn.hidden = !own;
    for (const b of [editBtn, deleteBtn]) {
      b.disabled = !!d.read_only;
      b.title = d.read_only ? `Read-only: ${d.read_only}` : '';
    }
    if (d.item.kind === 'video') playVideo(d, my);
    else if (d.browser_viewable) {
      stage.append(h('button', { type: 'button', class: 'original-btn', onclick: (e) => {
        e.target.remove();
        const img = h('img', { src: `/api/v1/media/${id}/original`, alt: '' });
        img.onload = () => { if (my === token) stage.replaceChildren(img); };
      } }, 'Full resolution'));
    }
  }

  async function playVideo(d, my) {
    const id = d.item.id;
    let play;
    try { play = await api(`/media/${id}/play`); } catch (e) { toast(e.message, true); return; }
    if (my !== token) return;
    const video = (src) => {
      const v = h('video', { src, controls: true, autoplay: true, playsinline: true, poster: thumbURL(id, 'm') });
      stage.replaceChildren(v);
      return v;
    };
    const transcode = async () => {
      if (play.transcode_ready) { video(play.transcoded_url); return; }
      const status = h('div', { class: 'viewer-status' }, 'Converting this video so your browser can play it…');
      stage.append(status);
      try {
        const r = await api(`/media/${id}/transcode`, { method: 'POST' });
        if (!r.ready) {
          for (;;) {
            await new Promise((res) => setTimeout(res, 1500));
            if (my !== token) return;
            const j = await api(`/jobs/${r.job_id}`);
            if (j.status === 'done') break;
            if (j.status === 'failed') throw new Error('Conversion failed: ' + (j.error || 'unknown error'));
          }
        }
        if (my === token) video(play.transcoded_url);
      } catch (e) {
        if (my === token) status.textContent = e.message;
      }
    };
    if (play.mode === 'transcode') return transcode();
    const v = video(play.original_url);
    if (play.mode === 'try') {
      // e.g. HEVC: plays in some browsers only. Fall back if this one can't decode it.
      v.addEventListener('error', () => { if (my === token) transcode(); }, { once: true });
    }
  }

  function row(label, ...value) {
    return h('div', { class: 'info-row' }, h('div', { class: 'label' }, label), h('div', {}, ...value));
  }

  function renderInfo(d) {
    const m = d.item;
    const place = [m.city, m.country].filter(Boolean).join(', ');
    if (d.owned === false) { // shared by someone else: view only
      fill(info,
        row('Shared by', d.owner_email),
        d.title || d.description ? row('Title', d.title ? h('div', { class: 'item-title' }, d.title) : null,
          d.description ? h('div', { class: 'pre-wrap' }, d.description) : null) : null,
        row('Taken', fmtLocal(m.taken_local),
          h('div', { class: 'muted small' }, [m.tz && `Time zone ${m.tz}`, SOURCES[m.date_source]].filter(Boolean).join(' · '))),
        row('Place', place || (m.lat != null ? '' : 'No location'),
          m.district ? h('div', {}, m.district) : null,
          m.lat != null ? h('div', { class: 'muted small' }, `${m.lat.toFixed(5)}, ${m.lon.toFixed(5)}`) : null),
        m.camera ? row('Camera', m.camera) : null,
        row('File', h('div', { class: 'break' }, m.path),
          h('div', { class: 'muted small' }, [m.width && `${m.width} × ${m.height}`, fmtBytes(d.size),
            m.duration && `${Math.round(m.duration)} s`].filter(Boolean).join(' · '))));
      return;
    }
    const id = m.id;
    const ro = d.read_only;
    const action = (label, fn) => h('button', { type: 'button', class: 'link small', disabled: !!ro || undefined,
      title: ro ? `Read-only: ${ro}` : undefined, onclick: fn }, label);
    fill(info,
      row('Title', d.title ? h('div', { class: 'item-title' }, d.title) : h('div', { class: 'muted' }, 'No title'),
        d.description ? h('div', { class: 'pre-wrap' }, d.description) : null,
        h('button', { type: 'button', class: 'link small', onclick: () => metaDialog([id], refreshInfo, { tab: 'text', current: d }) },
          d.title || d.description ? 'Edit…' : 'Add a title or description…')),
      row('Taken', fmtLocal(m.taken_local),
        h('div', { class: 'muted small' }, [m.tz && `Time zone ${m.tz}`, d.date_edited ? 'set by hand' : SOURCES[m.date_source]].filter(Boolean).join(' · ')),
        m.date_uncertain && !d.date_edited ? h('div', { class: 'warn small' }, 'This date is a guess.') : null,
        h('button', { type: 'button', class: 'link small', onclick: () => metaDialog([id], refreshInfo, { tab: 'date', current: d }) }, 'Change…')),
      row('Place', place || (m.lat != null ? '' : 'No location'),
        m.district ? h('div', {}, m.district) : null,
        m.lat != null ? h('div', { class: 'muted small' }, `${m.lat.toFixed(5)}, ${m.lon.toFixed(5)} · ${GPS_SOURCES[m.gps_source] || ''}`) : null,
        locationActions(d)),
      m.camera ? row('Camera', m.camera) : null,
      row('File', h('div', { class: 'break' }, `${d.root_name} / ${m.path}`),
        h('div', { class: 'muted small' }, [m.width && `${m.width} × ${m.height}`, fmtBytes(d.size),
          m.duration && `${Math.round(m.duration)} s`].filter(Boolean).join(' · ')),
        h('div', { class: 'row wrap' },
          action('Move…', () => moveDialog([id], refreshInfo)),
          action('Rename…', () => renameDialog([id], refreshInfo))),
        ro ? h('div', { class: 'warn small' }, `Read-only (${ro}): changes stay in the app and the file can't be moved, edited or deleted.`) : null,
        d.meta_pending ? h('div', { class: 'muted small' }, 'Writing the changes into the file…') : null,
        d.meta_error ? h('div', { class: 'warn small' }, 'File metadata: ' + d.meta_error) : null),
      tagsEditor(d),
      albumsRow(d),
    );
  }

  function tagsEditor(d) {
    const chips = h('div', { class: 'chips' });
    const draw = () => chips.replaceChildren(...d.tags.map((t) =>
      h('span', { class: 'chip' }, t.name,
        h('button', { type: 'button', 'aria-label': `Remove tag ${t.name}`, onclick: () => edit({ remove: [t.name] }) }, '×'))));
    const input = h('input', { placeholder: 'Add tag…', 'aria-label': 'Add tag', list: 'tag-suggestions' });
    input.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && input.value.trim()) { edit({ add: [input.value.trim()] }); input.value = ''; }
    });
    async function edit(change) {
      try {
        await api('/media/tags', { method: 'POST', body: { media_ids: [d.item.id], ...change } });
        const fresh = await api(`/media/${d.item.id}`);
        d.tags = fresh.tags;
        draw();
      } catch (e) { toast(e.message, true); }
    }
    draw();
    return row('Tags', chips, input);
  }

  function albumsRow(d) {
    return row('Albums',
      h('div', { class: 'chips' }, d.albums.map((a) => h('a', { class: 'chip', href: `#/albums/${a.id}`, onclick: close }, a.name))),
      h('button', { type: 'button', class: 'link', onclick: async () => {
        if (await addToAlbumDialog([d.item.id])) {
          const fresh = await api(`/media/${d.item.id}`);
          d.albums = fresh.albums;
          renderInfo(d);
        }
      } }, 'Add to album…'));
  }

  // Swipe on touch screens.
  let touchX = null;
  stage.addEventListener('touchstart', (e) => { touchX = e.touches[0].clientX; }, { passive: true });
  stage.addEventListener('touchend', (e) => {
    if (touchX == null) return;
    const dx = e.changedTouches[0].clientX - touchX;
    if (Math.abs(dx) > 50) go(dx < 0 ? 1 : -1);
    touchX = null;
  });

  document.addEventListener('keydown', onKey);
  document.body.classList.add('no-scroll');
  document.body.append(root);
  root.focus();
  show();
  return { close: () => close(true) };
}

// locationActions offers to undo a hand-placed or estimated location:
// back to the camera's GPS when there is one, otherwise remove it.
function locationActions(d) {
  const m = d.item;
  if (m.gps_source !== 'manual' && m.gps_source !== 'interpolated') return null;
  const label = d.camera_location ? 'Restore camera location' : 'Remove location';
  return h('button', { type: 'button', class: 'link small', onclick: async (e) => {
    try {
      await api('/media/location/restore', { method: 'POST', body: { ids: [m.id] } });
      const fresh = await api(`/media/${m.id}`);
      Object.assign(d, fresh);
      e.target.closest('.viewer-info')?.dispatchEvent(new CustomEvent('refresh', { detail: d }));
      toast(d.camera_location ? 'Camera location restored' : 'Location removed');
    } catch (err) { toast(err.message, true); }
  } }, label);
}
