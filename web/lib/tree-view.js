/**
 * Notebook tree renderer: collapsible folders with user-assigned
 * icon/color, recursive note counts in brackets, active-note highlight,
 * and a per-row actions button (also reachable by right-click).
 */
import { setIcon } from './icons.js';
import { annotateCounts } from './tree.js';
import { noteCacheStatus } from './offline.js';

// {fresh|stale|uncached: tooltip} for the per-note offline-cache dot
// (#119). Kept next to the class-name-building code below rather than
// inlined so the three strings aren't duplicated per call.
const CACHE_STATUS_TITLE = {
  fresh: 'Available offline, up to date',
  stale: "Cached for offline reading, but the server's copy has changed since",
  uncached: 'Not available offline',
};

/** The small status dot shown before a note's label (also used by the Daily Notes list). */
export function buildCacheDot(doc, status) {
  const dot = doc.createElement('span');
  dot.className = `cache-dot cache-${status}`;
  dot.setAttribute('aria-hidden', 'true');
  dot.title = CACHE_STATUS_TITLE[status];
  return dot;
}

const INDENT_PX = 12;
const LONG_PRESS_MS = 450;
const MOVE_THRESHOLD_PX = 10;

// Touch has neither a modifier-key click (desktop's multi-select) nor
// native HTML5 drag-and-drop, so a long press stands in for both: held
// still, it toggles multi-select; dragged, it (also) moves the note,
// exactly like the existing mouse-drag path.
//
// Desktop gets the "held still" half too (#84 follow-up: "on desktop/
// mouse - left-click and hold for a duration"), since mouse already has
// its own native drag-and-drop for the "dragged" half — nothing to add
// there. A plain quick click, and a modifier-key click (ctrl/shift for
// the existing desktop multi-select), both release well under
// LONG_PRESS_MS and are untouched.
//
// Multi-select toggles the moment LONG_PRESS_MS elapses, while the
// button/finger is still down (#84 follow-up: "should activate ... on
// holding ... down ... instead of on left mouse button up") — not
// deferred to release. A redraw (toggling multi-select repaints the
// whole tree) mid-gesture does not break anything still in flight: the
// touch listeners stay bound to their now-detached original element
// (per the touch event spec) and mouse tracking lives on `doc`, not
// `main`, so both keep receiving events; a subsequent drag continues
// against freshly-queried drop targets regardless.
//
// Whichever pointer type fires it, the press that toggled multi-select
// must not *also* open the note: a browser dispatches a `click` right
// after the mouseup/touchend that ended it, same as any other click.
// The guard below swallows exactly that one click. It is registered on
// `main` before build() adds the open-note click listener, so — same
// target, same phase, so order is registration order — it runs first
// and can stop the other with stopImmediatePropagation().
function attachLongPress(doc, main, row, node, onDropNote, onLongPress) {
  let timer = null;
  let start = null;
  let longPressed = false;
  let dragging = false;
  let target = null;
  let suppressNextClick = false;

  const clearTarget = () => {
    if (target) target.row.classList.remove('drop-target');
    target = null;
  };
  const reset = () => {
    clearTimeout(timer);
    timer = null;
    start = null;
    longPressed = false;
    if (dragging) {
      main.classList.remove('touch-dragging');
      dragging = false;
    }
    clearTarget();
  };
  const findDropTarget = (x, y) => {
    const el = doc.elementFromPoint ? doc.elementFromPoint(x, y) : null;
    const hit = el?.closest?.('.node.dir:not(.locked), .root-node');
    if (!hit) return null;
    const hitRow = hit.closest('.row');
    if (!hitRow) return null;
    return { path: hit.dataset.path, row: hitRow };
  };

  main.addEventListener('touchstart', (e) => {
    if (e.touches.length !== 1) return;
    const t = e.touches[0];
    start = { x: t.clientX, y: t.clientY };
    longPressed = false;
    timer = setTimeout(() => {
      longPressed = true;
      main.classList.add('long-pressed');
      onLongPress(node.path);
      suppressNextClick = true;
    }, LONG_PRESS_MS);
  }, { passive: true });

  main.addEventListener('touchmove', (e) => {
    if (!start) return;
    const t = e.touches[0];
    const dx = t.clientX - start.x;
    const dy = t.clientY - start.y;
    if (!longPressed) {
      // Moved before the long-press fired: an ordinary scroll/swipe,
      // not this gesture. Let the browser handle it.
      if (Math.hypot(dx, dy) > MOVE_THRESHOLD_PX) { clearTimeout(timer); start = null; }
      return;
    }
    // Long press already fired: this is now a drag. Stop the page from
    // scrolling under the finger and track the drop target.
    e.preventDefault();
    if (!dragging) { dragging = true; main.classList.add('touch-dragging'); }
    const hit = findDropTarget(t.clientX, t.clientY);
    if (hit?.row !== target?.row) {
      clearTarget();
      if (hit) { hit.row.classList.add('drop-target'); target = hit; }
    }
  }, { passive: false });

  main.addEventListener('touchend', () => {
    // onLongPress already fired (if it was going to) when the timer
    // elapsed, above — not deferred to here.
    if (dragging && target) onDropNote(node.path, target.path);
    main.classList.remove('long-pressed');
    reset();
  });
  main.addEventListener('touchcancel', () => { main.classList.remove('long-pressed'); reset(); });

  // --- mouse: left-click and hold, held still (the dragged half is
  // already native HTML5 drag-and-drop, wired separately in build()) ---
  const stopTrackingMouse = () => {
    doc.removeEventListener('mousemove', onMouseMove);
    doc.removeEventListener('mouseup', onMouseUp);
  };
  // Tracked on `doc`, not `main`: once the button is down, mousemove/up
  // target whatever is under the pointer, which need not still be
  // `main` — unlike touchmove/touchend, which stay pinned to the
  // element that received touchstart regardless of where the finger is.
  function onMouseMove(e) {
    if (!start || longPressed) return;
    const dx = e.clientX - start.x;
    const dy = e.clientY - start.y;
    if (Math.hypot(dx, dy) > MOVE_THRESHOLD_PX) {
      // Moved enough for native drag-and-drop to take over (dragstart
      // below also guards this, but a fast gesture can get here first).
      clearTimeout(timer);
      start = null;
      stopTrackingMouse();
    }
  }
  function onMouseUp() {
    // onLongPress already fired (if it was going to) when the timer
    // elapsed, above — not deferred to here.
    main.classList.remove('long-pressed');
    reset();
    stopTrackingMouse();
  }
  main.addEventListener('mousedown', (e) => {
    if (e.button !== 0) return; // left button only
    start = { x: e.clientX, y: e.clientY };
    longPressed = false;
    doc.addEventListener('mousemove', onMouseMove);
    doc.addEventListener('mouseup', onMouseUp);
    timer = setTimeout(() => {
      longPressed = true;
      main.classList.add('long-pressed');
      onLongPress(node.path);
      suppressNextClick = true;
    }, LONG_PRESS_MS);
  });
  // A real drag starting means the mouseup that ends it is not a plain
  // click of this element (it is a drop elsewhere, handled by the
  // existing dragstart/dragend/drop wiring in build()): stop tracking
  // so a stale timer or document listener can't outlive it.
  main.addEventListener('dragstart', () => {
    main.classList.remove('long-pressed');
    reset();
    stopTrackingMouse();
  });

  main.addEventListener('click', (e) => {
    if (!suppressNextClick) return;
    suppressNextClick = false;
    e.preventDefault();
    e.stopImmediatePropagation();
  });
}

function buildRootDropZone(doc, onDropNote, onDropFolder, onRootMenu) {
  const row = doc.createElement('div');
  row.className = 'row root-zone';
  const btn = doc.createElement('div');
  btn.className = 'root-node';
  btn.dataset.path = '';
  btn.setAttribute('aria-label', 'Notebook root — drop here to move a note or folder to the root');
  const icon = doc.createElement('span');
  icon.className = 'icon';
  setIcon(icon, 'folder-open');
  const label = doc.createElement('span');
  label.className = 'label';
  label.textContent = '/ root';
  btn.append(icon, label);
  row.append(btn);
  if (onRootMenu) {
    // Same ⋯ button and right-click as every other row (#144).
    const menu = doc.createElement('button');
    menu.type = 'button';
    menu.className = 'row-menu';
    setIcon(menu, 'ellipsis');
    menu.setAttribute('aria-label', 'Actions for the notebook root');
    menu.addEventListener('click', (e) => {
      e.stopPropagation();
      const r = menu.getBoundingClientRect();
      onRootMenu(r.left, r.bottom);
    });
    row.append(menu);
    row.addEventListener('contextmenu', (e) => {
      e.preventDefault();
      onRootMenu(e.clientX, e.clientY);
    });
  }
  row.addEventListener('dragover', (e) => {
    if (!e.dataTransfer.types.includes('text/x-noteroot-path') && !e.dataTransfer.types.includes('text/x-noteroot-folder-path')) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'move';
    row.classList.add('drop-target');
  });
  row.addEventListener('dragleave', (e) => {
    if (!row.contains(e.relatedTarget)) row.classList.remove('drop-target');
  });
  row.addEventListener('drop', (e) => {
    e.preventDefault();
    row.classList.remove('drop-target');
    const notePath = e.dataTransfer.getData('text/x-noteroot-path');
    if (notePath && onDropNote) { onDropNote(notePath, ''); return; }
    const folderPath = e.dataTransfer.getData('text/x-noteroot-folder-path');
    if (folderPath && onDropFolder) onDropFolder(folderPath, '');
  });
  return row;
}

/**
 * @param {HTMLElement} container
 * @param {object} root         server tree ({children: [...]})
 * @param {object} ctx
 * @param {string|null} [ctx.current]            open note path
 * @param {string|null} [ctx.splitPath]          note open in the second pane
 * @param {Set<string>} [ctx.multi]              notes picked for a bulk action
 * @param {string|null} [ctx.selected]           highlighted folder path
 * @param {Set<string>} [ctx.collapsed]          collapsed folder paths
 * @param {Object<string,{emoji:string,color:string}>} [ctx.decorations]
 * @param {(path:string, el:HTMLElement, ev:MouseEvent)=>void} [ctx.onOpen]
 * @param {(path:string, collapsed:boolean)=>void} [ctx.onToggle]
 * @param {(node:object, x:number, y:number)=>void} [ctx.onMenu]
 * @param {(notePath:string, destPath:string)=>void} [ctx.onDropNote]
 * @param {(folderPath:string, destPath:string)=>void} [ctx.onDropFolder]
 *   same drag-and-drop (mouse-native, or touch/desktop long-press-and-
 *   drag via onLongPress) as onDropNote, for a folder dragged onto
 *   another folder or the root — moving everything under it along
 *   with it is the server's job (vault.RenameDir), not this UI's.
 * @param {(path:string)=>void} [ctx.onLongPress] touch, or desktop
 *   left-click, held still on a note or folder (toggle multi-select
 *   for a note; a no-op the caller can still hook for a folder); a
 *   long-press that then moves calls onDropNote/onDropFolder instead,
 *   same as a mouse drag would.
 * @param {Map<string,number>} [ctx.cacheTimestamps] path -> cached
 *   Last-Modified (ms), from offline.js's cachedNoteTimestamps() (#119).
 *   When given, every note row gets a small status dot to the left of
 *   its title (fresh/stale/uncached, from noteCacheStatus()); omitted
 *   entirely when this is left unset.
 * @returns {{notes:number, folders:number}} totals for the status line
 */
export function renderTree(container, root, ctx = {}, doc = document) {
  const {
    current = null, splitPath = null, multi = new Set(), selected = null,
    collapsed = new Set(), decorations = {},
    onOpen = () => {}, onToggle = () => {}, onMenu = () => {},
    onDropNote = null, onDropFolder = null, onLongPress = null,
    cacheTimestamps = null, onRootMenu = null,
  } = ctx;
  const totals = annotateCounts(root);

  // Opt-in: only built when the caller actually has offline-cache data
  // to show (app.js always does; most tree-view tests don't need to
  // care about it).
  const cacheDot = (node) => {
    if (!cacheTimestamps) return null;
    return buildCacheDot(doc, noteCacheStatus(node.modTime, cacheTimestamps.get(node.path) ?? null));
  };

  // A change made offline that the server does not have yet (#152).
  const markUnsynced = (main, node) => {
    if (!node.unsynced) return;
    main.classList.add('unsynced');
    main.title = 'Not synced yet. It is saved on this device and will sync when you are back online.';
    const sr = doc.createElement('span');
    sr.className = 'sr-only';
    sr.textContent = ' (not synced yet)';
    main.append(sr);
  };

  const menuButton = (node) => {
    const b = doc.createElement('button');
    b.type = 'button';
    b.className = 'row-menu';
    setIcon(b, 'ellipsis');
    b.setAttribute('aria-label', `Actions for ${node.name}`);
    b.addEventListener('click', (e) => {
      e.stopPropagation();
      const r = b.getBoundingClientRect();
      onMenu(node, r.left, r.bottom);
    });
    return b;
  };

  const build = (parent, depth) => {
    const frag = doc.createDocumentFragment();
    for (const node of parent.children || []) {
      const row = doc.createElement('div');
      row.className = 'row';
      row.addEventListener('contextmenu', (e) => {
        e.preventDefault();
        onMenu(node, e.clientX, e.clientY);
      });

      const main = doc.createElement('button');
      main.type = 'button';
      main.style.paddingLeft = `${depth * INDENT_PX}px`;
      main.dataset.path = node.path;
      const caret = doc.createElement('span');
      caret.className = 'caret';

      // A locked node is hidden behind a content lock the session has not
      // opened: it stays visible (its existence is not secret) but is
      // clearly marked, and the server omits a locked folder's children.
      if (node.locked) main.classList.add('locked');
      if (node.isDir) {
        const isCollapsed = collapsed.has(node.path);
        const deco = decorations[node.path] || {};
        main.className = 'node dir';
        main.setAttribute('aria-expanded', String(!isCollapsed));
        if (node.path === selected) main.classList.add('selected');
        if (node.locked) main.classList.add('locked');
        markUnsynced(main, node);
        setIcon(caret, isCollapsed ? 'caret-right' : 'caret-down');
        const icon = doc.createElement('span');
        icon.className = 'icon';
        if (node.locked) setIcon(icon, 'lock');
        else if (deco.emoji) icon.textContent = deco.emoji; // glyph-ok: user data
        else setIcon(icon, isCollapsed ? 'folder' : 'folder-open');
        const label = doc.createElement('span');
        label.className = 'label';
        label.textContent = node.name;
        if (deco.color && !node.locked) label.style.color = deco.color;
        const count = doc.createElement('span');
        count.className = 'count';
        count.textContent = node.locked ? '' : `[${node.noteCount}]`;
        main.append(caret, icon, label, count);
        if ((onDropNote || onDropFolder) && !node.locked) {
          row.addEventListener('dragover', (e) => {
            if (!e.dataTransfer.types.includes('text/x-noteroot-path') && !e.dataTransfer.types.includes('text/x-noteroot-folder-path')) return;
            e.preventDefault();
            e.dataTransfer.dropEffect = 'move';
            row.classList.add('drop-target');
          });
          row.addEventListener('dragleave', (e) => {
            if (!row.contains(e.relatedTarget)) row.classList.remove('drop-target');
          });
          row.addEventListener('drop', (e) => {
            e.preventDefault();
            row.classList.remove('drop-target');
            const notePath = e.dataTransfer.getData('text/x-noteroot-path');
            if (notePath && onDropNote) { onDropNote(notePath, node.path); return; }
            const folderPath = e.dataTransfer.getData('text/x-noteroot-folder-path');
            if (folderPath && onDropFolder) onDropFolder(folderPath, node.path);
          });
        }
        // Same click-and-hold gesture as a note row (#112): native
        // HTML5 drag-and-drop for the mouse, attachLongPress's touch
        // simulation for everything else — one fires onDropFolder at
        // the end, the other calls it directly. Registered before the
        // toggle click listener below for the same reason as the note
        // row's own ordering: attachLongPress's click-suppressing guard
        // (swallows the click that follows a long-press release) must
        // run first, or releasing a long-press would also toggle the
        // folder open/closed.
        if (onDropFolder && !node.locked) {
          main.draggable = true;
          main.addEventListener('dragstart', (e) => {
            e.dataTransfer.effectAllowed = 'move';
            e.dataTransfer.setData('text/x-noteroot-folder-path', node.path);
            main.classList.add('dragging');
          });
          main.addEventListener('dragend', () => main.classList.remove('dragging'));
          // No multi-select to toggle on "held still" for a folder (unlike
          // a note) — only the drag half matters, so the notification is
          // a no-op; attachLongPress still arms drag-tracking regardless
          // of what it does.
          attachLongPress(doc, main, row, node, onDropFolder, () => {});
        }
        main.addEventListener('click', () => onToggle(node.path, !isCollapsed));
        row.append(main, menuButton(node));
        frag.append(row);
        if (!isCollapsed && !node.locked) frag.append(build(node, depth + 1));
      } else {
        main.className = 'node';
        if (node.locked) main.classList.add('locked');
        markUnsynced(main, node);
        if (node.path === current) main.classList.add('active');
        if (node.path === splitPath) main.classList.add('split-open');
        if (multi.has(node.path)) main.classList.add('multi');
        main.setAttribute('aria-selected', String(multi.has(node.path)));
        const label = doc.createElement('span');
        label.className = 'label';
        label.textContent = node.name.replace(/\.md$/, '');
        const dot = cacheDot(node);
        if (node.locked) {
          const lock = doc.createElement('span');
          lock.className = 'icon lock-icon';
          setIcon(lock, 'lock');
          main.append(caret, lock, ...(dot ? [dot] : []), label);
        } else {
          main.append(caret, ...(dot ? [dot] : []), label);
        }
        if (onDropNote && !node.locked) {
          main.draggable = true;
          main.addEventListener('dragstart', (e) => {
            e.dataTransfer.effectAllowed = 'move';
            e.dataTransfer.setData('text/x-noteroot-path', node.path);
            main.classList.add('dragging');
          });
          main.addEventListener('dragend', () => main.classList.remove('dragging'));
          // Must come before the open-note click listener below: its
          // click-suppressing guard (swallows the click that follows a
          // long-press release) relies on running first. See the
          // comment on attachLongPress.
          if (onLongPress) attachLongPress(doc, main, row, node, onDropNote, onLongPress);
        }
        main.addEventListener('click', (e) => onOpen(node.path, main, e));
        row.append(main, menuButton(node));
        frag.append(row);
      }
    }
    return frag;
  };

  const body = build(root, 0);
  if (!(root.children || []).length) {
    const empty = doc.createElement('p');
    empty.className = 'muted tree-empty';
    empty.textContent = 'No notes yet. Use "+ Note" to create one.';
    container.replaceChildren(empty);
  } else if (onDropNote || onDropFolder || onRootMenu) {
    container.replaceChildren(buildRootDropZone(doc, onDropNote, onDropFolder, onRootMenu), body);
  } else {
    container.replaceChildren(body);
  }
  return totals;
}
