/** @jest-environment jsdom */
import {
  pdfSrc, layoutFor, clampFraction, fractionAt, tracks, createPdfPrefs,
  DEFAULT_FRACTION, MIN_FRACTION, MAX_FRACTION,
} from '../../lib/pdf-pane.js';
import { createPdfPane } from '../../lib/pdf-pane-ui.js';

const SHA = 'a'.repeat(64);
const SRC = `/n/work/resources/${SHA}`;

function memStorage(initial = {}) {
  const m = new Map(Object.entries(initial));
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, v), m };
}

describe('pdfSrc', () => {
  test('accepts the notebook\'s own resource, absolute or relative', () => {
    expect(pdfSrc(SRC, 'work')).toBe(SRC);
    expect(pdfSrc(`http://localhost${SRC}`, 'work')).toBe(SRC);
  });
  test.each([
    ['another notebook', `/n/other/resources/${SHA}`],
    ['another origin', `http://evil.example${SRC}`],
    ['a page of the app', '/n/work/notes/a.md'],
    ['a short hash', '/n/work/resources/abc'],
    ['a javascript url', 'javascript:alert(1)'],
    ['a data url', 'data:application/pdf;base64,AAAA'],
    ['a non-string', null],
  ])('rejects %s', (_n, href) => {
    expect(pdfSrc(href, 'work')).toBeNull();
  });
  test('rejects without a notebook and with an unparseable base', () => {
    expect(pdfSrc(SRC, null)).toBeNull();
    expect(pdfSrc('http://[bad', 'work')).toBeNull();
  });
});

describe('layout and divider', () => {
  test('side on wide screens, stack on phones', () => {
    expect(layoutFor(1280)).toBe('side');
    expect(layoutFor(721)).toBe('side');
    expect(layoutFor(720)).toBe('stack');
    expect(layoutFor(390)).toBe('stack');
  });
  test('clampFraction keeps the limits and defaults junk', () => {
    expect(clampFraction(0.01)).toBe(MIN_FRACTION);
    expect(clampFraction(5)).toBe(MAX_FRACTION);
    expect(clampFraction('x')).toBe(DEFAULT_FRACTION);
    expect(clampFraction(0.4)).toBe(0.4);
  });
  test('fractionAt measures the PDF share from the far edge', () => {
    expect(fractionAt(500, 0, 1000)).toBe(0.5);
    expect(fractionAt(250, 0, 1000)).toBe(0.75);
    expect(fractionAt(990, 0, 1000)).toBe(MIN_FRACTION);
    expect(fractionAt(10, 0, 0)).toBe(DEFAULT_FRACTION);
  });
  test('tracks add up to one', () => {
    expect(tracks(0.25)).toEqual({ note: 75, pdf: 25 });
    expect(tracks(9)).toEqual({ note: 20, pdf: 80 });
  });
});

describe('prefs', () => {
  test('remembers the divider and one document per notebook', () => {
    const st = memStorage();
    const p = createPdfPrefs(st);
    expect(p.fraction()).toBe(DEFAULT_FRACTION);
    p.setFraction(0.3);
    p.setOpened('work', { src: SRC, title: 'Manual' });
    p.setOpened('home', { src: `/n/home/resources/${SHA}`, title: '' });
    const q = createPdfPrefs(st);
    expect(q.fraction()).toBe(0.3);
    expect(q.opened('work')).toEqual({ src: SRC, title: '' });
    p.setOpened('work', null);
    expect(createPdfPrefs(st).opened('work')).toBeNull();
    expect(createPdfPrefs(st).opened('home')).not.toBeNull();
  });
  test('uses the browser storage by default, and survives it throwing', () => {
    createPdfPrefs().setFraction(0.35);
    expect(createPdfPrefs().fraction()).toBe(0.35);
    localStorage.removeItem('nr.pdfPane');
    const desc = Object.getOwnPropertyDescriptor(globalThis, 'localStorage');
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, get() { throw new Error('denied'); } });
    try {
      expect(createPdfPrefs().fraction()).toBe(DEFAULT_FRACTION);
    } finally {
      if (desc) Object.defineProperty(globalThis, 'localStorage', desc);
    }
  });
  test('a tampered record is not trusted', () => {
    const st = memStorage({ 'nr.pdfPane': JSON.stringify({ docs: { work: { src: 'https://evil.example/x.pdf' } } }) });
    expect(createPdfPrefs(st).opened('work')).toBeNull();
  });
  test('corrupt, missing or throwing storage degrades quietly', () => {
    expect(createPdfPrefs(memStorage({ 'nr.pdfPane': '{{' })).fraction()).toBe(DEFAULT_FRACTION);
    expect(createPdfPrefs(memStorage({ 'nr.pdfPane': '[1]' })).opened('w')).toBeNull();
    expect(createPdfPrefs(null).fraction()).toBe(DEFAULT_FRACTION);
    const bad = { getItem: () => { throw new Error('x'); }, setItem: () => { throw new Error('x'); } };
    const p = createPdfPrefs(bad);
    expect(() => p.setFraction(0.4)).not.toThrow();
    expect(p.opened('w')).toBeNull();
  });
  test('only the path is stored, never the file name', () => {
    const st = memStorage();
    const p = createPdfPrefs(st);
    p.setOpened('work', { src: SRC, title: 'secret-plans.pdf' });
    expect(st.getItem('nr.pdfPane')).not.toContain('secret-plans');
    st.setItem('nr.pdfPane', JSON.stringify({ docs: 'x' }));
    p.setOpened('work', { src: SRC });
    expect(p.opened('work')).toEqual({ src: SRC, title: '' });
  });
  test('clear forgets the documents and keeps the divider', () => {
    const st = memStorage();
    const p = createPdfPrefs(st);
    p.setFraction(0.3);
    p.setOpened('work', { src: SRC });
    p.clear();
    expect(p.opened('work')).toBeNull();
    expect(p.fraction()).toBe(0.3);
  });
});

function setup({ width = 1200, slug = 'work', padRight = '0px' } = {}) {
  document.body.innerHTML = `
    <div id="content"><div id="note"></div>
    <section id="pdf-pane" hidden>
      <div id="pdf-divider"></div><span id="pdf-title"></span><button id="pdf-close"></button><iframe id="pdf-frame"></iframe>
    </section></div>`;
  const win = { getComputedStyle: () => ({ paddingLeft: '0px', paddingRight: padRight }), innerWidth: width, location: { href: 'http://localhost/' }, addEventListener: (t, f) => { win.onResize = f; } };
  const st = memStorage();
  const calls = { open: 0, close: 0 };
  const state = { slug };
  const el = (id) => document.getElementById(id);
  const pane = createPdfPane({
    content: el('content'), pane: el('pdf-pane'), frame: el('pdf-frame'), title: el('pdf-title'),
    closeBtn: el('pdf-close'), divider: el('pdf-divider'),
    getSlug: () => state.slug, onOpen: () => calls.open++, onClose: () => calls.close++,
    prefs: createPdfPrefs(st), win,
  });
  return { pane, win, st, calls, state, el };
}

describe('pdf pane in the page', () => {
  test('opens beside the note on a wide screen and remembers the document', () => {
    const { pane, el, st, calls } = setup();
    expect(pane.open('javascript:alert(1)')).toBe(false);
    expect(pane.open('/n/other/resources/' + SHA)).toBe(false);
    expect(el('pdf-pane').hidden).toBe(true);
    expect(pane.open(SRC, 'Manual')).toBe(true);
    expect(pane.isOpen()).toBe(true);
    expect(calls.open).toBe(1);
    expect(el('pdf-frame').getAttribute('src')).toBe(SRC);
    expect(el('pdf-frame').getAttribute('referrerpolicy')).toBe('no-referrer');
    expect(el('pdf-frame').hasAttribute('sandbox')).toBe(false);
    expect(el('pdf-title').textContent).toBe('Manual');
    expect(el('content').classList.contains('pdf-on')).toBe(true);
    expect(el('content').dataset.pdfLayout).toBe('side');
    expect(el('content').style.gridTemplateColumns).toBe('minmax(0, 50fr) minmax(0, 50fr)');
    expect(JSON.parse(st.getItem('nr.pdfPane')).docs.work.src).toBe(SRC);
    pane.open(SRC);
    expect(calls.open).toBe(1);
    expect(el('pdf-title').textContent).toBe('PDF');
  });

  test('stacks below the note on a phone and follows a resize', () => {
    const { pane, el, win } = setup({ width: 390 });
    pane.open(SRC, 'M');
    expect(el('content').dataset.pdfLayout).toBe('stack');
    expect(el('content').style.gridTemplateRows).toBe('auto minmax(0, 50fr) minmax(0, 50fr)');
    expect(el('pdf-divider').getAttribute('aria-orientation')).toBe('horizontal');
    win.innerWidth = 1000;
    win.onResize();
    expect(el('content').dataset.pdfLayout).toBe('side');
    expect(el('pdf-divider').getAttribute('aria-orientation')).toBe('vertical');
  });

  test('resize without an open document does nothing', () => {
    const { win, el } = setup();
    win.onResize();
    expect(el('content').dataset.pdfLayout).toBeUndefined();
  });

  test('close empties the frame, forgets the document, and keeps it for a notebook switch', () => {
    const { pane, el, st, calls } = setup();
    pane.close();
    expect(calls.close).toBe(0);
    pane.open(SRC);
    el('pdf-close').click();
    expect(pane.isOpen()).toBe(false);
    expect(el('pdf-frame').hasAttribute('src')).toBe(false);
    expect(el('pdf-pane').hidden).toBe(true);
    expect(el('content').style.gridTemplateColumns).toBe('');
    expect(createPdfPrefs(st).opened('work')).toBeNull();
    expect(calls.close).toBe(1);
    pane.open(SRC);
    pane.close({ forget: false });
    expect(createPdfPrefs(st).opened('work')).not.toBeNull();
  });

  test('restore reopens the remembered document of the notebook', () => {
    const { pane, el, state } = setup();
    pane.open(SRC, 'Manual');
    pane.close({ forget: false });
    pane.restore();
    expect(el('pdf-title').textContent).toBe('PDF');
    pane.close({ forget: false });
    state.slug = 'home';
    pane.restore();
    expect(pane.isOpen()).toBe(false);
    state.slug = null;
    pane.restore();
    expect(pane.isOpen()).toBe(false);
  });

  test('the divider moves with the keyboard inside the limits and is remembered', () => {
    const { pane, el, st } = setup();
    pane.open(SRC);
    const d = el('pdf-divider');
    const key = (k) => { const e = new KeyboardEvent('keydown', { key: k, cancelable: true }); d.dispatchEvent(e); return e; };
    expect(key('ArrowLeft').defaultPrevented).toBe(true);
    expect(pane.fraction()).toBeCloseTo(0.55);
    key('ArrowRight'); key('ArrowRight');
    expect(pane.fraction()).toBeCloseTo(0.45);
    expect(key('a').defaultPrevented).toBe(false);
    key('Home');
    expect(pane.fraction()).toBe(MIN_FRACTION);
    key('End');
    expect(pane.fraction()).toBe(MAX_FRACTION);
    key('Home');
    for (let i = 0; i < 20; i++) key('ArrowRight');
    expect(pane.fraction()).toBe(MIN_FRACTION);
    expect(createPdfPrefs(st).fraction()).toBe(MIN_FRACTION);
    expect(d.getAttribute('aria-valuenow')).toBe('20');
  });

  test('stacked, up grows the PDF and down shrinks it', () => {
    const { pane, el } = setup({ width: 400 });
    pane.open(SRC);
    const d = el('pdf-divider');
    d.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', cancelable: true }));
    expect(pane.fraction()).toBeCloseTo(0.55);
    d.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', cancelable: true }));
    expect(pane.fraction()).toBeCloseTo(0.5);
  });

  test('dragging the divider sets the share and releases the frame', () => {
    const { pane, el } = setup();
    pane.open(SRC);
    const content = el('content');
    content.getBoundingClientRect = () => ({ left: 0, top: 0, width: 1000, height: 800 });
    const d = el('pdf-divider');
    d.setPointerCapture = () => {};
    const ev = (type, init) => { const e = new Event(type, { cancelable: true }); Object.assign(e, init); d.dispatchEvent(e); return e; };
    ev('pointerdown', { pointerId: 1 });
    expect(el('pdf-frame').style.pointerEvents).toBe('none');
    ev('pointermove', { clientX: 700, clientY: 0 });
    expect(pane.fraction()).toBeCloseTo(0.3);
    ev('pointerup', {});
    expect(el('pdf-frame').style.pointerEvents).toBe('');
    ev('pointermove', { clientX: 100, clientY: 0 });
    expect(pane.fraction()).toBeCloseTo(0.3);
  });

  test('a lost pointer capture ends the drag; the reserved side panel is left out of the maths', () => {
    const { pane, el } = setup({ padRight: '200px' });
    pane.open(SRC);
    el('content').getBoundingClientRect = () => ({ left: 0, top: 0, width: 1000, height: 800 });
    const d = el('pdf-divider');
    const ev = (type, init) => { const e = new Event(type, { cancelable: true }); Object.assign(e, init); d.dispatchEvent(e); };
    ev('pointerdown', { pointerId: 1 });
    ev('pointermove', { clientX: 400, clientY: 0 });
    expect(pane.fraction()).toBeCloseTo(0.5);
    ev('lostpointercapture', {});
    expect(el('pdf-frame').style.pointerEvents).toBe('');
  });

  test('dragging when stacked uses the vertical position; no pointer capture is fine', () => {
    const { pane, el } = setup({ width: 400 });
    pane.open(SRC);
    el('content').getBoundingClientRect = () => ({ left: 0, top: 100, width: 400, height: 1000 });
    const d = el('pdf-divider');
    const ev = (type, init) => { const e = new Event(type, { cancelable: true }); Object.assign(e, init); d.dispatchEvent(e); };
    ev('pointerdown', { pointerId: 1 });
    ev('pointermove', { clientX: 0, clientY: 400 });
    expect(pane.fraction()).toBeCloseTo(0.7);
    ev('pointercancel', {});
    expect(el('pdf-frame').style.pointerEvents).toBe('');
  });

  test('decorate adds one button per PDF embed after its fallback and opens it', () => {
    const { pane, el, calls } = setup();
    el('note').innerHTML = `<iframe class="embed-pdf" src="${SRC}" title="Manual"></iframe><div class="embed-pdf-fallback">x</div>
      <iframe class="embed-pdf" src="https://evil.example/x.pdf"></iframe>
      <iframe class="embed-pdf" src="${SRC}"></iframe>`;
    pane.decorate(el('note'));
    pane.decorate(el('note'));
    const btns = el('note').querySelectorAll('.embed-pdf-open');
    expect(btns).toHaveLength(2);
    expect(btns[0].previousElementSibling.className).toBe('embed-pdf-fallback');
    btns[0].click();
    expect(el('pdf-title').textContent).toBe('Manual');
    btns[1].click();
    expect(el('pdf-title').textContent).toBe('PDF');
    expect(calls.open).toBe(1);
  });
});
