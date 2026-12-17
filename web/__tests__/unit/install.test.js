import { jest } from '@jest/globals';
import { createInstaller, isIosSafari, isStandalone, IOS_HINT_DISMISSED_KEY } from '../../lib/install.js';

const IPHONE = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Version/17.0 Mobile/15E148 Safari/604.1';
const IPHONE_CHROME = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 CriOS/120.0 Mobile/15E148 Safari/604.1';
const MAC_SAFARI = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/17.0 Safari/605.1.15';
const ANDROID = 'Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/120.0 Mobile Safari/537.36';

function makeWin({ ua = ANDROID, touch = 0, standaloneMedia = false, modes, navStandalone, matchMedia = true } = {}) {
  const listeners = {};
  const win = {
    navigator: { userAgent: ua, maxTouchPoints: touch, standalone: navStandalone },
    addEventListener: jest.fn((t, f) => { listeners[t] = f; }),
    removeEventListener: jest.fn((t) => { delete listeners[t]; }),
    fire: (t, e = {}) => listeners[t]?.(e),
    listeners,
  };
  if (matchMedia) win.matchMedia = jest.fn((q) => ({ matches: modes ? modes.some((m) => q.includes(m)) : standaloneMedia }));
  return win;
}
const memStorage = (init = {}) => {
  const m = { ...init };
  return { getItem: (k) => (k in m ? m[k] : null), setItem: (k, v) => { m[k] = v; }, m };
};
const promptEvent = (outcome = 'accepted') => ({
  preventDefault: jest.fn(),
  prompt: jest.fn(async () => {}),
  userChoice: Promise.resolve({ outcome }),
});

describe('isIosSafari', () => {
  test.each([
    [IPHONE, 0, true],
    [IPHONE_CHROME, 0, false],
    [ANDROID, 5, false],
    [MAC_SAFARI, 0, false],
    [MAC_SAFARI, 5, true], // iPadOS desktop-class UA
    [undefined, 0, false],
  ])('%s touch=%s -> %s', (ua, touch, want) => {
    expect(isIosSafari({ userAgent: ua, maxTouchPoints: touch })).toBe(want);
  });
});

describe('isStandalone', () => {
  test('display-mode standalone', () => expect(isStandalone(makeWin({ standaloneMedia: true }))).toBe(true));
  test('navigator.standalone (iOS)', () => expect(isStandalone(makeWin({ navStandalone: true }))).toBe(true));
  test.each(['minimal-ui', 'fullscreen'])('display-mode %s', (mode) => expect(isStandalone(makeWin({ modes: [mode] }))).toBe(true));
  test('browser tab', () => expect(isStandalone(makeWin())).toBe(false));
  test('no matchMedia', () => expect(isStandalone(makeWin({ matchMedia: false }))).toBe(false));
});

describe('createInstaller', () => {
  test('install is hidden until beforeinstallprompt fires, then offered', () => {
    const win = makeWin();
    const onChange = jest.fn();
    const inst = createInstaller({ win, storage: memStorage(), onChange });
    expect(onChange).toHaveBeenLastCalledWith({ canInstall: false, showIosHint: false });
    const e = promptEvent();
    win.fire('beforeinstallprompt', e);
    expect(e.preventDefault).toHaveBeenCalled();
    expect(inst.state()).toEqual({ canInstall: true, showIosHint: false });
    expect(onChange).toHaveBeenLastCalledWith({ canInstall: true, showIosHint: false });
  });

  test('prompt() calls the browser prompt once and hides the entry after acceptance', async () => {
    const win = makeWin();
    const log = jest.fn();
    const inst = createInstaller({ win, storage: memStorage(), onChange: () => {}, log });
    const e = promptEvent('accepted');
    win.fire('beforeinstallprompt', e);
    expect(await inst.prompt()).toBe('accepted');
    expect(await inst.prompt()).toBeNull();
    expect(e.prompt).toHaveBeenCalledTimes(1);
    expect(inst.state().canInstall).toBe(false);
    expect(log).toHaveBeenCalledWith('install prompt answered', { outcome: 'accepted' });
  });

  test('a dismissed browser prompt hides the button until the browser fires the event again', async () => {
    const win = makeWin();
    const inst = createInstaller({ win, storage: memStorage(), onChange: () => {} });
    win.fire('beforeinstallprompt', promptEvent('dismissed'));
    expect(await inst.prompt()).toBe('dismissed');
    expect(inst.state().canInstall).toBe(false);
    win.fire('beforeinstallprompt', promptEvent());
    expect(inst.state().canInstall).toBe(true);
  });

  test('a failing prompt is logged and leaves no outcome', async () => {
    const win = makeWin();
    const log = jest.fn();
    const inst = createInstaller({ win, storage: memStorage(), onChange: () => {}, log });
    const e = promptEvent();
    e.prompt = jest.fn(async () => { throw new Error('nope'); });
    win.fire('beforeinstallprompt', e);
    expect(await inst.prompt()).toBeNull();
    expect(log).toHaveBeenCalledWith('install prompt failed', { error: 'Error: nope' });
  });

  test('a missing userChoice outcome is treated as no outcome', async () => {
    const win = makeWin();
    const inst = createInstaller({ win, storage: memStorage(), onChange: () => {} });
    const e = promptEvent();
    e.userChoice = Promise.resolve(undefined);
    win.fire('beforeinstallprompt', e);
    expect(await inst.prompt()).toBeNull();
  });

  test('appinstalled removes the entry', () => {
    const win = makeWin();
    const onChange = jest.fn();
    const inst = createInstaller({ win, storage: memStorage(), onChange });
    win.fire('beforeinstallprompt', promptEvent());
    win.fire('appinstalled');
    expect(inst.state()).toEqual({ canInstall: false, showIosHint: false });
    expect(onChange).toHaveBeenLastCalledWith({ canInstall: false, showIosHint: false });
  });

  test('iOS Safari without a prompt event shows the hint; dismissal is stored and sticks', () => {
    const win = makeWin({ ua: IPHONE });
    const storage = memStorage();
    const onChange = jest.fn();
    const inst = createInstaller({ win, storage, onChange });
    expect(inst.state()).toEqual({ canInstall: false, showIosHint: true });
    inst.dismissIosHint();
    expect(storage.m[IOS_HINT_DISMISSED_KEY]).toBe('1');
    expect(onChange).toHaveBeenLastCalledWith({ canInstall: false, showIosHint: false });
    const again = createInstaller({ win, storage, onChange: () => {} });
    expect(again.state().showIosHint).toBe(false);
  });

  test('the hint is not shown on other browsers', () => {
    expect(createInstaller({ win: makeWin({ ua: ANDROID }), storage: memStorage(), onChange: () => {} }).state().showIosHint).toBe(false);
  });

  test('the hint gives way to the install button if the event ever fires', () => {
    const win = makeWin({ ua: IPHONE });
    const inst = createInstaller({ win, storage: memStorage(), onChange: () => {} });
    win.fire('beforeinstallprompt', promptEvent());
    expect(inst.state()).toEqual({ canInstall: true, showIosHint: false });
  });

  test.each([
    ['display-mode standalone', { ua: IPHONE, standaloneMedia: true }],
    ['navigator.standalone', { ua: IPHONE, navStandalone: true }],
  ])('nothing is offered when running standalone (%s)', (_n, opts) => {
    const win = makeWin(opts);
    const inst = createInstaller({ win, storage: memStorage(), onChange: () => {} });
    win.fire('beforeinstallprompt', promptEvent());
    expect(inst.state()).toEqual({ canInstall: false, showIosHint: false });
  });

  test('unavailable storage neither throws nor hides the hint', () => {
    const storage = { getItem: () => { throw new Error('denied'); }, setItem: () => { throw new Error('denied'); } };
    const inst = createInstaller({ win: makeWin({ ua: IPHONE }), storage, onChange: () => {} });
    expect(inst.state().showIosHint).toBe(true);
    expect(() => inst.dismissIosHint()).not.toThrow();
  });

  test('dispose removes both listeners', () => {
    const win = makeWin();
    createInstaller({ win, storage: memStorage(), onChange: () => {} }).dispose();
    expect(win.listeners).toEqual({});
  });
});
