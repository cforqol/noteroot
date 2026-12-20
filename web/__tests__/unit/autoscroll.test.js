/**
 * Auto-scroll while reading (#299).
 */
import { jest } from '@jest/globals';
import { createAutoscroll, SPEEDS, DEFAULT_SPEED } from '../../lib/autoscroll.js';

function setup({ height = 1000, view = 200, speed = 60 } = {}) {
  let top = 0;
  const listeners = new Map();
  const el = {
    clientHeight: view,
    scrollHeight: height,
    get scrollTop() { return top; },
    // like a browser: integer positions, clamped to the content
    set scrollTop(v) { top = Math.max(0, Math.min(Math.round(v), height - view)); },
    addEventListener: (ev, fn) => listeners.set(ev, fn),
    removeEventListener: (ev) => listeners.delete(ev),
  };
  const docListeners = new Map();
  const doc = {
    hidden: false,
    addEventListener: (ev, fn) => docListeners.set(ev, fn),
    removeEventListener: (ev) => docListeners.delete(ev),
  };
  el.ownerDocument = doc;
  let t = 0;
  let queued = null;
  const changes = [];
  const speedRef = { v: speed };
  const a = createAutoscroll({
    el, doc,
    getSpeed: () => speedRef.v,
    onChange: (running, why) => changes.push([running, why]),
    raf: (cb) => { queued = cb; return 1; },
    caf: () => { queued = null; },
    now: () => t,
  });
  const tick = (ms) => { t += ms; const cb = queued; queued = null; cb?.(); };
  return { a, el, doc, listeners, docListeners, changes, tick, speedRef, queued: () => queued !== null, grab: () => queued };
}

test('speeds are pixels per second and the default is one of them', () => {
  expect(SPEEDS).toContain(DEFAULT_SPEED);
});

test('scrolls down at the chosen speed and keeps going frame after frame', () => {
  const { a, el, tick, changes } = setup({ speed: 60 });
  expect(a.start()).toBe(true);
  expect(a.running()).toBe(true);
  expect(changes).toEqual([[true, undefined]]);
  for (let i = 0; i < 10; i++) tick(100); // 1 second
  expect(el.scrollTop).toBeGreaterThanOrEqual(58);
  expect(el.scrollTop).toBeLessThanOrEqual(62);
});

test('slow speeds do not stall on whole pixels', () => {
  const { a, el, tick } = setup({ speed: 15 });
  a.start();
  for (let i = 0; i < 40; i++) tick(16); // 0.64 s at 15 px/s is about 10 px
  expect(el.scrollTop).toBeGreaterThanOrEqual(8);
});

test('the speed is read every frame, so a change applies at once', () => {
  const { a, el, tick, speedRef } = setup({ speed: 15 });
  a.start();
  for (let i = 0; i < 10; i++) tick(100);
  const slow = el.scrollTop;
  speedRef.v = 120;
  for (let i = 0; i < 10; i++) tick(100);
  expect(el.scrollTop - slow).toBeGreaterThan(100);
});

test('an unusable speed falls back to the default', () => {
  const { a, el, tick, speedRef } = setup();
  speedRef.v = 'fast';
  a.start();
  for (let i = 0; i < 10; i++) tick(100);
  expect(el.scrollTop).toBeGreaterThan(20);
});

test('a long pause (background tab) does not make it jump', () => {
  const { a, el, tick } = setup({ speed: 60 });
  a.start();
  tick(60000);
  expect(el.scrollTop).toBeLessThanOrEqual(7);
});

test('it stops at the end of the note and says so', () => {
  const { a, el, tick, changes } = setup({ height: 260, view: 200, speed: 120 });
  a.start();
  for (let i = 0; i < 20 && a.running(); i++) tick(100);
  expect(el.scrollTop).toBe(60);
  expect(a.running()).toBe(false);
  expect(changes.at(-1)).toEqual([false, 'end']);
});

test('it does not start when there is nothing to scroll or when already running', () => {
  expect(setup({ height: 200, view: 200 }).a.start()).toBe(false);
  const { a } = setup();
  expect(a.start()).toBe(true);
  expect(a.start()).toBe(false);
});

test.each(['wheel', 'touchstart', 'pointerdown'])('the reader taking over with %s stops it', (ev) => {
  const { a, listeners, changes } = setup();
  a.start();
  listeners.get(ev)({ type: ev });
  expect(a.running()).toBe(false);
  expect(changes.at(-1)).toEqual([false, 'reader']);
  expect(listeners.size).toBe(0);
});

test('a scrolling key stops it, a letter does not', () => {
  const { a, docListeners, changes } = setup();
  a.start();
  docListeners.get('keydown')({ type: 'keydown', key: 'a' });
  expect(a.running()).toBe(true);
  docListeners.get('keydown')({ type: 'keydown', key: 'PageDown' });
  expect(a.running()).toBe(false);
  expect(changes.at(-1)).toEqual([false, 'reader']);
  expect(docListeners.size).toBe(0);
});

test('Space on a button or field is not a scroll, so the Scroll button can stop it with the keyboard', () => {
  const { a, docListeners } = setup();
  a.start();
  const button = { closest: (sel) => (sel.includes('button') ? button : null) };
  docListeners.get('keydown')({ type: 'keydown', key: ' ', target: button });
  expect(a.running()).toBe(true);
  docListeners.get('keydown')({ type: 'keydown', key: ' ', target: { closest: () => null } });
  expect(a.running()).toBe(false);
});

test('a scroll the loop did not make (scrollbar drag, anchor jump) stops it', () => {
  const { a, el, tick, changes } = setup();
  a.start();
  tick(100);
  el.scrollTop = 500;
  tick(100);
  expect(a.running()).toBe(false);
  expect(changes.at(-1)).toEqual([false, 'reader']);
});

test('hiding the page stops it', () => {
  const { a, doc, docListeners, changes } = setup();
  a.start();
  docListeners.get('visibilitychange')(); // still visible: nothing
  expect(a.running()).toBe(true);
  doc.hidden = true;
  docListeners.get('visibilitychange')();
  expect(changes.at(-1)).toEqual([false, 'hidden']);
});

test('toggle starts and stops; stop when idle does nothing', () => {
  const { a, changes, queued } = setup();
  expect(a.stop()).toBe(false);
  expect(a.toggle()).toBe(true);
  expect(queued()).toBe(true);
  expect(a.toggle()).toBe(false);
  expect(queued()).toBe(false);
  expect(changes.at(-1)).toEqual([false, 'toggle']);
});

test('a frame that was already queued when it stopped does nothing', () => {
  const { a, el, grab } = setup();
  a.start();
  const stale = grab();
  a.stop();
  stale();
  expect(el.scrollTop).toBe(0);
  expect(a.running()).toBe(false);
});

test('with no injected timers it uses the page animation frame and clock', async () => {
  document.body.innerHTML = '<div id="x" style="height:50px;overflow:auto"><div style="height:3000px"></div></div>';
  const el = document.getElementById('x');
  Object.defineProperty(el, 'clientHeight', { configurable: true, value: 50 });
  Object.defineProperty(el, 'scrollHeight', { configurable: true, value: 3050 });
  const a = createAutoscroll({ el, getSpeed: () => 60 });
  expect(a.start()).toBe(true);
  await new Promise((r) => setTimeout(r, 80));
  expect(a.stop('test')).toBe(true);
});
