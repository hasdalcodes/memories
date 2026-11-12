import { api } from '../api.js';
import { h, toast, confirmDialog, promptDialog } from '../dom.js';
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
  let maps = null;
  if (user.is_admin) {
    const box = h('section', { class: 'panel' }, h('h2', {}, 'Offline maps'));
    el.append(box);
    maps = mountMapsAdmin(box);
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

  return { destroy: () => maps?.destroy() };
}
