import { jest } from '@jest/globals';
import {
  getUiPluginEnabled,
  setUiPluginEnabled,
  getUiPluginPrefs,
  setUiPluginPrefs,
  syncUiPlugins,
  stopUiPlugin,
  destroyAllUiPlugins,
  createTopbarButton,
} from '../../lib/ui-plugins.js';

afterEach(() => {
  destroyAllUiPlugins();
  jest.restoreAllMocks();
});

describe('enabled state (per notebook)', () => {
  test('defaults to off, round-trips, isolates notebooks', () => {
    expect(getUiPluginEnabled('notes', 'pomodoro')).toBe(false);
    setUiPluginEnabled('notes', 'pomodoro', true);
    expect(getUiPluginEnabled('notes', 'pomodoro')).toBe(true);
    expect(getUiPluginEnabled('other', 'pomodoro')).toBe(false);
    setUiPluginEnabled('notes', 'pomodoro', false);
    expect(getUiPluginEnabled('notes', 'pomodoro')).toBe(false);
  });

  test('only the requested plugin id is written', () => {
    setUiPluginEnabled('notes', 'calendar', true);
    setUiPluginEnabled('notes', 'pomodoro', true);
    expect(JSON.parse(localStorage.getItem('noteroot_uiplugins_notes')))
      .toEqual({ calendar: true, pomodoro: true });
  });

  test('corrupt storage degrades to off', () => {
    localStorage.setItem('noteroot_uiplugins_notes', 'not json');
    expect(getUiPluginEnabled('notes', 'pomodoro')).toBe(false);
  });

  test('storage failures never throw', () => {
    jest.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('denied'); });
    jest.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('quota'); });
    expect(getUiPluginEnabled('notes', 'pomodoro')).toBe(false);
    expect(() => setUiPluginEnabled('notes', 'pomodoro', true)).not.toThrow();
  });
});

describe('plugin preferences (per user)', () => {
  test('missing preferences are an empty object', () => {
    expect(getUiPluginPrefs('pomodoro')).toEqual({});
  });

  test('round-trips and leaves other plugins alone', () => {
    setUiPluginPrefs('pomodoro', { work: 50, short: 5, long: 15 });
    setUiPluginPrefs('calendar', { firstDay: 1 });
    expect(getUiPluginPrefs('pomodoro')).toEqual({ work: 50, short: 5, long: 15 });
    expect(getUiPluginPrefs('calendar')).toEqual({ firstDay: 1 });
    setUiPluginPrefs('pomodoro', { work: 25 });
    expect(getUiPluginPrefs('pomodoro')).toEqual({ work: 25 });
    expect(getUiPluginPrefs('calendar')).toEqual({ firstDay: 1 });
  });

  test('is stored user-level, not per notebook', () => {
    setUiPluginPrefs('pomodoro', { work: 50 });
    expect(localStorage.getItem('noteroot_uipluginprefs')).toBe('{"pomodoro":{"work":50}}');
    expect(localStorage.getItem('noteroot_uiplugins_notes')).toBeNull();
  });

  test('corrupt or non-object storage reads as {}', () => {
    localStorage.setItem('noteroot_uipluginprefs', 'nope');
    expect(getUiPluginPrefs('pomodoro')).toEqual({});
    localStorage.setItem('noteroot_uipluginprefs', '{"pomodoro":[1,2]}');
    expect(getUiPluginPrefs('pomodoro')).toEqual({});
    localStorage.setItem('noteroot_uipluginprefs', '{"pomodoro":"50"}');
    expect(getUiPluginPrefs('pomodoro')).toEqual({});
  });

  test('non-object writes are stored as {}', () => {
    setUiPluginPrefs('pomodoro', '50');
    expect(getUiPluginPrefs('pomodoro')).toEqual({});
    setUiPluginPrefs('pomodoro', [25]);
    expect(getUiPluginPrefs('pomodoro')).toEqual({});
  });

  test('storage failures never throw', () => {
    jest.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('denied'); });
    jest.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('quota'); });
    expect(getUiPluginPrefs('pomodoro')).toEqual({});
    expect(() => setUiPluginPrefs('pomodoro', { work: 50 })).not.toThrow();
  });
});

describe('syncUiPlugins', () => {
  function fakePlugin(id, hooks = {}) {
    return {
      id,
      name: id,
      description: id,
      init: jest.fn(async () => hooks.handle || {}),
      ...hooks,
    };
  }

  test('inits an enabled plugin once and destroys it when disabled', async () => {
    const destroy = jest.fn();
    const plugin = fakePlugin('a', { handle: { destroy } });
    const registry = [plugin];
    setUiPluginEnabled('notes', 'a', true);

    await syncUiPlugins('notes', registry);
    expect(plugin.init).toHaveBeenCalledTimes(1);
    await syncUiPlugins('notes', registry);
    expect(plugin.init).toHaveBeenCalledTimes(1); // already running

    setUiPluginEnabled('notes', 'a', false);
    await syncUiPlugins('notes', registry);
    expect(destroy).toHaveBeenCalledTimes(1);

    setUiPluginEnabled('notes', 'a', true);
    await syncUiPlugins('notes', registry);
    expect(plugin.init).toHaveBeenCalledTimes(2);
  });

  test('overlapping syncs during a slow init build one button', async () => {
    document.body.innerHTML = '<div id="topbar"></div>';
    let release;
    const plugin = fakePlugin('slow', {
      contributes: { topbarItem: { elementId: 'slow-btn', label: 'Slow', icon: 'S' } },
      init: jest.fn(() => new Promise((r) => { release = r; })),
    });
    setUiPluginEnabled('notes', 'slow', true);
    const first = syncUiPlugins('notes', [plugin]);
    const second = syncUiPlugins('notes', [plugin]);
    await second;
    expect(plugin.init).toHaveBeenCalledTimes(1);
    release({});
    await first;
    expect(document.querySelectorAll('#slow-btn')).toHaveLength(1);
    document.body.innerHTML = '';
  });

  test('a failing init is logged and leaves the plugin inactive', async () => {
    const errSpy = jest.spyOn(console, 'error').mockImplementation(() => {});
    const plugin = fakePlugin('bad', {
      init: jest.fn(async () => { throw new Error('boom'); }),
    });
    setUiPluginEnabled('notes', 'bad', true);

    await syncUiPlugins('notes', [plugin]);
    expect(errSpy).toHaveBeenCalled();

    // Not marked running, so a later sync retries rather than skipping.
    await syncUiPlugins('notes', [plugin]);
    expect(plugin.init).toHaveBeenCalledTimes(2);
  });

  test('a throwing destroy is logged and the plugin is forgotten', async () => {
    const errSpy = jest.spyOn(console, 'error').mockImplementation(() => {});
    const plugin = fakePlugin('bad', {
      handle: { destroy: () => { throw new Error('boom'); } },
    });
    setUiPluginEnabled('notes', 'bad', true);
    await syncUiPlugins('notes', [plugin]);

    setUiPluginEnabled('notes', 'bad', false);
    await syncUiPlugins('notes', [plugin]);
    expect(errSpy).toHaveBeenCalled();

    // Gone from the active set: enabling again re-inits it.
    setUiPluginEnabled('notes', 'bad', true);
    await syncUiPlugins('notes', [plugin]);
    expect(plugin.init).toHaveBeenCalledTimes(2);
  });

  test('destroyAllUiPlugins stops everything', async () => {
    const destroy = jest.fn();
    const plugin = fakePlugin('a', { handle: { destroy } });
    setUiPluginEnabled('notes', 'a', true);
    await syncUiPlugins('notes', [plugin]);

    destroyAllUiPlugins();
    expect(destroy).toHaveBeenCalledTimes(1);
    destroyAllUiPlugins();
    expect(destroy).toHaveBeenCalledTimes(1);
  });
});

describe('stopUiPlugin (#179)', () => {
  const run = async (plugin) => {
    setUiPluginEnabled('notes', plugin.id, true);
    await syncUiPlugins('notes', [plugin]);
  };

  test('destroys a running plugin once and reports it', async () => {
    const destroy = jest.fn();
    await run({ id: 'p1', init: () => ({ destroy }) });
    expect(stopUiPlugin('p1')).toBe(true);
    expect(destroy).toHaveBeenCalledTimes(1);
    expect(stopUiPlugin('p1')).toBe(false);
  });

  test('a plugin that is not running is a no-op', () => {
    expect(stopUiPlugin('never-started')).toBe(false);
  });

  test('a destroy that throws is logged and the plugin is still stopped', async () => {
    const err = jest.spyOn(console, 'error').mockImplementation(() => {});
    await run({ id: 'p2', init: () => ({ destroy() { throw new Error('boom'); } }) });
    expect(stopUiPlugin('p2')).toBe(true);
    expect(err).toHaveBeenCalled();
    expect(stopUiPlugin('p2')).toBe(false);
  });

  test('a handle without destroy is simply dropped', async () => {
    await run({ id: 'p3', init: () => undefined });
    expect(stopUiPlugin('p3')).toBe(true);
  });
});

describe('host-built top bar button (#322)', () => {
  const item = { id: 'demo', elementId: 'demo-btn', label: 'Demo timer', icon: 'D' };
  const demo = (over = {}) => ({ id: 'demo', contributes: { topbarItem: item }, init: jest.fn(() => ({})), ...over });
  beforeEach(() => { document.body.innerHTML = '<header class="x"></header>'; });
  afterEach(() => { document.body.innerHTML = ''; });

  test('createTopbarButton builds the button from the metadata', () => {
    const host = createTopbarButton(item);
    const el = document.getElementById('demo-btn');
    expect(el).toBe(host.el);
    expect(el.parentElement.tagName).toBe('HEADER');
    expect(el.type).toBe('button');
    expect(el.className).toBe('btn small ghost');
    expect(el.textContent).toBe('D');
    expect(el.title).toBe('Demo timer');
    expect(el.getAttribute('aria-label')).toBe('Demo timer');
    host.remove();
    expect(document.getElementById('demo-btn')).toBeNull();
  });

  test('the button goes into #topbar first, then a header, then the body', () => {
    document.body.innerHTML = '<header></header><div id="topbar"></div>';
    createTopbarButton(item);
    expect(document.querySelector('#topbar #demo-btn')).not.toBeNull();
    document.body.innerHTML = '';
    createTopbarButton(item);
    expect(document.getElementById('demo-btn').parentElement).toBe(document.body);
  });

  test('onClick and setRunning are the hooks', () => {
    const host = createTopbarButton(item);
    const fn = jest.fn();
    host.onClick(fn);
    host.el.click();
    expect(fn).toHaveBeenCalledTimes(1);
    host.setRunning(true);
    expect(host.el.classList.contains('running')).toBe(true);
    expect(host.el.title).toBe('Demo timer (running)');
    host.setRunning(false);
    expect(host.el.classList.contains('running')).toBe(false);
    expect(host.el.title).toBe('Demo timer');
  });

  test('sync creates the button before init, hands the plugin the host and removes it when disabled', async () => {
    let seen;
    const plugin = demo({ init: jest.fn((_s, host) => { seen = { host, there: !!document.getElementById('demo-btn') }; return {}; }) });
    setUiPluginEnabled('notes', 'demo', true);
    await syncUiPlugins('notes', [plugin]);
    expect(seen.there).toBe(true);
    expect(seen.host.el).toBe(document.getElementById('demo-btn'));

    setUiPluginEnabled('notes', 'demo', false);
    await syncUiPlugins('notes', [plugin]);
    expect(document.getElementById('demo-btn')).toBeNull();
  });

  test('a plugin without a top bar item gets no host and no button', async () => {
    const plugin = { id: 'plain', init: jest.fn(() => ({})) };
    setUiPluginEnabled('notes', 'plain', true);
    await syncUiPlugins('notes', [plugin]);
    expect(plugin.init).toHaveBeenCalledWith('notes', null);
    expect(document.querySelectorAll('header > *')).toHaveLength(0);
  });

  test('the button is removed when init fails, on stop, on destroy-all and when destroy throws', async () => {
    jest.spyOn(console, 'error').mockImplementation(() => {});
    setUiPluginEnabled('notes', 'demo', true);
    await syncUiPlugins('notes', [demo({ init: () => { throw new Error('boom'); } })]);
    expect(document.getElementById('demo-btn')).toBeNull();

    await syncUiPlugins('notes', [demo()]);
    expect(document.getElementById('demo-btn')).not.toBeNull();
    stopUiPlugin('demo');
    expect(document.getElementById('demo-btn')).toBeNull();

    await syncUiPlugins('notes', [demo({ init: () => ({ destroy() { throw new Error('x'); } }) })]);
    destroyAllUiPlugins();
    expect(document.getElementById('demo-btn')).toBeNull();
  });
});
