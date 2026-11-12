import { api } from '../api.js';
import { h, fill, thumbURL, toast, confirmDialog } from '../dom.js';
import { mountBrowser } from '../components/browser.js';
import { renderMap } from './map.js';

// #/shared                      albums and trips other accounts share with you
// #/shared/{album|trip}/{id}     its photos (view + download)
// #/shared/{album|trip}/{id}/map its map, trail and timeline
const KIND_LABEL = { album: 'Album', trip: 'Trip' };
const dateFmt = new Intl.DateTimeFormat(undefined, { day: 'numeric', month: 'short', year: 'numeric' });

function dates(x) {
  if (x.start == null) return '';
  const a = dateFmt.format(new Date(x.start * 1000)), b = dateFmt.format(new Date(x.end * 1000));
  return a === b ? a : `${a} – ${b}`;
}

export async function renderShared(el, ctx) {
  let inner = null; // controller of the mounted gallery or map
  let key = '';     // "kind/id/sub" currently shown

  async function render(r) {
    inner?.destroy?.();
    inner = null;
    el.replaceChildren();
    const [kind, idStr, sub] = r.parts;
    key = r.parts.join('/');
    if (!kind) return renderList();
    if (!KIND_LABEL[kind] || !/^\d+$/.test(idStr || '')) { el.append(h('p', {}, 'Not found. ', h('a', { href: '#/shared' }, 'Shared with me'))); return; }
    let info;
    try { info = await api(`/shared/${kind}/${idStr}`); } catch (e) {
      el.append(h('p', {}, e.status === 404 ? 'This is no longer shared with you. ' : e.message + ' ', h('a', { href: '#/shared' }, 'Shared with me')));
      return;
    }
    const base = `#/shared/${kind}/${info.id}`;
    const tab = (href, label, on) => h('a', { href, class: 'tab' + (on ? ' active' : ''), 'aria-current': on ? 'page' : undefined }, label);
    el.append(
      h('nav', { class: 'crumbs' }, h('a', { href: '#/shared' }, 'Shared with me'), ' / ', info.name),
      h('div', { class: 'row wrap share-head' },
        h('h1', {}, info.name),
        h('span', { class: 'muted' }, `${KIND_LABEL[kind]} shared by ${info.owner_email}`),
        h('span', { class: 'spacer' }),
        h('div', { class: 'row tabs' }, tab(base, 'Photos', sub !== 'map'), tab(base + '/map', 'Map', sub === 'map')),
        h('button', { type: 'button', class: 'link danger', onclick: () => leave(info) }, 'Remove from my list')),
    );
    const box = h('section', { class: sub === 'map' ? 'shared-map' : 'browser' });
    el.append(box);
    const route = base + (sub === 'map' ? '/map' : '');
    if (sub === 'map') {
      inner = await renderMap(box, { ...r, navigate: ctx.navigate, share: { kind, id: info.id, info, route } });
    } else {
      inner = mountBrowser(box, {
        base: new URLSearchParams({ ['shared_' + kind]: String(info.id) }),
        params: r.params,
        onParams: (p) => ctx.navigate(route + (p.toString() ? '?' + p : '')),
        timeline: true,
        readOnly: true,
        empty: 'Nothing here (yet).',
      });
    }
  }

  async function renderList() {
    let list;
    try { list = await api('/shared'); } catch (e) { toast(e.message, true); return; }
    el.append(h('h1', {}, 'Shared with me'));
    if (!list.length) {
      el.append(h('p', { class: 'muted' }, 'Nobody has shared an album or trip with you yet.'));
      return;
    }
    el.append(h('div', { class: 'cards' }, list.map((x) =>
      h('a', { class: 'card-link', href: `#/shared/${x.kind}/${x.id}` },
        x.cover_id ? h('img', { src: thumbURL(x.cover_id), alt: '', loading: 'lazy' }) : h('div', { class: 'card-empty' }),
        h('div', { class: 'card-title' }, x.name),
        h('div', { class: 'muted small' }, `${KIND_LABEL[x.kind]} · ${x.items.toLocaleString()} item${x.items === 1 ? '' : 's'}`),
        h('div', { class: 'muted small' }, dates(x)),
        h('div', { class: 'muted small break' }, 'from ' + x.owner_email)))));
  }

  async function leave(info) {
    if (!await confirmDialog('Remove from your list?', `You will no longer see “${info.name}”. ${info.owner_email} can share it with you again.`, 'Remove', true)) return;
    try {
      await api(`/shared/${info.kind}/${info.id}`, { method: 'DELETE' });
      ctx.navigate('#/shared');
    } catch (e) { toast(e.message, true); }
  }

  await render(ctx);
  return {
    // The map keeps its camera while only its range/params change.
    async update(r) {
      if (r.parts.join('/') === key && r.parts[2] === 'map' && inner?.update) return inner.update({ ...r, navigate: ctx.navigate });
      await render(r);
    },
    destroy() { inner?.destroy?.(); },
  };
}
