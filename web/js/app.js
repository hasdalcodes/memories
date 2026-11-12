import { api, ApiError } from './api.js';
import { renderLogin } from './views/login.js';
import { renderGallery } from './views/gallery.js';
import { renderFolders } from './views/folders.js';
import { renderAlbums } from './views/albums.js';
import { renderSettings } from './views/settings.js';
import { renderMap } from './views/map.js';
import { renderShared } from './views/shared.js';

const view = document.getElementById('view');
const nav = document.getElementById('nav');
const who = document.getElementById('who');
const logoutBtn = document.getElementById('logout');

// Sticky bars below the header need its real height (it wraps on small screens).
const topbar = document.querySelector('.topbar');
new ResizeObserver(() => document.documentElement.style.setProperty('--topbar-h', topbar.offsetHeight + 'px')).observe(topbar);

let user = null;
let current = null; // controller of the mounted view ({destroy, update?})
let currentName = null;

const routes = {
  gallery: renderGallery,
  folders: renderFolders,
  albums: renderAlbums,
  settings: renderSettings,
  map: renderMap,
  shared: renderShared,
};

// "#/albums/3?x=1" -> {name: "albums", parts: ["3"], params}
function parseHash() {
  const [path, query = ''] = location.hash.replace(/^#\/?/, '').split('?');
  const [name = 'gallery', ...parts] = path.split('/').filter(Boolean);
  return { name: routes[name] ? name : 'gallery', parts, params: new URLSearchParams(query) };
}

function navigate(hash) {
  if (location.hash === hash) route(); else location.hash = hash;
}

function setUser(u) {
  if (u?.id !== user?.id) { // a message (and its Undo) belongs to whoever was signed in
    const t = document.getElementById('toast');
    if (t) t.className = '';
  }
  user = u;
  nav.hidden = logoutBtn.hidden = !u;
  who.textContent = u ? u.email + (u.is_admin ? ' (admin)' : '') : '';
}

// Gallery and Map share their filters and time range: switching between them
// keeps both; the link of the view you are on clears them.
const SHARED = ['gallery', 'map'];

function linkNav(r) {
  for (const a of nav.querySelectorAll('a')) {
    const name = (a.dataset.route ??= a.getAttribute('href').replace(/^#\//, ''));
    a.classList.toggle('active', name === r.name);
    let href = `#/${name}`;
    if (name !== r.name && SHARED.includes(name) && SHARED.includes(r.name)) {
      const p = new URLSearchParams(r.params);
      p.delete('trip'); // map only
      if (p.toString()) href += '?' + p;
    }
    a.setAttribute('href', href);
  }
}

async function route() {
  const r = user ? parseHash() : null;
  if (r) linkNav(r);
  // Views that can follow URL changes in place (e.g. the map keeps its camera).
  if (r && current?.update && currentName === r.name) {
    current.update({ ...r, user, navigate });
    return;
  }
  current?.destroy?.();
  current = null;
  currentName = null;
  view.replaceChildren();
  window.scrollTo(0, 0);
  view.classList.toggle('wide', r?.name === 'map');
  if (!user) {
    renderLogin(view, (u) => { setUser(u); navigate('#/gallery'); });
    return;
  }
  currentName = r.name;
  current = await routes[r.name](view, { ...r, user, navigate });
}


logoutBtn.addEventListener('click', async () => {
  await api('/auth/logout', { method: 'POST' });
  setUser(null);
  route();
});
window.addEventListener('hashchange', route);

try {
  setUser(await api('/me'));
} catch (e) {
  if (!(e instanceof ApiError && e.status === 401)) console.error(e);
}
route();
