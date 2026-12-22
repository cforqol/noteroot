/**
 * The reader's highlight control (#362): a small popover next to a selection with
 * "Highlight" and "Remove highlight", and the click on an existing highlight. The
 * string work is in highlight.js; this reads the DOM, asks for the source, saves
 * it through the normal save path and refreshes the reader.
 */

import { planHighlight, planRemove } from './highlight.js';

const NESTED = '[data-sl]';

/** The text nodes that belong to `block` itself: not those of blocks nested in it (a list item inside an item). */
export function ownTextNodes(block, doc = block.ownerDocument) {
  const out = [];
  const walker = doc.createTreeWalker(block, 4 /* SHOW_TEXT */);
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const nested = n.parentElement?.closest(NESTED);
    // The fold caret of a heading is interface, not note text.
    if (nested === block && !n.parentElement.closest('button')) out.push(n);
  }
  return out;
}

/** The marks that belong to `block` itself, in document order. */
export function ownMarks(block) {
  return [...block.querySelectorAll('mark')].filter((m) => m.closest(NESTED) === block);
}

const blockOfNode = (node, root) => {
  const el = node.nodeType === 1 ? node : node.parentElement;
  const block = el?.closest(NESTED);
  return block && root.contains(block) ? block : null;
};

/** Nothing but whitespace and a heading's fold caret (a button, not note text) is inside the range. */
const blank = (range) => range.toString().replace(/[\u25B8\u25BE]/g, '').trim() === '';

/**
 * The one block a range belongs to. A triple click ends at the start of the next block and a drag can start
 * at the end of the previous one: when nothing but whitespace lies outside the block, it is that block's.
 */
function selectionBlock(range, root) {
  const a = blockOfNode(range.startContainer, root);
  const b = blockOfNode(range.endContainer, root);
  if (a && a === b) return a;
  const doc = range.startContainer.ownerDocument;
  const last = a ? ownTextNodes(a).at(-1) : null;
  if (last) {
    const tail = doc.createRange();
    tail.setStart(last, last.data.length);
    // an end outside the reader (a triple click runs on into what follows it) counts as the reader's end
    if (root.contains(range.endContainer)) tail.setEnd(range.endContainer, range.endOffset);
    else tail.setEnd(root, root.childNodes.length);
    if (blank(tail)) return a;
  }
  const first = b ? ownTextNodes(b)[0] : null;
  if (first) {
    const head = doc.createRange();
    if (root.contains(range.startContainer)) head.setStart(range.startContainer, range.startOffset);
    else head.setStart(root, 0);
    head.setEnd(first, 0);
    if (blank(head)) return b;
  }
  return null;
}

/**
 * What a selection (or a click on a mark) amounts to inside one block, or null.
 * @returns {{block: Element, sl: string, rendered: string, skip: boolean[], link: boolean[], selStart: number, selEnd: number,
 *   marks: number[], markCount: number}|null}
 */
export function describeSelection(range, root, { mark = null } = {}) {
  const block = selectionBlock(range, root);
  if (!block) return null;
  const texts = ownTextNodes(block);
  const allMarks = ownMarks(block);
  let rendered = '';
  const skip = [];
  const link = [];
  let selStart = -1;
  let selEnd = -1;
  for (const node of texts) {
    const len = node.data.length;
    const code = Boolean(node.parentElement.closest('code'));
    const inMark = Boolean(node.parentElement.closest('mark'));
    const inLink = Boolean(node.parentElement.closest('a'));
    let from = 0;
    let to = 0;
    if (range.intersectsNode(node)) {
      from = range.startContainer === node ? range.startOffset : 0;
      to = range.endContainer === node ? range.endOffset : len;
    }
    for (let i = 0; i < len; i += 1) {
      const at = rendered.length + i;
      skip[at] = code || inMark;
      link[at] = inLink;
      if (i >= from && i < to) {
        if (selStart < 0) selStart = at;
        selEnd = at + 1;
      }
    }
    rendered += node.data;
  }
  const marks = [];
  if (mark) {
    const i = allMarks.indexOf(mark);
    if (i >= 0) marks.push(i);
  } else {
    allMarks.forEach((m, i) => { if (range.intersectsNode(m)) marks.push(i); });
  }
  if (selStart < 0 && !marks.length) return null;
  return { block, sl: block.getAttribute('data-sl'), rendered, skip, link, selStart, selEnd, marks, markCount: allMarks.length };
}

const MESSAGES = {
  place: 'Could not place the highlight here: the note changed, or the text is not plain enough. Select inside one paragraph.',
  nothing: 'Nothing to highlight in that selection.',
  syntax: 'Select whole words: a highlight cannot start or end on punctuation there.',
  stale: 'The note changed since this page was drawn. Reload it (the reload button) and select again.',
};

/**
 * @param {object} o
 * @param {Element} o.root  the reader element
 * @param {() => ({slug: string, path: string, sha?: string}|null)} o.context  the open note, or null when it cannot be edited
 *   here; `sha` is the version the reader was drawn from
 * @param {(slug, path) => Promise<{text: string, sha: string}>} o.readSource
 * @param {(slug, path, text, opts) => Promise<{queued?: boolean}>} o.saveSource
 * @param {() => Promise<void>} o.refresh  draw the reader again after a saved change
 * @param {(msg: string, isError?: boolean) => void} o.toast
 */
export function createHighlighter({ root, context, readSource, saveSource, refresh, toast, win = window, doc = root.ownerDocument }) {
  const pop = doc.createElement('div');
  pop.className = 'hl-pop';
  pop.hidden = true;
  pop.setAttribute('role', 'toolbar');
  pop.setAttribute('aria-label', 'Highlight');
  const add = doc.createElement('button');
  add.type = 'button';
  add.className = 'btn';
  add.textContent = 'Highlight';
  const del = doc.createElement('button');
  del.type = 'button';
  del.className = 'btn';
  del.textContent = 'Remove highlight';
  pop.append(add, del);
  doc.body.append(pop);
  let current = null; // what the popover would act on
  let timer = null;
  let busy = false;
  const actions = []; // buttons added by addAction: {button, spec}

  const hide = () => { pop.hidden = true; current = null; };

  function show(info, rect) {
    current = info;
    const canAdd = info.selStart >= 0 && info.skip.slice(info.selStart, info.selEnd).some((s) => !s)
      && /\S/.test(info.rendered.slice(info.selStart, info.selEnd));
    add.hidden = !canAdd;
    del.hidden = !info.marks.length;
    for (const a of actions) a.button.hidden = !a.spec.canShow(info, context());
    if (add.hidden && del.hidden && actions.every((a) => a.button.hidden)) { hide(); return; }
    pop.hidden = false;
    const coarse = win.matchMedia?.('(pointer: coarse)').matches;
    const height = pop.offsetHeight || 36;
    const top = coarse ? rect.bottom + 10 : Math.max(4, rect.top - height - 6);
    pop.style.top = `${Math.round(top)}px`;
    pop.style.left = `${Math.max(4, Math.round(rect.left))}px`;
  }

  function inspectSelection() {
    const sel = win.getSelection?.();
    if (!sel || sel.rangeCount === 0 || sel.isCollapsed || !context()) { if (!current?.fromClick) hide(); return; }
    const range = sel.getRangeAt(0);
    // A triple click can end in the element after the reader: a range with an end inside it is the reader's.
    if (!root.contains(range.startContainer) && !root.contains(range.endContainer)) { hide(); return; }
    const info = describeSelection(range, root);
    if (!info) { hide(); return; }
    show(info, range.getBoundingClientRect());
  }

  async function act(plan, { prepare, beforeSave, failure } = {}) {
    const ctx = context();
    if (!ctx || busy || !current) return;
    busy = true;
    const info = current;
    try {
      let given;
      if (prepare) {
        given = await prepare(info, ctx);
        if (given === null) return; // cancelled: nothing is read, created or saved
      }
      const src = await readSource(ctx.slug, ctx.path);
      const { text, sha } = src;
      // The line tags belong to the version that was drawn: another text (an unsynced local edit, a newer
      // version) could line up with them by chance and put the mark in the wrong place.
      if (src.local || (ctx.sha && sha !== ctx.sha)) {
        toast(MESSAGES.stale, true);
        return;
      }
      const r = plan(text, info, given);
      if (!r.ok) {
        toast(MESSAGES[r.reason] ?? MESSAGES.place, true);
        return;
      }
      if (beforeSave) await beforeSave(given, r, ctx);
      const saved = await saveSource(ctx.slug, ctx.path, r.text, { baseSha: sha });
      win.getSelection?.()?.removeAllRanges();
      hide();
      if (saved?.queued) toast('Saved on this device; it will sync when you are back online.');
      else await refresh();
    } catch (e) {
      if (e?.toasted) return; // the action has already told the user why
      console.error('[highlight] could not save', e);
      toast(failure ?? 'Could not save the highlight.', true);
    } finally {
      busy = false;
    }
  }

  // The buttons must not take the selection away before they are used.
  for (const b of [add, del]) b.addEventListener('mousedown', (e) => e.preventDefault());
  add.addEventListener('click', () => act((text, i) => planHighlight(text, i.sl, i.rendered, i.selStart, i.selEnd, i.skip)));
  del.addEventListener('click', () => act((text, i) => planRemove(text, i.sl, i.markCount, i.marks)));

  /**
   * Add a button to this popover (no second popover): shown when `canShow(info, ctx)`; pressed, it runs
   * `prepare(info, ctx)` (null cancels), then plans on the source it reads, `beforeSave(given, plan, ctx)`
   * (an error with `toasted` set stops quietly) and saves the planned text with the same stale-version guard as Highlight.
   */
  function addAction(spec) {
    const button = doc.createElement('button');
    button.type = 'button';
    button.className = 'btn';
    button.textContent = spec.label;
    button.hidden = true;
    button.addEventListener('mousedown', (e) => e.preventDefault());
    button.addEventListener('click', () => act(spec.plan, spec));
    pop.append(button);
    actions.push({ button, spec });
  }

  doc.addEventListener('selectionchange', () => {
    win.clearTimeout(timer);
    timer = win.setTimeout(inspectSelection, 120);
  });
  root.addEventListener('click', (e) => {
    const m = e.target.closest?.('mark');
    if (!m || !root.contains(m) || !context()) return;
    const sel = win.getSelection?.();
    if (sel && !sel.isCollapsed) return; // a selection has its own popover
    const range = doc.createRange();
    range.selectNodeContents(m);
    const info = describeSelection(range, root, { mark: m });
    if (!info) return;
    info.selStart = -1; // a click removes, it does not add
    show(info, m.getBoundingClientRect());
    if (current) current.fromClick = true;
  });
  doc.addEventListener('mousedown', (e) => {
    if (!pop.contains(e.target) && !e.target.closest?.('mark')) hide();
  });

  return { hide, element: pop, inspect: inspectSelection, addAction };
}
