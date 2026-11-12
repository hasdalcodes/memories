import { h } from '../dom.js';
import { mountBrowser } from '../components/browser.js';

// #/gallery?filters — everything, newest first, grouped by day.
export function renderGallery(el, { params, navigate }) {
  const box = h('section', { class: 'browser' });
  el.append(h('h1', { class: 'sr-only' }, 'Gallery'), box);
  return mountBrowser(box, {
    params,
    filters: true,
    onParams: (p) => navigate('#/gallery' + (p.toString() ? '?' + p : '')),
    empty: 'No photos match. Add a library folder in Settings, then scan it.',
  });
}
