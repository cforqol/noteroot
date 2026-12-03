import { jest } from '@jest/globals';
import { installGlobalErrorLogging, describeError } from '../../lib/error-log.js';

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
