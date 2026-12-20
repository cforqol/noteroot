/**
 * Auto-scroll while reading (#299): the note scrolls down by itself at a
 * speed the reader chose, for hands-free reading.
 *
 * It stops on its own when the reader takes over (wheel, touch, a key that
 * scrolls, a drag of the scrollbar, any scroll the loop did not make), at the
 * end of the note, when the page is hidden, and when told to (another note,
 * the editor). The position is advanced with fractional pixels so slow speeds
 * do not stall on integer scrollTop.
 */

export const SPEEDS = ['15', '30', '60', '120']; // pixels per second
export const DEFAULT_SPEED = '30';

const TAKEOVER_EVENTS = ['wheel', 'touchstart', 'pointerdown', 'keydown'];
const SCROLL_KEYS = new Set(['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End', ' ']);
const DRIFT_PX = 2; // a scroll position this far from the loop's own means someone else moved it

/**
 * @param {object} o
 * @param {HTMLElement} o.el                 the scrolling element
 * @param {() => string|number} o.getSpeed   pixels per second, read every frame
 * @param {(running:boolean, why?:string) => void} [o.onChange]
 * @param {(cb:FrameRequestCallback) => number} [o.raf]
 * @param {(id:number) => void} [o.caf]
 * @param {() => number} [o.now]
 * @param {Document} [o.doc]
 */
export function createAutoscroll({
  el, getSpeed, onChange = () => {},
  raf = (cb) => requestAnimationFrame(cb), caf = (id) => cancelAnimationFrame(id),
  now = () => performance.now(), doc = el.ownerDocument,
}) {
  let handle = null;
  let active = false;
  let last = 0;
  let pos = 0; // the loop's own idea of scrollTop, fractional

  const atEnd = () => el.scrollTop + el.clientHeight >= el.scrollHeight - 1;

  function frame() {
    handle = null;
    if (!active) return undefined;
    const t = now();
    const dt = Math.min(t - last, 100) / 1000; // a long pause (tab in background) must not jump
    last = t;
    if (Math.abs(el.scrollTop - pos) > DRIFT_PX) return stop('reader');
    const speed = Number(getSpeed());
    pos += (Number.isFinite(speed) && speed > 0 ? speed : Number(DEFAULT_SPEED)) * dt;
    el.scrollTop = pos;
    pos = Math.max(pos, el.scrollTop); // the browser clamps at the end
    if (atEnd()) return stop('end');
    handle = raf(frame);
    return undefined;
  }

  const onTakeover = (e) => {
    if (e.type === 'keydown') {
      if (!SCROLL_KEYS.has(e.key)) return;
      // Space on a button or field activates it (the Scroll button itself
      // stops us on its click); it is not a scroll.
      if (e.key === ' ' && e.target?.closest?.('button, input, textarea, select, a, [role="button"]')) return;
    }
    stop('reader');
  };
  const onHidden = () => { if (doc.hidden) stop('hidden'); };

  function start() {
    if (active) return false;
    if (atEnd()) return false; // nothing to scroll
    pos = el.scrollTop;
    last = now();
    for (const ev of TAKEOVER_EVENTS) el.addEventListener(ev, onTakeover, { passive: true });
    doc.addEventListener('keydown', onTakeover);
    doc.addEventListener('visibilitychange', onHidden);
    active = true;
    handle = raf(frame);
    onChange(true);
    return true;
  }

  function running() {
    return active;
  }

  function stop(why = 'stopped') {
    if (!active) return false;
    active = false;
    if (handle !== null) caf(handle);
    handle = null;
    for (const ev of TAKEOVER_EVENTS) el.removeEventListener(ev, onTakeover);
    doc.removeEventListener('keydown', onTakeover);
    doc.removeEventListener('visibilitychange', onHidden);
    onChange(false, why);
    return true;
  }

  return {
    start,
    stop,
    running,
    toggle() { return running() ? (stop('toggle'), false) : start(); },
  };
}
