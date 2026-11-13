import { api } from '../api.js';
import { h, fill, modal, toast, confirmDialog, promptDialog } from '../dom.js';
import { mountMapsAdmin } from '../components/maps-admin.js';

const fmtWhen = (unix) => unix ? new Date(unix * 1000).toLocaleString() : 'never';

// #/settings — library folders (admins add/assign/remove), scans, tags.
export async function renderSettings(el, { user }) {
  const rootsBox = h('div');
  const tagsBox = h('div');
  el.append(
    h('h1', {}, 'Settings'),
    h('section', { class: 'panel' }, h('h2', {}, 'Library folders'), rootsBox),
    h('section', { class: 'panel' }, h('h2', {}, 'Tags'), tagsBox),
  );
  const tokensBox = h('div');
  el.append(
    h('section', { class: 'panel' }, h('h2', {}, 'Apps and API tokens'), tokensBox),
    h('section', { class: 'panel' }, h('h2', {}, 'Password'), passwordForm()),
  );
  drawTokens();
  let maps = null;
  if (user.is_admin) {
    const box = h('section', { class: 'panel' }, h('h2', {}, 'Offline maps'));
    el.append(box);
    maps = mountMapsAdmin(box);
    const plugBox = h('div');
    el.append(h('section', { class: 'panel' }, h('h2', {}, 'Plugins'), plugBox));
    drawPlugins(plugBox);
  }
  await Promise.all([drawRoots(), drawTags()]);

  async function drawRoots() {
    let roots, users = [];
    try {
      roots = await api('/roots');
      if (user.is_admin) users = await api('/admin/users');
    } catch (e) { toast(e.message, true); return; }

    const rows = roots.map((r) => {
      const progress = h('progress', { max: '1', value: '0', hidden: true });
      const scanBtn = h('button', { type: 'button', onclick: () => scan(r, scanBtn, progress) }, 'Scan now');
      return h('tr', {},
        h('td', {}, h('strong', {}, r.name), h('div', { class: 'muted small break' }, r.path)),
        user.is_admin ? h('td', {}, r.owner_email || '') : null,
        h('td', {}, r.items.toLocaleString()),
        h('td', {}, fmtWhen(r.last_scan_at)),
        h('td', { class: 'nowrap' }, scanBtn, progress,
          user.is_admin ? h('button', { type: 'button', class: 'link danger', onclick: () => remove(r) }, 'Remove') : null));
    });
    rootsBox.replaceChildren(
      roots.length ? h('div', { class: 'table-wrap' }, h('table', {},
        h('thead', {}, h('tr', {}, h('th', {}, 'Folder'), user.is_admin ? h('th', {}, 'Owner') : null,
          h('th', {}, 'Items'), h('th', {}, 'Last scan'), h('th', {}))),
        h('tbody', {}, rows))) : h('p', { class: 'muted' }, user.is_admin ? 'No folders yet. Add one below.' : 'No folders have been assigned to you yet. Ask the admin to add one.'),
      user.is_admin ? addForm(users) : h('p', { class: 'muted small' }, 'Only the admin can add or remove folders.'),
    );
  }

  function addForm(users) {
    const path = h('input', { placeholder: '/path/to/photos', required: true, 'aria-label': 'Folder path' });
    const name = h('input', { placeholder: 'Name (optional)', 'aria-label': 'Name' });
    const owner = h('select', { 'aria-label': 'Owner' }, users.map((u) => h('option', { value: String(u.id) }, u.email + (u.id === user.id ? ' (you)' : ''))));
    owner.value = String(user.id);
    const form = h('form', { class: 'row wrap add-root' }, path, name, h('label', { class: 'inline' }, 'Owner ', owner),
      h('button', { class: 'primary' }, 'Add folder'));
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      try {
        const r = await api('/roots', { method: 'POST', body: { path: path.value.trim(), name: name.value.trim(), owner_id: Number(owner.value) } });
        toast(`Added “${r.name}”. Scanning…`);
        await drawRoots();
        const btn = [...rootsBox.querySelectorAll('tr')].find((tr) => tr.textContent.includes(r.path))?.querySelector('button');
        btn?.click();
      } catch (err) { toast(err.message, true); }
    });
    return form;
  }

  async function scan(r, btn, progress) {
    btn.disabled = true;
    progress.hidden = false;
    try {
      let res;
      try {
        res = await api(`/roots/${r.id}/scan`, { method: 'POST' });
      } catch (e) {
        if (e.status !== 409) throw e; // already running: follow that job
        res = e.data;
      }
      for (;;) {
        const j = await api(`/jobs/${res.job_id}`);
        progress.value = j.progress;
        if (j.status === 'done') { toast(`Scan of “${r.name}” finished`); break; }
        if (j.status === 'failed') throw new Error(`Scan failed: ${j.error}`);
        await new Promise((ok) => setTimeout(ok, 1000));
      }
    } catch (e) {
      toast(e.message, true);
    } finally {
      btn.disabled = false;
      progress.hidden = true;
      drawRoots();
    }
  }

  async function remove(r) {
    if (!await confirmDialog('Remove folder?', `“${r.name}” will be removed from the library, with its index, albums entries and tags. Files on disk are NOT touched.`, 'Remove', true)) return;
    try { await api(`/roots/${r.id}`, { method: 'DELETE' }); toast('Folder removed'); drawRoots(); } catch (e) { toast(e.message, true); }
  }

  async function drawTags() {
    let tags;
    try { tags = await api('/tags'); } catch (e) { toast(e.message, true); return; }
    tagsBox.replaceChildren(tags.length ? h('div', { class: 'chips' }, tags.map((t) =>
      h('span', { class: 'chip' },
        h('a', { href: `#/gallery?tag=${encodeURIComponent(t.name)}` }, `${t.name} (${t.count})`),
        h('button', { type: 'button', title: 'Rename', 'aria-label': `Rename ${t.name}`, onclick: async () => {
          const name = await promptDialog('Rename tag', 'Name', t.name);
          if (!name || name === t.name) return;
          try { await api(`/tags/${t.id}`, { method: 'PATCH', body: { name } }); drawTags(); } catch (e) { toast(e.message, true); }
        } }, '✎'),
        h('button', { type: 'button', title: 'Delete', 'aria-label': `Delete ${t.name}`, onclick: async () => {
          if (!await confirmDialog('Delete tag?', `Remove “${t.name}” from ${t.count} item(s)? The photos are not deleted.`, 'Delete tag', true)) return;
          try { await api(`/tags/${t.id}`, { method: 'DELETE' }); drawTags(); } catch (e) { toast(e.message, true); }
        } }, '×')))) : h('p', { class: 'muted' }, 'No tags yet.'));
  }

  async function drawTokens() {
    let tokens;
    try { tokens = await api('/tokens'); } catch (e) { toast(e.message, true); return; }
    const day = (unix) => new Date(unix * 1000).toLocaleDateString();
    const name = h('input', { placeholder: 'e.g. Backup script', 'aria-label': 'Token name', maxlength: '100' });
    const form = h('form', { class: 'row wrap add-token' }, name, h('button', { class: 'primary' }, 'Create token'));
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!name.value.trim()) { name.focus(); return; }
      let r;
      try { r = await api('/tokens', { method: 'POST', body: { name: name.value.trim() } }); } catch (ex) { toast(ex.message, true); return; }
      await showSecret(r.token);
      drawTokens();
    });
    fill(tokensBox,
      h('p', { class: 'muted small' }, 'Apps sign in with your email and password and appear here by themselves. ',
        'For scripts, create a token and send it as “Authorization: Bearer <token>”. ',
        'Tokens can do everything you can except admin tasks, and stop working after 90 days without use or when you change your password.'),
      tokens.length ? h('div', { class: 'table-wrap' }, h('table', { class: 'tokens' },
        h('thead', {}, h('tr', {}, h('th', {}, 'Name'), h('th', {}, 'Type'), h('th', {}, 'Created'), h('th', {}, 'Last used'), h('th', {}, 'Expires if unused'), h('th', {}))),
        h('tbody', {}, tokens.map((t) => h('tr', {},
          h('td', { class: 'break' }, t.name),
          h('td', {}, t.kind === 'app' ? 'App sign-in' : 'Token'),
          h('td', {}, day(t.created_at)),
          h('td', {}, fmtWhen(t.last_used_at)),
          h('td', {}, day(t.expires_at)),
          h('td', {}, h('button', { type: 'button', class: 'link danger', onclick: async () => {
            if (!await confirmDialog('Revoke access?', `“${t.name}” will stop working immediately.`, 'Revoke', true)) return;
            try { await api(`/tokens/${t.id}`, { method: 'DELETE' }); drawTokens(); } catch (e) { toast(e.message, true); }
          } }, 'Revoke'))))))) : h('p', { class: 'muted' }, 'No apps or tokens yet.'),
      form);
  }

  async function showSecret(secret) {
    const code = h('code', { class: 'token-secret' }, secret);
    const copy = h('button', { type: 'button', onclick: async () => {
      try { await navigator.clipboard.writeText(secret); copy.textContent = 'Copied'; } catch { toast('Copy failed: select the text and copy it', true); }
    } }, 'Copy');
    await modal('Your new token', h('div', {},
      h('p', {}, 'Copy it now: it is shown only once.'), code, copy), [['Done', true, 'primary']]);
  }

  function passwordForm() {
    const field = (label, auto) => h('input', { type: 'password', 'aria-label': label, placeholder: label, autocomplete: auto, required: true });
    const current = field('Current password', 'current-password');
    const next = field('New password (at least 10 characters)', 'new-password');
    const again = field('New password again', 'new-password');
    const err = h('p', { class: 'error small', hidden: true });
    const form = h('form', { class: 'password-form' },
      h('p', { class: 'muted small' }, 'Changing your password signs you out everywhere, including this browser, and revokes all apps and tokens.'),
      h('div', { class: 'row wrap' }, current, next, again, h('button', { class: 'primary' }, 'Change password')), err);
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      err.hidden = true;
      if (next.value !== again.value) { err.textContent = 'The new passwords don’t match.'; err.hidden = false; return; }
      if (!await confirmDialog('Change password?', 'You will be signed out everywhere, including here, and all apps and tokens stop working.', 'Change password')) return;
      try {
        await api('/auth/password', { method: 'POST', body: { current: current.value, new: next.value } });
      } catch (ex) { err.textContent = ex.message; err.hidden = false; return; }
      await modal('Password changed', h('p', {}, 'Sign in again with your new password.'), [['OK', true, 'primary']]);
      location.hash = '#/gallery';
      location.reload();
    });
    return form;
  }

  return { destroy: () => maps?.destroy() };
}

const PLUGIN_STATE = { loaded: 'Running', disabled: 'Off', failed: 'Failed' };

// Admin: the plugins found in plugins_dir, switched on or off for the next start.
async function drawPlugins(box) {
  let r;
  try { r = await api('/admin/plugins'); } catch (e) { fill(box, h('p', { class: 'error' }, e.message)); return; }
  const restart = r.plugins.some((p) => p.restart);
  fill(box,
    r.plugins.length ? h('div', { class: 'table-wrap' }, h('table', { class: 'plugins' },
      h('thead', {}, h('tr', {}, h('th', {}, 'Plugin'), h('th', {}, 'Version'), h('th', {}, 'Status'), h('th', {}, 'Enabled'))),
      h('tbody', {}, r.plugins.map((p) => h('tr', {},
        h('td', {}, h('strong', {}, p.label || p.name || p.file), p.label || p.name ? h('div', { class: 'muted small' }, p.file) : null),
        h('td', {}, p.version || '—'),
        h('td', {}, h('span', { class: p.state === 'failed' ? 'error' : '' }, PLUGIN_STATE[p.state] || p.state),
          p.error ? h('div', { class: 'small error break' }, p.error) : null,
          p.restart ? h('div', { class: 'small warn' }, p.enabled ? 'Starts after a restart' : 'Stops after a restart') : null),
        h('td', {}, h('input', { type: 'checkbox', checked: p.enabled || undefined, 'aria-label': `Enable ${p.label || p.name || p.file}`,
          onchange: async (e) => {
            try { await api(`/admin/plugins/${encodeURIComponent(p.file)}`, { method: 'PUT', body: { enabled: e.target.checked } }); }
            catch (err) { toast(err.message, true); }
            drawPlugins(box);
          } }))))))) : h('p', { class: 'muted' }, 'No plugins found.'),
    restart ? h('p', { class: 'warn' }, 'Restart the server to apply the changes (plugins can’t be started or stopped while it runs).') : null,
    h('p', { class: 'muted small' }, `Plugins are .so files in ${r.dir || 'the plugins folder'}, built with scripts/build.sh. Enabled plugins are available to every user.`));
}
