/**
 * Which sidebar sections are shown (#277). The list of sections is the
 * registry in prefs.js, so a section added there shows up in Settings,
 * shown by default, with no change here. The trash is pinned: it has no
 * switch and is never hidden.
 *
 * Hiding only removes the entry from the sidebar: the section's data,
 * routes and API keep working. It uses its own class instead of the
 * `hidden` attribute, which the sections already toggle when they have
 * nothing to show.
 */

import { SIDEBAR_SECTION_INFO } from './prefs.js';

export const HIDDEN_CLASS = 'sidebar-section-off';

export function hideableSections(registry = SIDEBAR_SECTION_INFO) {
  return registry.filter((s) => !s.pinned);
}

/** Known, hideable, de-duplicated ids: unknown stored ids are ignored. */
export function normalizeHidden(list, registry = SIDEBAR_SECTION_INFO) {
  const ok = new Set(hideableSections(registry).map((s) => s.id));
  const out = [];
  for (const id of Array.isArray(list) ? list : []) {
    if (ok.has(id) && !out.includes(id)) out.push(id);
  }
  return out;
}

export function applySidebarVisibility(root, hidden, registry = SIDEBAR_SECTION_INFO) {
  const off = new Set(normalizeHidden(hidden, registry));
  for (const { id } of registry) {
    root.querySelector(`[data-sidebar-section="${id}"]`)?.classList.toggle(HIDDEN_CLASS, off.has(id));
  }
}

/**
 * Settings list: one checkbox per section ("shown" when ticked). `onChange`
 * receives the new hidden list on every toggle. Unknown stored ids are kept
 * in the list passed back so an older browser does not drop a newer one's
 * choice for a section it has never heard of.
 */
export function renderSidebarVisibility(container, { hidden, registry = SIDEBAR_SECTION_INFO, onChange }) {
  const known = new Set(registry.map((s) => s.id));
  const foreign = (Array.isArray(hidden) ? hidden : []).filter((id) => !known.has(id));
  let off = normalizeHidden(hidden, registry);

  const focused = container.contains(document.activeElement) ? document.activeElement.dataset?.section : null;
  const fs = document.createElement('fieldset');
  fs.className = 'sidebar-sections-fieldset';
  const legend = document.createElement('legend');
  legend.textContent = 'Sidebar sections shown';
  fs.append(legend);

  for (const s of registry) {
    const row = document.createElement('label');
    row.className = 'setting switch sidebar-section-row';
    const name = document.createElement('span');
    name.className = 'setting-label';
    name.textContent = s.label;
    const cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.dataset.section = s.id;
    if (s.pinned) {
      const note = document.createElement('small');
      note.id = `sidebar-section-note-${s.id}`;
      note.textContent = 'Always shown';
      name.append(note);
      cb.checked = true;
      cb.disabled = true;
      cb.setAttribute('aria-describedby', note.id);
    } else {
      cb.checked = !off.includes(s.id);
      cb.addEventListener('change', () => {
        off = cb.checked ? off.filter((id) => id !== s.id) : [...off, s.id].sort();
        onChange?.([...off, ...foreign].sort());
      });
    }
    row.append(name, cb);
    fs.append(row);
  }
  container.replaceChildren(fs);
  // A re-render (a late server answer, a failed save) must not drop the
  // keyboard user's place.
  if (focused) fs.querySelector(`input[data-section="${focused}"]`)?.focus();
}
