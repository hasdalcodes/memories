import { api, ApiError } from './api.js';
import { renderLogin } from './views/login.js';
import { renderGallery } from './views/gallery.js';
import { renderFolders } from './views/folders.js';
import { renderAlbums } from './views/albums.js';
import { renderSettings } from './views/settings.js';
import { renderMap } from './views/map.js';
import { renderShared } from './views/shared.js';
import { renderHistory } from './views/history.js';
import { renderTrash } from './views/trash.js';
import { h, modal } from './dom.js';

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
  history: renderHistory,
  trash: renderTrash,
  m: renderModule,
};

// Plugins with a page get a nav link (before Settings) and #/m/<name>.
let modules = [];
async function loadModules() {
  for (const a of nav.querySelectorAll('a.module')) a.remove();
  modules = [];
  if (!user) return;
  try { modules = await api('/modules'); } catch (e) { console.error(e); return; }
  const settings = nav.querySelector('a[href^="#/settings"]');
  for (const m of modules) {
    if (!m.entry) continue;
    nav.insertBefore(h('a', { href: `#/m/${m.name}`, class: 'module', 'data-module': m.name }, m.label || m.name), settings);
  }
}

async function renderModule(el, ctx) {
  const [name, ...parts] = ctx.parts;
  const m = modules.find((x) => x.name === name && x.entry);
  if (!m) {
    el.append(h('h1', {}, 'Not available'), h('p', { class: 'muted' }, 'This plugin is not running. An admin can enable it in Settings.'));
    return null;
  }
  try {
    const mod = await import(m.entry);
    return await mod.render(el, { ...ctx, parts, api: `/modules/${m.name}` });
  } catch (e) {
    console.error(e);
    el.append(h('h1', {}, m.label || m.name), h('p', { class: 'error' }, `The plugin page failed to load: ${e.message}`));
    return null;
  }
}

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
  watchMeta();
  who.textContent = u ? u.email + (u.is_admin ? ' (admin)' : '') : '';
}

// Gallery and Map share their filters and time range: switching between them
// keeps both; the link of the view you are on clears them.
const SHARED = ['gallery', 'map'];

function linkNav(r) {
  for (const a of nav.querySelectorAll('a')) {
    if (a.dataset.module) { a.classList.toggle('active', r.name === 'm' && r.parts[0] === a.dataset.module); continue; }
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
    renderLogin(view, async (u) => { setUser(u); await loadModules(); navigate('#/gallery'); });
    return;
  }
  currentName = r.name;
  current = await routes[r.name](view, { ...r, user, navigate });
}


// Metadata changes are written into the files in the background: show how
// many are waiting, and failures (with a retry).
const metaBtn = document.getElementById('meta-status');
let metaTimer = null;
let metaFailures = [];
async function watchMeta() {
  clearTimeout(metaTimer);
  if (!user) { metaBtn.hidden = true; return; }
  let st = null;
  if (document.visibilityState === 'visible') {
    try { st = await api('/metadata/status'); } catch { /* signed out or offline */ }
  }
  if (st) {
    metaFailures = st.failures;
    metaBtn.hidden = !st.pending && !st.failed;
    metaBtn.classList.toggle('warn', !st.pending && st.failed > 0);
    metaBtn.textContent = st.pending
      ? `Writing metadata to files… ${st.pending.toLocaleString()}`
      : `${st.failed.toLocaleString()} metadata write${st.failed === 1 ? '' : 's'} failed`;
  }
  metaTimer = setTimeout(watchMeta, st?.pending ? 2000 : 10000);
}
metaBtn.addEventListener('click', async () => {
  if (!metaFailures.length) return;
  const retry = await modal('Metadata not written', h('div', { class: 'stack' },
    h('p', {}, 'These changes are saved in the app, but writing them into the files failed:'),
    h('ul', { class: 'later-list' }, metaFailures.map((f) => h('li', {}, h('strong', { class: 'break' }, f.path), h('div', { class: 'muted small' }, f.error))))),
  [['Close', false], ['Try again', true, 'primary']]);
  if (retry) { await api('/metadata/retry', { method: 'POST' }); watchMeta(); }
});
document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') watchMeta(); });

logoutBtn.addEventListener('click', async () => {
  await api('/auth/logout', { method: 'POST' });
  setUser(null);
  loadModules();
  route();
});
window.addEventListener('hashchange', route);

try {
  setUser(await api('/me'));
} catch (e) {
  if (!(e instanceof ApiError && e.status === 401)) console.error(e);
}
await loadModules();
route();
