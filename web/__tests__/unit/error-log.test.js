import { jest } from '@jest/globals';
import { installGlobalErrorLogging, describeError, serverReporter, redactReport } from '../../lib/error-log.js';

describe('describeError', () => {
  test('uses stack for Errors, message otherwise', () => {
    const e = new Error('boom');
    expect(describeError(e)).toContain('boom');
    expect(describeError('plain')).toBe('plain');
    expect(describeError({ message: 'obj' })).toBe('obj');
    expect(describeError(undefined)).toBe('unknown error');
    expect(describeError({})).toBe('[object Object]');
    expect(describeError(null)).toBe('unknown error');
    const noStack = new Error('nostack'); noStack.stack = '';
    expect(describeError(noStack)).toBe('Error: nostack');
  });
});

describe('installGlobalErrorLogging defaults', () => {
  test('defaults to the window and its default repeat cap', () => {
    const spy = jest.spyOn(console, 'error').mockImplementation(() => {});
    const uninstall = installGlobalErrorLogging();
    const ev = new Event('unhandledrejection'); ev.reason = 'w';
    window.dispatchEvent(ev);
    expect(spy).toHaveBeenCalledTimes(1);
    uninstall();
    spy.mockRestore();
  });
});

describe('installGlobalErrorLogging', () => {
  let spy; let target;
  beforeEach(() => {
    spy = jest.spyOn(console, 'error').mockImplementation(() => {});
    target = new EventTarget();
  });
  afterEach(() => spy.mockRestore());

  test('logs uncaught errors with a [global] tag and location', () => {
    installGlobalErrorLogging(target);
    const ev = new Event('error');
    ev.message = 'Uncaught TypeError: x'; ev.filename = '/app.js'; ev.lineno = 12; ev.colno = 3; ev.error = new Error('x');
    target.dispatchEvent(ev);
    expect(spy).toHaveBeenCalledTimes(1);
    const [tag, msg] = spy.mock.calls[0];
    expect(tag).toBe('[global] uncaught error');
    expect(msg).toContain('/app.js:12:3');
  });

  test('uncaught error without an Error object falls back to the message', () => {
    installGlobalErrorLogging(target);
    const ev = new Event('error');
    ev.message = 'Script error.';
    target.dispatchEvent(ev);
    expect(spy.mock.calls[0][1]).toContain('Script error.');
  });

  test('logs unhandled promise rejections', () => {
    installGlobalErrorLogging(target);
    const ev = new Event('unhandledrejection');
    ev.reason = new Error('rejected');
    target.dispatchEvent(ev);
    expect(spy.mock.calls[0][0]).toBe('[global] unhandled promise rejection');
    expect(spy.mock.calls[0][1]).toContain('rejected');
  });

  test('identical repeats are rate-limited, then summarised', () => {
    const uninstall = installGlobalErrorLogging(target, { maxRepeats: 2 });
    for (let i = 0; i < 5; i++) {
      const ev = new Event('unhandledrejection'); ev.reason = 'same'; target.dispatchEvent(ev);
    }
    expect(spy).toHaveBeenCalledTimes(3); // 2 + one "suppressing" notice
    expect(spy.mock.calls[2][1]).toContain('suppressing');
    uninstall();
  });

  test('uninstall removes both listeners; install is idempotent per target', () => {
    const u1 = installGlobalErrorLogging(target);
    const u2 = installGlobalErrorLogging(target);
    const ev = new Event('unhandledrejection'); ev.reason = 'r';
    target.dispatchEvent(ev);
    expect(spy).toHaveBeenCalledTimes(1);
    u1(); u2();
    target.dispatchEvent(ev);
    expect(spy).toHaveBeenCalledTimes(1);
  });
});

describe('reporting to the server', () => {
  let spy; let target;
  beforeEach(() => {
    spy = jest.spyOn(console, 'error').mockImplementation(() => {});
    target = new EventTarget();
  });
  afterEach(() => spy.mockRestore());

  const reject = (reason) => { const ev = new Event('unhandledrejection'); ev.reason = reason; target.dispatchEvent(ev); };

  test('send receives the kind and text of each reported error', () => {
    const send = jest.fn();
    installGlobalErrorLogging(target, { send });
    const ev = new Event('error'); ev.message = 'Script error.'; target.dispatchEvent(ev);
    reject('nope');
    expect(send.mock.calls).toEqual([['error', 'Script error.'], ['unhandledrejection', 'nope']]);
  });

  test('send is not called for suppressed repeats', () => {
    const send = jest.fn();
    installGlobalErrorLogging(target, { maxRepeats: 2, send });
    for (let i = 0; i < 5; i++) reject('same');
    expect(send).toHaveBeenCalledTimes(2);
  });

  test('a throwing send never breaks console logging', () => {
    installGlobalErrorLogging(target, { send: () => { throw new Error('reporter down'); } });
    expect(() => reject('still logged')).not.toThrow();
    expect(spy).toHaveBeenCalledTimes(1);
    expect(spy.mock.calls[0][1]).toBe('still logged');
  });

  test('serverReporter posts a bounded JSON report', () => {
    const fetchImpl = jest.fn(() => Promise.resolve({ ok: true }));
    const send = serverReporter(fetchImpl, { page: () => '/n/work/' });
    send('error', 'x'.repeat(5000));
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    const [url, init] = fetchImpl.mock.calls[0];
    expect(url).toBe('/api/v1/client-errors');
    expect(init.method).toBe('POST');
    expect(init.headers['Content-Type']).toBe('application/json');
    expect(init.keepalive).toBe(true);
    const body = JSON.parse(init.body);
    expect(body).toEqual({ kind: 'error', message: 'x'.repeat(200), page: '/n/work/' });
  });

  test('serverReporter sends no query strings, note paths or stack lines', () => {
    const fetchImpl = jest.fn(() => Promise.resolve({ ok: true }));
    serverReporter(fetchImpl)('error', 'TypeError: bad (https://h/app.js?path=secret/note.md&x=1)\n    at f (https://h/n/a?path=other.md:1:2)');
    const { message } = JSON.parse(fetchImpl.mock.calls[0][1].body);
    expect(message).toBe('TypeError: bad (https://h/app.js');
  });

  test('serverReporter defaults to the current page path', () => {
    const fetchImpl = jest.fn(() => Promise.resolve({ ok: true }));
    serverReporter(fetchImpl)('error', 'm');
    expect(JSON.parse(fetchImpl.mock.calls[0][1].body).page).toBe(window.location.pathname);
  });

  test('serverReporter stops after its cap for the page load', () => {
    const fetchImpl = jest.fn(() => Promise.resolve({ ok: true }));
    const send = serverReporter(fetchImpl, { max: 3 });
    for (let i = 0; i < 10; i++) send('error', `e${i}`);
    expect(fetchImpl).toHaveBeenCalledTimes(3);
  });

  test('a failed report is dropped silently: it must not report itself', async () => {
    const rejecting = jest.fn(() => Promise.reject(new Error('offline')));
    const send = serverReporter(rejecting);
    expect(() => send('error', 'm')).not.toThrow();
    const throwing = serverReporter(() => { throw new Error('no fetch'); });
    expect(() => throwing('error', 'm')).not.toThrow();
    await Promise.resolve(); await Promise.resolve();
    expect(spy).not.toHaveBeenCalled();
  });

  test('serverReporter uses the global fetch by default', () => {
    const orig = globalThis.fetch;
    globalThis.fetch = jest.fn(() => Promise.resolve({ ok: true }));
    try {
      serverReporter()('error', 'm');
      expect(globalThis.fetch).toHaveBeenCalledTimes(1);
    } finally { globalThis.fetch = orig; }
  });
});

describe('redactReport', () => {
  test('keeps the first line, drops query strings and what follows path=', () => {
    expect(redactReport('Error: x\n  at y')).toBe('Error: x');
    expect(redactReport('fetch /n/w/note?path=a/b.md&v=2 failed')).toBe('fetch /n/w/note');
    expect(redactReport('GET /n/w/note?v=2 failed')).toBe('GET /n/w/note failed');
    expect(redactReport('failed to open path=notes/private.md and more')).toBe('failed to open path=');
    expect(redactReport('see https://h/x?token=1#frag ok')).toBe('see https://h/x#frag ok');
  });
  test('clips to 200 characters and tolerates non-strings', () => {
    expect(redactReport('y'.repeat(500))).toHaveLength(200);
    expect(redactReport(undefined)).toBe('');
    expect(redactReport(42)).toBe('42');
  });
});
