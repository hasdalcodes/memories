import { api } from '../api.js';
import { h, fill, modal, toast } from '../dom.js';

const EXPLAIN = {
  album: 'They can see and download the photos in this album, including where they were taken. Photos you add later are shared too.',
  trip: 'They can see and download the photos of this trip, including where they were taken, and follow the trail on the map. The share follows the trip when you edit it; removing the trip ends the share.',
};

// shareDialog manages who an album or trip (kind) is shared with.
// Resolves with the number of people it is shared with afterwards.
export async function shareDialog(kind, id, name) {
  const base = `/${kind}s/${id}/shares`;
  let people = [];
  const list = h('ul', { class: 'share-list' });
  const email = h('input', { type: 'email', placeholder: 'their@email.address', 'aria-label': 'Email of the account to share with', autocomplete: 'off' });
  const addBtn = h('button', { type: 'submit', class: 'primary' }, 'Share');
  const form = h('form', { class: 'row share-add' }, email, addBtn);
  const err = h('p', { class: 'error small', hidden: true });

  function draw() {
    fill(list, people.length
      ? people.map((p) => h('li', { class: 'row' },
        h('span', { class: 'share-email' }, p.email),
        h('span', { class: 'muted small' }, 'since ' + new Date(p.since * 1000).toLocaleDateString()),
        h('span', { class: 'spacer' }),
        h('button', { type: 'button', class: 'link danger', 'aria-label': `Stop sharing with ${p.email}`, onclick: async () => {
          try {
            await api(`${base}/${p.user_id}`, { method: 'DELETE' });
            people = people.filter((x) => x.user_id !== p.user_id);
            draw();
          } catch (e) { toast(e.message, true); }
        } }, 'Stop sharing')))
      : h('li', { class: 'muted' }, 'Not shared with anyone yet.'));
  }

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const v = email.value.trim();
    if (!v) return;
    err.hidden = true;
    addBtn.disabled = true;
    try {
      const p = await api(base, { method: 'POST', body: { email: v } });
      if (!people.some((x) => x.user_id === p.user_id)) people.push(p);
      people.sort((a, b) => a.email.localeCompare(b.email));
      email.value = '';
      draw();
    } catch (ex) {
      err.textContent = ex.message;
      err.hidden = false;
    } finally {
      addBtn.disabled = false;
      email.focus();
    }
  });

  try { people = await api(base); } catch (e) { toast(e.message, true); return null; }
  draw();
  await modal(`Share “${name}”`, h('div', { class: 'share-dialog' },
    h('p', { class: 'muted small' }, 'Share with another account on this server by its exact email address. ' + EXPLAIN[kind]),
    form, err, list), [['Done', true, 'primary']]);
  return people.length;
}
