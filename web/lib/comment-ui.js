/**
 * Comments on selected text, the page side (#363): the popup that shows, edits, unlinks and deletes a
 * comment, the pass that marks comment links after a note is drawn, and the "Comment" and "Attach
 * comment" buttons of the highlight popover. The string work is in comment.js; a comment is an ordinary
 * note, so everything goes through the normal note calls.
 *
 * The popup shows the comment's server-rendered HTML, which the app already inserts for notes (same
 * renderer, same sanitiser). Everything typed or stored is shown with textContent or textarea.value.
 */

import { commentIdOf, commentPathFor, newCommentText, planComment, planUnlink } from './comment.js';
import { mintId, splitFrontmatter } from './frontmatter.js';
import { confirmDialog, formDialog } from './dialog.js';

const DELAY_MS = 150;
const OFFLINE_TEXT = 'Saved on this device; it will sync when you are back online.';
const LOCKED_TEXT = 'Comments are not available on locked notes.';
const LOCK_CHECK_TEXT = 'Could not check whether this note is locked, so no comment was added.';
const LOCK_FRESH_MS = 10_000;
const STALE_TEXT = 'The note changed since this page was drawn. Reload it (the reload button) and try again.';

/** Mark the wikilinks of `container` that point at a comment note: class `comment`, `data-comment`. */
export function decorateComments(container) {
  for (const a of container.querySelectorAll('a.wikilink[data-path]')) {
    const id = commentIdOf(a.dataset.path);
    if (!id) continue;
    a.classList.add('comment');
    a.dataset.comment = id;
    a.setAttribute('aria-haspopup', 'dialog');
  }
}

const cut = (s, n) => (Array.from(s).length > n ? `${Array.from(s).slice(0, n).join('')}\u2026` : s);

/**
 * The popup of comment links.
 * @param {Element[]} o.roots     elements whose comment links open it (the reader, the note panel, the split pane)
 * @param {Element} [o.reader]    the reader: only links in it can be unlinked
 * @param {() => string|null} o.getSlug
 * @param {() => ({slug: string, path: string, sha?: string}|null)} o.context  the open note, or null when it cannot be edited
 * @param {{getNote, getSource, saveNote, deleteNote}} o.api
 * @param {() => Promise<void>} o.refresh  draw the reader again after the note text changed
 * @param {() => void} [o.onChange]        a comment changed: refresh the lists
 * @param {(path: string) => void} o.openNote
 * @param {(msg: string, isError?: boolean) => void} o.toast
 * @param {(o: object) => Promise<boolean>} [o.confirm]
 */
export function createCommentUi({
  roots, reader = null, getSlug, context, api, refresh, onChange = () => {}, openNote, toast,
  confirm = confirmDialog, win = window, doc = document,
}) {
  const ac = new AbortController();
  const { signal } = ac;
  const pop = doc.createElement('div');
  pop.className = 'cm-pop';
  pop.hidden = true;
  pop.tabIndex = -1;
  pop.setAttribute('role', 'dialog');
  pop.setAttribute('aria-label', 'Comment');
  doc.body.append(pop);

  let state = null; // {anchor, id, path, pinned, body, actions, ta, original, baseSha}
  let showTimer = 0;
  let hideTimer = 0;
  let quiet = false; // focus is being given back to an anchor: that must not open it again

  const askDiscard = () => confirm({ title: 'Discard changes?', message: 'Your edits to this comment are not saved.', okLabel: 'Discard', danger: true });
  const dirty = (s) => Boolean(s.ta && s.ta.value !== s.original);
  const stops = () => [...pop.querySelectorAll('button, textarea')].filter((x) => !x.hidden && !x.disabled);

  async function close({ focus = false } = {}) {
    if (!state) return true;
    const s = state;
    if (dirty(s)) {
      const ok = await askDiscard();
      if (!ok) return false;
    }
    win.clearTimeout(showTimer);
    win.clearTimeout(hideTimer);
    state = null;
    pop.hidden = true;
    pop.replaceChildren();
    if (focus && s.anchor.isConnected) {
      quiet = true;
      s.anchor.focus();
      quiet = false;
    }
    return true;
  }

  function button(label, onClick, className = 'btn small') {
    const b = doc.createElement('button');
    b.type = 'button';
    b.className = className;
    b.textContent = label;
    b.addEventListener('click', onClick);
    return b;
  }

  function place(anchor) {
    const rect = anchor.getBoundingClientRect();
    const width = pop.offsetWidth || 320;
    pop.style.top = `${Math.round(rect.bottom + 6)}px`;
    pop.style.left = `${Math.max(8, Math.min(Math.round(rect.left), win.innerWidth - width - 8))}px`;
  }

  async function fillBody(s) {
    const slug = getSlug();
    try {
      const n = await api.getNote(slug, s.path);
      if (state !== s) return;
      s.body.innerHTML = n.html || '';
      return;
    } catch {
      /* offline or not cached: fall back to the source text below */
    }
    try {
      const src = await api.getSource(slug, s.path);
      if (state !== s) return;
      s.body.classList.add('cm-plain');
      s.body.textContent = splitFrontmatter(src.text).body.trim();
    } catch {
      if (state === s) s.body.textContent = 'This comment could not be loaded.';
    }
  }

  function canUnlink(anchor) {
    return Boolean(context() && reader?.contains(anchor) && anchor.closest('[data-sl]'));
  }

  async function showView(s) {
    s.ta = null;
    s.body.className = 'cm-body';
    s.body.textContent = '';
    s.actions.replaceChildren(
      button('Edit', () => edit(s)),
      button('Open', async () => { const path = s.path; await close(); openNote(path); }),
      button('Remove link', () => unlink(s)),
      button('Delete comment', () => remove(s), 'btn small danger'),
    );
    s.actions.children[2].hidden = !canUnlink(s.anchor);
    await fillBody(s);
  }

  async function edit(s) {
    let src;
    try {
      src = await api.getSource(getSlug(), s.path);
    } catch (e) {
      console.error('[comment] could not read the comment source', e);
      toast('Could not open the comment for editing.', true);
      return;
    }
    if (state !== s) return;
    const parts = splitFrontmatter(src.text);
    const lead = /^(?:\r?\n)*/.exec(parts.body)[0];
    const ta = doc.createElement('textarea');
    ta.className = 'cm-edit';
    ta.rows = 6;
    ta.setAttribute('aria-label', 'Comment text');
    ta.value = parts.body.slice(lead.length);
    s.ta = ta;
    s.original = ta.value;
    s.pinned = true;
    s.body.className = 'cm-body';
    s.body.replaceChildren(ta);
    s.actions.replaceChildren(
      button('Save', () => save(s, parts, lead, src.sha), 'btn small primary'),
      button('Cancel', async () => {
        if (dirty(s) && !(await askDiscard())) return;
        await showView(s);
      }),
    );
    ta.focus();
  }

  async function save(s, parts, lead, baseSha) {
    const body = s.ta.value;
    const text = parts.head + parts.block + parts.close + lead
      + (body === '' || body.endsWith('\n') ? body : `${body}\n`).replace(/\r?\n/g, parts.eol);
    try {
      const saved = await api.saveNote(getSlug(), s.path, text, { baseSha });
      if (saved?.queued) toast(OFFLINE_TEXT);
      onChange();
    } catch (e) {
      if (e?.status === 409 || e?.status === 412) {
        toast('This comment changed since you opened it. Showing the saved version; your text was not saved.', true);
      } else {
        console.error('[comment] could not save', e);
        toast('Could not save the comment.', true);
        return;
      }
    }
    if (state === s) await showView(s);
  }

  async function unlink(s) {
    const ctx = context();
    const block = s.anchor.closest('[data-sl]');
    if (!ctx || !block) return;
    const same = [...block.querySelectorAll('a.comment')].filter((a) => a.dataset.comment === s.id && a.closest('[data-sl]') === block);
    try {
      const src = await api.getSource(ctx.slug, ctx.path);
      // The line tags belong to the version that was drawn; see highlight-ui.
      if (src.local || (ctx.sha && src.sha !== ctx.sha)) {
        toast(STALE_TEXT, true);
        return;
      }
      const r = planUnlink(src.text, block.getAttribute('data-sl'), s.id, same.indexOf(s.anchor), same.length);
      if (!r.ok) {
        toast('Could not remove the link: the note changed since this page was drawn.', true);
        return;
      }
      const saved = await api.saveNote(ctx.slug, ctx.path, r.text, { baseSha: src.sha });
      await close();
      onChange();
      if (saved?.queued) toast(OFFLINE_TEXT);
      else await refresh();
    } catch (e) {
      console.error('[comment] could not remove the link', e);
      toast('Could not remove the link.', true);
    }
  }

  async function remove(s) {
    const n = [...(reader ?? roots[0]).querySelectorAll('a.comment')].filter((a) => a.dataset.comment === s.id).length;
    const ok = await confirm({
      title: 'Delete comment',
      message: `Move this comment to the trash?\n${n} link${n === 1 ? '' : 's'} to it in this note will keep their text but stop being comments. You can restore it from the trash.`,
      okLabel: 'Delete',
      danger: true,
    });
    if (!ok) return;
    try {
      const res = await api.deleteNote(getSlug(), s.path);
      s.ta = null;
      await close();
      onChange();
      if (res?.queued) toast(OFFLINE_TEXT);
      else {
        toast('Comment moved to the trash.');
        await refresh();
      }
    } catch (e) {
      console.error('[comment] could not delete', e);
      toast('Could not delete the comment.', true);
    }
  }

  /** Show the popup of `anchor`; `pin` keeps it until closed and moves focus into it. */
  async function open(anchor, { pin = false } = {}) {
    const id = anchor.dataset.comment;
    if (!id || !getSlug()) return;
    win.clearTimeout(hideTimer);
    if (state?.anchor === anchor) {
      if (pin) {
        state.pinned = true;
        pop.focus();
      }
      return;
    }
    if (state && !pin && state.pinned) return; // a hover does not replace what the user pinned
    if (!(await close())) return;
    const body = doc.createElement('div');
    const actions = doc.createElement('div');
    actions.className = 'cm-actions';
    const s = { anchor, id, path: anchor.dataset.path, pinned: pin, body, actions, ta: null, original: '' };
    state = s;
    pop.replaceChildren(body, actions);
    pop.hidden = false;
    place(anchor);
    if (pin) pop.focus();
    await showView(s);
  }

  const scheduleClose = () => {
    win.clearTimeout(hideTimer);
    hideTimer = win.setTimeout(() => { if (state && !state.pinned) close(); }, DELAY_MS);
  };
  const anchorOf = (e) => e.target.closest?.('a.comment');

  for (const root of roots) {
    root.addEventListener('mouseover', (e) => {
      const a = anchorOf(e);
      if (!a) return;
      win.clearTimeout(hideTimer);
      if (state?.anchor === a) return;
      win.clearTimeout(showTimer);
      showTimer = win.setTimeout(() => open(a), DELAY_MS);
    }, { signal });
    root.addEventListener('mouseout', (e) => {
      const a = anchorOf(e);
      if (!a || a.contains(e.relatedTarget)) return;
      win.clearTimeout(showTimer);
      if (state?.anchor === a && !pop.contains(e.relatedTarget)) scheduleClose();
    }, { signal });
    root.addEventListener('focusin', (e) => {
      const a = anchorOf(e);
      if (a && !quiet) open(a);
    }, { signal });
    root.addEventListener('focusout', (e) => {
      const a = anchorOf(e);
      if (a && state?.anchor === a && !pop.contains(e.relatedTarget)) scheduleClose();
    }, { signal });
    root.addEventListener('click', (e) => {
      const a = anchorOf(e);
      if (!a || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      win.clearTimeout(showTimer);
      if (state?.anchor === a && state.pinned) close();
      else open(a, { pin: true });
    }, { signal });
  }

  pop.addEventListener('mouseover', () => win.clearTimeout(hideTimer), { signal });
  pop.addEventListener('mouseout', (e) => { if (!pop.contains(e.relatedTarget)) scheduleClose(); }, { signal });
  pop.addEventListener('click', (e) => {
    const a = e.target.closest?.('a.wikilink[data-path]');
    if (!a) return;
    e.preventDefault();
    const path = a.dataset.path;
    close(); // the popup shows a view here, never unsaved text
    openNote(path);
  }, { signal });
  pop.addEventListener('keydown', (e) => {
    if (e.key !== 'Tab') return;
    const list = stops();
    const i = list.indexOf(doc.activeElement);
    const wrap = e.shiftKey ? i <= 0 : i < 0 || i === list.length - 1;
    if (!wrap) return;
    e.preventDefault();
    (e.shiftKey ? list.at(-1) : list[0]).focus();
  }, { signal });
  // Captured: Escape closes the popup and must not also close the note behind it.
  doc.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || !state) return;
    e.stopPropagation();
    close({ focus: true });
  }, { signal, capture: true });
  doc.addEventListener('mousedown', (e) => {
    if (!state || pop.contains(e.target) || state.anchor.contains(e.target) || e.target.closest?.('.modal')) return;
    close();
  }, { signal });

  return {
    open,
    close,
    destroy() {
      ac.abort();
      win.clearTimeout(showTimer);
      win.clearTimeout(hideTimer);
      pop.remove();
    },
  };
}

/** Whether the selected part of `info` holds plain text a comment can wrap. */
function wrappable(info) {
  if (info.selStart < 0) return false;
  for (let i = info.selStart; i < info.selEnd; i += 1) {
    if (!info.skip[i] && !info.link[i] && /\S/.test(info.rendered[i])) return true;
  }
  return false;
}

/**
 * Whether comments may be offered on a note. A comment lives in DIR/_comments, outside a note-level lock, and
 * carries the quoted text and its own text, so a note covered by any content lock (opened or not) gets none (#363).
 * `peek` is the quick answer for showing a button: false until the status is known, then `onOpen` runs so the
 * buttons can be drawn again. `check` asks again at the moment of use and says why on a refusal.
 */
function createLockGate({ api, toast, onOpen, now = Date.now, online = () => globalThis.navigator?.onLine !== false }) {
  const known = new Map(); // "slug\npath" -> {open, at}
  const pending = new Set();
  const keyOf = (ctx) => `${ctx.slug}\n${ctx.path}`;

  async function probe(ctx) {
    let r;
    try {
      r = { open: !(await api.lockStatus(ctx.slug, ctx.path)).locked };
    } catch (e) {
      // Offline, a note that was cached is one that was never behind a lock (locked reads are not kept);
      // online, an answer that cannot be had counts as a lock.
      r = online() ? { open: false, failed: true } : { open: true };
      console.error('[comment] could not read the lock status', e);
    }
    known.set(keyOf(ctx), { open: r.open, at: now() });
    return r;
  }

  return {
    peek(ctx) {
      const k = keyOf(ctx);
      const e = known.get(k);
      if (e && now() - e.at < LOCK_FRESH_MS) return e.open;
      if (!pending.has(k)) {
        pending.add(k);
        probe(ctx).then((r) => { pending.delete(k); if (r.open) onOpen(); });
      }
      return false;
    },
    async check(ctx) {
      const r = await probe(ctx);
      if (!r.open) toast(r.failed ? LOCK_CHECK_TEXT : LOCKED_TEXT, true);
      return r.open;
    },
  };
}

/** The error that stops a save the user has already been told about (see the highlighter). */
const refused = () => Object.assign(new Error('comments refused'), { toasted: true });

const planLink = (text, info, given) => planComment(
  text, info.sl, info.rendered, info.selStart, info.selEnd, given.id, info.skip.map((s, i) => s || info.link[i]),
);

/**
 * Add the "Comment" and "Attach comment" buttons to the highlight popover.
 * Comment: ask for the text, then create `DIR/_comments/ID.md` and only then write the link, so a
 * failed link leaves an orphan comment rather than a link to nothing; cancelling creates nothing.
 * Attach comment: pick an existing comment (orphans first); only the link is written.
 * @param {{addAction: Function}} highlighter
 * @param {{api: {createNote, listComments, lockStatus}, toast: Function, dialog?: Function, mint?: Function}} o
 */
export function registerCommentActions(highlighter, { api, toast, dialog = formDialog, mint = mintId, now, online }) {
  const gate = createLockGate({ api, toast, onOpen: () => highlighter.inspect?.(), now, online });
  const canShow = (info, ctx) => wrappable(info) && !!ctx && gate.peek(ctx);
  const beforeLock = async (given, r, ctx) => { if (!(await gate.check(ctx))) throw refused(); };
  highlighter.addAction({
    label: 'Comment',
    canShow,
    async prepare(info, ctx) {
      if (!(await gate.check(ctx))) return null;
      const quote = info.rendered.slice(info.selStart, info.selEnd).replace(/\s+/g, ' ').trim();
      const v = await dialog({
        title: 'Comment',
        message: `On \u201c${cut(quote, 80)}\u201d`,
        fields: [{ name: 'body', label: 'Comment (Markdown)', type: 'textarea', rows: 6 }],
        okLabel: 'Add comment',
        validate: (values) => (values.body.trim() ? null : 'Write a comment first.'),
      });
      return v ? { id: mint(), body: v.body } : null;
    },
    plan: planLink,
    async beforeSave(given, r, ctx) {
      await beforeLock(given, r, ctx);
      await api.createNote(ctx.slug, commentPathFor(ctx.path, given.id), newCommentText({ id: given.id, quote: r.quote, body: given.body }));
    },
    failure: 'Could not add the comment.',
  });
  highlighter.addAction({
    label: 'Attach comment',
    canShow,
    async prepare(info, ctx) {
      if (!(await gate.check(ctx))) return null;
      let list;
      try {
        list = await api.listComments(ctx.slug);
      } catch (e) {
        console.error('[comment] could not list the comments', e);
        toast('Could not load the comments. They need a connection.', true);
        return null;
      }
      if (!list.length) {
        toast('There are no comments in this notebook yet.');
        return null;
      }
      const sorted = [...list].sort((a, b) => Number(b.orphan) - Number(a.orphan) || a.path.localeCompare(b.path));
      const v = await dialog({
        title: 'Attach comment',
        message: 'Link the selected text to an existing comment. Comments that no text links to are listed first.',
        fields: [{
          name: 'id',
          label: 'Comment',
          type: 'select',
          options: sorted.map((c) => ({ value: c.id, label: `${c.orphan ? '(not linked) ' : ''}${c.title || c.id}` })),
        }],
        okLabel: 'Attach',
      });
      return v ? { id: v.id } : null;
    },
    plan: planLink,
    beforeSave: beforeLock,
    failure: 'Could not attach the comment.',
  });
}
