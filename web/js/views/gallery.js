import { h } from '../dom.js';
import { mountBrowser } from '../components/browser.js';

// #/gallery?filters — everything, newest first, grouped by day.
export function renderGallery(el, { params, navigate, user }) {
  const box = h('section', { class: 'browser' });
  el.append(h('h1', { class: 'sr-only' }, 'Gallery'), box);
  const empty = params.toString() ? 'No photos match these filters.'
    : user?.is_admin ? 'No photos yet. Add a library folder in Settings, then scan it.'
      : 'No photos yet. The admin can add a library folder for you. Albums and trips others share with you are under Shared.';
  return mountBrowser(box, {
    params,
    filters: true,
    onParams: (p) => navigate('#/gallery' + (p.toString() ? '?' + p : '')),
    empty,
  });
}
