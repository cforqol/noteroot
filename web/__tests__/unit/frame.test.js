import { jest } from '@jest/globals';
import { coalesceFrame } from '../../lib/frame.js';

function fakeScheduler() {
  const queue = [];
  return {
    schedule: (cb) => { queue.push(cb); return queue.length; },
    cancel: jest.fn(),
    flush() { const q = queue.splice(0); q.forEach((cb) => cb()); },
    get pending() { return queue.length; },
  };
}

describe('coalesceFrame', () => {
  test('many calls in one frame run the function once, with the latest args', () => {
    const s = fakeScheduler();
    const fn = jest.fn();
    const run = coalesceFrame(fn, s.schedule);
    run(1); run(2); run(3);
    expect(fn).not.toHaveBeenCalled();
    expect(s.pending).toBe(1);
    s.flush();
    expect(fn).toHaveBeenCalledTimes(1);
    expect(fn).toHaveBeenCalledWith(3);
  });

  test('a call after the frame fired schedules a fresh run', () => {
    const s = fakeScheduler();
    const fn = jest.fn();
    const run = coalesceFrame(fn, s.schedule);
    run('a'); s.flush();
    run('b'); s.flush();
    expect(fn.mock.calls).toEqual([['a'], ['b']]);
  });

  test('flush() runs a pending call immediately and the frame then does nothing', () => {
    const s = fakeScheduler();
    const fn = jest.fn();
    const run = coalesceFrame(fn, s.schedule, s.cancel);
    run('x');
    run.flush();
    expect(fn).toHaveBeenCalledTimes(1);
    s.flush();
    expect(fn).toHaveBeenCalledTimes(1);
  });

  test('flush() with nothing pending is a no-op', () => {
    const s = fakeScheduler();
    const fn = jest.fn();
    const run = coalesceFrame(fn, s.schedule);
    run.flush();
    expect(fn).not.toHaveBeenCalled();
  });

  test('falls back to setTimeout when requestAnimationFrame is missing', () => {
    jest.useFakeTimers();
    const saved = window.requestAnimationFrame;
    window.requestAnimationFrame = undefined;
    try {
      const fn = jest.fn();
      const run = coalesceFrame(fn);
      run(); run();
      jest.runAllTimers();
      expect(fn).toHaveBeenCalledTimes(1);
    } finally {
      window.requestAnimationFrame = saved;
      jest.useRealTimers();
    }
  });

  test('uses requestAnimationFrame by default when available', () => {
    const saved = window.requestAnimationFrame;
    const cbs = [];
    window.requestAnimationFrame = (cb) => { cbs.push(cb); return cbs.length; };
    try {
      const fn = jest.fn();
      const run = coalesceFrame(fn);
      run(); run();
      expect(cbs).toHaveLength(1);
      cbs[0]();
      expect(fn).toHaveBeenCalledTimes(1);
    } finally {
      window.requestAnimationFrame = saved;
    }
  });

  test('flush() cancels the default rAF and timeout schedules', () => {
    const savedRaf = window.requestAnimationFrame;
    const savedCaf = window.cancelAnimationFrame;
    const caf = jest.fn();
    window.requestAnimationFrame = () => 42;
    window.cancelAnimationFrame = caf;
    try {
      const fn = jest.fn();
      const run = coalesceFrame(fn);
      run(); run.flush();
      expect(caf).toHaveBeenCalledWith(42);
      expect(fn).toHaveBeenCalledTimes(1);
    } finally {
      window.requestAnimationFrame = savedRaf;
      window.cancelAnimationFrame = savedCaf;
    }

    jest.useFakeTimers();
    window.requestAnimationFrame = undefined;
    try {
      const fn = jest.fn();
      const run = coalesceFrame(fn);
      run(); run.flush();
      jest.runAllTimers();
      expect(fn).toHaveBeenCalledTimes(1);
    } finally {
      window.requestAnimationFrame = savedRaf;
      jest.useRealTimers();
    }
  });
});
