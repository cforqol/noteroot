/**
 * The PDF reader pane (#364) in the page: the frame, the divider and the
 * "Open beside note" button on a PDF embed. The rules are in pdf-pane.js.
 */

import { pdfSrc, layoutFor, clampFraction, fractionAt, tracks, createPdfPrefs, STEP, MIN_FRACTION, MAX_FRACTION } from './pdf-pane.js';

export function createPdfPane({
  content, pane, frame, title, closeBtn, divider, getSlug, onOpen, onClose,
  prefs = createPdfPrefs(), win = window,
}) {
  let doc = null;
  let fraction = prefs.fraction();

  const isOpen = () => doc !== null;

  function applyLayout() {
    if (!doc) return;
    const layout = layoutFor(win.innerWidth);
    const t = tracks(fraction);
    content.dataset.pdfLayout = layout;
    divider.setAttribute('aria-orientation', layout === 'side' ? 'vertical' : 'horizontal');
    divider.setAttribute('aria-valuenow', String(Math.round(fraction * 100)));
    if (layout === 'side') {
      content.style.gridTemplateColumns = `minmax(0, ${t.note}fr) minmax(0, ${t.pdf}fr)`;
      content.style.gridTemplateRows = 'auto minmax(0, 1fr)';
    } else {
      content.style.gridTemplateColumns = 'minmax(0, 1fr)';
      content.style.gridTemplateRows = `auto minmax(0, ${t.note}fr) minmax(0, ${t.pdf}fr)`;
    }
  }

  function clearLayout() {
    content.style.gridTemplateColumns = '';
    content.style.gridTemplateRows = '';
    delete content.dataset.pdfLayout;
  }

  /** Show `src` (a notebook resource path) in the pane. Returns false for anything else. */
  function open(src, name = '') {
    const slug = getSlug();
    const clean = pdfSrc(src, slug, win.location.href);
    if (!clean) return false;
    if (!doc) onOpen?.();
    doc = { src: clean, title: name };
    title.textContent = name || 'PDF';
    frame.title = name ? `PDF: ${name}` : 'PDF';
    frame.setAttribute('referrerpolicy', 'no-referrer');
    if (frame.getAttribute('src') !== clean) frame.setAttribute('src', clean);
    pane.hidden = false;
    content.classList.add('pdf-on');
    applyLayout();
    prefs.setOpened(slug, doc);
    return true;
  }

  /** Close the pane. `forget` false keeps the remembered document (a notebook switch). */
  function close({ forget = true } = {}) {
    if (!doc) return;
    const slug = getSlug();
    doc = null;
    frame.removeAttribute('src');
    pane.hidden = true;
    content.classList.remove('pdf-on');
    clearLayout();
    if (forget && slug) prefs.setOpened(slug, null);
    onClose?.();
  }

  /** On entering a notebook: reopen what was open in it. */
  function restore() {
    const slug = getSlug();
    const saved = slug ? prefs.opened(slug) : null;
    if (saved) open(saved.src, saved.title);
  }

  function setFraction(f) {
    fraction = clampFraction(f);
    applyLayout();
    prefs.setFraction(fraction);
  }

  function onPointerDown(e) {
    e.preventDefault();
    divider.setPointerCapture?.(e.pointerId);
    frame.style.pointerEvents = 'none'; // the frame would swallow the drag
    const move = (ev) => {
      const r = content.getBoundingClientRect();
      const side = content.dataset.pdfLayout === 'side';
      if (side) {
        // the note panel reserves room on the right: the grid is what is left
        const cs = win.getComputedStyle(content);
        const l = parseFloat(cs.paddingLeft) || 0;
        const rt = parseFloat(cs.paddingRight) || 0;
        setFraction(fractionAt(ev.clientX, r.left + l, r.width - l - rt));
      } else {
        // the note bar is an auto row above the two shared rows
        const bar = content.querySelector('#note-bar');
        const off = bar && !bar.hidden ? bar.getBoundingClientRect().height : 0;
        setFraction(fractionAt(ev.clientY, r.top + off, r.height - off));
      }
    };
    const up = () => {
      frame.style.pointerEvents = '';
      divider.removeEventListener('pointermove', move);
      divider.removeEventListener('pointerup', up);
      divider.removeEventListener('pointercancel', up);
      divider.removeEventListener('lostpointercapture', up);
    };
    divider.addEventListener('pointermove', move);
    divider.addEventListener('pointerup', up);
    divider.addEventListener('pointercancel', up);
    divider.addEventListener('lostpointercapture', up);
  }

  function onKeyDown(e) {
    const side = content.dataset.pdfLayout === 'side';
    const grow = side ? 'ArrowLeft' : 'ArrowUp';
    const shrink = side ? 'ArrowRight' : 'ArrowDown';
    if (e.key === grow) setFraction(fraction + STEP);
    else if (e.key === shrink) setFraction(fraction - STEP);
    else if (e.key === 'Home') setFraction(MIN_FRACTION);
    else if (e.key === 'End') setFraction(MAX_FRACTION);
    else return;
    e.preventDefault();
  }

  divider.addEventListener('pointerdown', onPointerDown);
  divider.addEventListener('keydown', onKeyDown);
  divider.addEventListener('pointerdown', () => divider.focus());
  closeBtn.addEventListener('click', () => close());
  win.addEventListener('resize', applyLayout);

  /** Add "Open beside note" to each PDF embed in a rendered note. */
  function decorate(container) {
    for (const f of container.querySelectorAll('iframe.embed-pdf')) {
      const fb = f.nextElementSibling?.classList.contains('embed-pdf-fallback') ? f.nextElementSibling : f;
      if (fb.nextElementSibling?.classList.contains('embed-pdf-open')) continue;
      const src = pdfSrc(f.getAttribute('src'), getSlug(), win.location.href);
      if (!src) continue;
      const btn = container.ownerDocument.createElement('button');
      btn.type = 'button';
      btn.className = 'btn small embed-pdf-open';
      btn.textContent = 'Open beside note';
      btn.addEventListener('click', () => open(src, f.getAttribute('title') || ''));
      fb.after(btn);
    }
  }

  return { open, close, restore, decorate, isOpen, setFraction, fraction: () => fraction };
}
