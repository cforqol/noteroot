/**
 * Sidebar "Daily Notes" list. Each entry is a regular note, so it carries
 * what a tree row carries: the offline-cache dot (#119), a ⋯ actions
 * button and the right-click menu (rename, delete, ...). The menu itself
 * is owned by the caller; this only renders rows and reports clicks.
 */
import { setIcon } from './icons.js';
import { noteCacheStatus } from './offline.js';
import { buildCacheDot } from './tree-view.js';

/** "daily/2026-12-03.md" in folder "daily" reads "2026-12-03". */
export function dailyNoteLabel(path, folder) {
  return path.replace(`${folder}/`, '').replace(/\.md$/, '');
}

/**
 * @param {HTMLElement} container
 * @param {{path:string, name?:string, modTime?:number}[]} notes newest first
 * @param {object} ctx
 * @param {string} ctx.folder the daily-notes folder
 * @param {string|null} [ctx.current] the open note
 * @param {Map<string, number>|null} [ctx.cacheTimestamps] path -> cached-at ms; omit to hide the dots
 * @param {(note) => void} [ctx.onOpen]
 * @param {(note, x:number, y:number) => void} [ctx.onMenu]
 */
export function renderDailyNotes(container, notes, ctx, doc = document) {
  const {
    folder, current = null, cacheTimestamps = null,
    onOpen = () => {}, onMenu = () => {},
  } = ctx;

  container.replaceChildren();
  if (!notes.length) {
    const p = doc.createElement('p');
    p.className = 'muted small';
    p.textContent = "No daily notes yet. Use Today's note to create it.";
    container.append(p);
    return;
  }

  for (const note of notes) {
    const label = dailyNoteLabel(note.path, folder);
    const node = { ...note, name: note.name || label, isDir: false };

    const item = doc.createElement('div');
    item.className = `daily-note-item${note.path === current ? ' active' : ''}`;
    item.dataset.path = note.path;
    item.addEventListener('contextmenu', (e) => {
      e.preventDefault();
      onMenu(node, e.clientX, e.clientY);
    });

    const link = doc.createElement('a');
    link.href = '#';
    link.className = 'daily-note-link';
    link.textContent = label;
    link.title = note.path;
    link.addEventListener('click', (e) => {
      e.preventDefault();
      onOpen(node);
    });

    const menu = doc.createElement('button');
    menu.type = 'button';
    menu.className = 'row-menu';
    setIcon(menu, 'ellipsis');
    menu.setAttribute('aria-label', `Actions for ${label}`);
    menu.addEventListener('click', (e) => {
      e.stopPropagation();
      const r = menu.getBoundingClientRect();
      onMenu(node, r.left, r.bottom);
    });

    if (cacheTimestamps) {
      item.append(buildCacheDot(doc, noteCacheStatus(note.modTime, cacheTimestamps.get(note.path) ?? null)));
    }
    item.append(link, menu);
    container.append(item);
  }
}
