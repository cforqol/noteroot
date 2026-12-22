// Keyboard navigation for the sidebar (#185) and the note/sidebar focus
// switch (#10): one roving tab stop over every row, arrow keys between
// rows, and helpers to hop focus between the sidebar and the note pane.

// Every focusable "row": pinned notes, tree notes and folders, the header
// buttons of the Daily Notes / Tags / Trash sections, tags, daily notes and
// trashed notes. Inline buttons inside a row (menus, remove, restore) are
// deliberately not rows: they stay reachable by Tab.
export const ROW_SELECTOR = [
  '#bookmarks-list .bookmark-link',
  '#tree .node',
  '#daily-notes-toggle',
  '#daily-notes-list .daily-note-link',
  '#tags-toggle',
  '#tags-list .tag-item',
  '#collections-toggle',
  '#collections-list .collection-item',
  '#comments-toggle',
  '#comments-list .comment-item-link',
  '#trash-toggle',
  '#trash-sidebar-list .trash-item',
].join(', ');

const NATIVE = /^(A|BUTTON)$/;
const TYPING = /^(INPUT|TEXTAREA|SELECT)$/;

/** Visible rows in DOM order (a hidden section or collapsed folder has none). */
export function sidebarRows(root) {
  return [...root.querySelectorAll(ROW_SELECTOR)].filter((r) => !r.closest('[hidden]'));
}

// A key that survives a re-render, which replaces the row nodes.
const keyOf = (row) => row.dataset?.path || row.dataset?.name || row.id || row.textContent.trim();

function parentFolderRow(row, rows) {
  const path = row.dataset?.path;
  if (!path || !path.includes('/')) return null;
  const parent = path.slice(0, path.lastIndexOf('/'));
  return rows.find((r) => r.dataset?.path === parent && r.classList.contains('dir')) ?? null;
}

/**
 * Wire the sidebar. Esc is deliberately not handled here: it keeps its
 * global "close / back" meaning, and Tab (#10) returns focus to the note.
 * @returns {{ focusSidebar: () => boolean, destroy: () => void }}
 */
export function initSidebarNav(root) {
  let currentKey = null;
  let focusedKey = null; // key of the row that holds focus, while one does

  const apply = () => {
    const rows = sidebarRows(root);
    const stop = rows.find((r) => keyOf(r) === currentKey)
      ?? rows.find((r) => r.classList.contains('active'))
      ?? rows[0];
    for (const r of rows) r.tabIndex = r === stop ? 0 : -1;
    // Rows that left the list must not stay in the tab order.
    for (const r of root.querySelectorAll(ROW_SELECTOR)) if (!rows.includes(r)) r.tabIndex = -1;
    // A redraw replaces the focused row's node, which drops focus to the
    // page; put it back on the row that took its place.
    const lost = document.activeElement === document.body || !document.activeElement;
    if (focusedKey && lost) rows.find((r) => keyOf(r) === focusedKey)?.focus();
  };

  const onFocusIn = (e) => {
    const row = e.target.closest?.(ROW_SELECTOR);
    if (!row) return;
    currentKey = keyOf(row);
    focusedKey = currentKey;
    apply();
  };

  // Focus that left on purpose (to another element, or a click on the
  // page) is forgotten; focus dropped because a redraw removed the node is
  // not, and is put back by apply().
  const onFocusOut = (e) => {
    if (e.relatedTarget) focusedKey = null;
  };
  const onPointerDown = () => { focusedKey = null; };

  const move = (rows, from, to) => {
    const target = rows[Math.max(0, Math.min(rows.length - 1, to))];
    if (target && target !== from) target.focus();
  };

  const onKeyDown = (e) => {
    const row = e.target;
    if (!(row instanceof Element) || TYPING.test(row.tagName) || row.isContentEditable) return;
    if (!row.matches(ROW_SELECTOR)) return;
    if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
    const rows = sidebarRows(root);
    const i = rows.indexOf(row);
    if (i < 0) return;
    const expanded = row.getAttribute('aria-expanded');
    let handled = true;
    switch (e.key) {
      case 'ArrowDown': move(rows, row, i + 1); break;
      case 'ArrowUp': move(rows, row, i - 1); break;
      case 'Home': move(rows, row, 0); break;
      case 'End': move(rows, row, rows.length - 1); break;
      case 'ArrowRight':
        if (expanded === 'false') row.click();
        else if (expanded === 'true' && row.dataset.path && rows[i + 1]?.dataset?.path?.startsWith(`${row.dataset.path}/`)) rows[i + 1].focus();
        else handled = false;
        break;
      case 'ArrowLeft': {
        const parent = parentFolderRow(row, rows);
        if (expanded === 'true') row.click();
        else if (parent) parent.focus();
        else handled = false;
        break;
      }
      case 'Enter':
      case ' ':
        if (NATIVE.test(row.tagName)) handled = false;
        else row.click();
        break;
      default:
        handled = false;
    }
    if (handled) e.preventDefault();
  };

  const observer = new MutationObserver(apply);
  observer.observe(root, { childList: true, subtree: true });
  root.addEventListener('focusin', onFocusIn);
  root.addEventListener('focusout', onFocusOut);
  document.addEventListener('pointerdown', onPointerDown, true);
  root.addEventListener('keydown', onKeyDown);
  apply();

  return {
    focusSidebar: () => focusSidebar(root, currentKey),
    destroy() {
      observer.disconnect();
      root.removeEventListener('focusin', onFocusIn);
      root.removeEventListener('focusout', onFocusOut);
      document.removeEventListener('pointerdown', onPointerDown, true);
      root.removeEventListener('keydown', onKeyDown);
    },
  };
}

/** Focus the last used row, else the open note's row, else the first one. */
export function focusSidebar(root, lastKey = null) {
  const rows = sidebarRows(root);
  const target = rows.find((r) => lastKey && keyOf(r) === lastKey)
    ?? rows.find((r) => r.classList.contains('active'))
    ?? rows[0];
  if (!target) return false;
  target.focus();
  return true;
}

/**
 * Where the focus-switch key should send focus: 'sidebar' from the note
 * pane (or a page with nothing focused), 'note' from the sidebar when a
 * note is open, and null anywhere else so Tab keeps its normal meaning.
 */
export function focusSwitchTarget(active, { sidebar, note, hasNote }) {
  if (active && sidebar.contains(active)) return hasNote ? 'note' : null;
  if (!active || active === document.body || active === note || note.contains(active)) return 'sidebar';
  return null;
}
