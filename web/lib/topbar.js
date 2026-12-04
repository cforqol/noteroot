// Applies a saved top bar layout (#82, #166): reorders the registered
// items inside the header and hides the ones the user turned off.
import { TOPBAR_ITEMS } from '/lib/prefs.js';

export const TOPBAR_HIDDEN_CLASS = 'topbar-hidden';

/**
 * Reorder and hide the top bar items per `layout` ({ order, hidden } of
 * registry ids). Items sit in the slots the registry nodes already
 * occupy, so spacers, separators and popups keep their place. Nodes that
 * are not currently children of the header (the notebook picker on phone
 * width, #83) are left where they are. Hiding only toggles a class, so
 * handlers and keyboard shortcuts keep working.
 */
export function applyTopbarLayout(layout, header = document.querySelector('header.topbar')) {
  if (!header) return;
  const byId = new Map(TOPBAR_ITEMS.map((i) => [i.id, i]));
  const hidden = new Set(layout.hidden);
  for (const item of TOPBAR_ITEMS) {
    document.getElementById(item.elementId)?.classList.toggle(TOPBAR_HIDDEN_CLASS, hidden.has(item.id));
  }
  const wanted = layout.order
    .map((id) => document.getElementById(byId.get(id)?.elementId))
    .filter((el) => el && el.parentElement === header);
  const slots = [...header.children].filter((c) => wanted.includes(c));
  const markers = slots.map((c) => {
    const m = document.createComment('');
    c.replaceWith(m);
    return m;
  });
  markers.forEach((m, i) => m.replaceWith(wanted[i]));
}
