// Phone-width "more" menu (#82, #172): the right-aligned top bar icons
// fold into one ⋮ button whose dropdown lists the icons that are currently
// visible, each with its icon and name.

// The right-aligned controls the menu can offer, by DOM id. Split view is
// desktop-only (#83), so it is not offered.
export const COLLAPSIBLE = [
  { elementId: 'notemenu', label: 'Note actions' },
  { elementId: 'readpanebtn', label: 'Note panel' },
  { elementId: 'themebtn', label: 'Theme' },
  { elementId: 'helpbtn', label: 'Help' },
  { elementId: 'settingsbtn', label: 'Settings' },
  { elementId: 'cal-toggle', label: 'Calendar' },
  { elementId: 'pomo-toggle', label: 'Pomodoro' },
];

const HIDDEN_CLASS = 'topbar-hidden';

/**
 * Visible collapsible controls in top bar order. A control is offered when
 * it exists, is not hidden by the layout (class) and is not hidden by the
 * app (the `hidden` attribute, e.g. note actions without a note).
 */
export function collapsedEntries(doc = document) {
  return COLLAPSIBLE
    .map((c) => ({ ...c, el: doc.getElementById(c.elementId) }))
    .filter((c) => c.el && !c.el.hidden && !c.el.classList.contains(HIDDEN_CLASS))
    .sort((a, b) => (a.el.compareDocumentPosition(b.el) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1));
}

/** showMenu() items; choosing one clicks the control it stands for. */
export function collapsedMenuItems(doc = document) {
  return collapsedEntries(doc).map((c) => ({
    label: `${c.el.textContent.trim()} ${c.label}`.trim(),
    onSelect: () => c.el.click(),
  }));
}
