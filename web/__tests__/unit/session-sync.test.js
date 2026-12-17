/**
 * Sign-out announced to the other tabs (#324).
 */
import { jest } from '@jest/globals';
import { startSessionSync, SESSION_CHANNEL } from '../../lib/session-sync.js';

function fakeChannels() {
  const ends = [];
  const make = (name) => {
    const end = { name, onmessage: null, closed: false };
    end.postMessage = (data) => {
      for (const o of ends) if (o !== end && !o.closed) o.onmessage?.({ data });
    };
    end.close = () => { end.closed = true; };
    ends.push(end);
    return end;
  };
  return { make, ends };
}

test('a sign-out in one tab reaches the other tab, not the tab that signed out', () => {
  const { make, ends } = fakeChannels();
  const here = jest.fn();
  const there = jest.fn();
  const a = startSessionSync(here, { createChannel: make });
  startSessionSync(there, { createChannel: make });
  expect(ends[0].name).toBe(SESSION_CHANNEL);
  a.announceSignOut();
  expect(there).toHaveBeenCalledTimes(1);
  expect(here).not.toHaveBeenCalled();
});

test('other messages are ignored', () => {
  const { make, ends } = fakeChannels();
  const cb = jest.fn();
  startSessionSync(cb, { createChannel: make });
  ends[0].onmessage({ data: { type: 'other' } });
  ends[0].onmessage({ data: null });
  ends[0].onmessage(undefined);
  expect(cb).not.toHaveBeenCalled();
});

test('stop closes the channel', () => {
  const { make, ends } = fakeChannels();
  const s = startSessionSync(() => {}, { createChannel: make });
  s.stop();
  expect(ends[0].closed).toBe(true);
  expect(ends[0].onmessage).toBeNull();
});

test('without BroadcastChannel nothing happens', () => {
  const s = startSessionSync(() => {}, { createChannel: () => null });
  expect(() => { s.announceSignOut(); s.stop(); }).not.toThrow();
});

test('the default channel is used when BroadcastChannel exists, and skipped when it does not', () => {
  const real = globalThis.BroadcastChannel;
  const made = [];
  globalThis.BroadcastChannel = class { constructor(n) { made.push(n); this.close = () => {}; } };
  startSessionSync(() => {}).stop();
  expect(made).toEqual([SESSION_CHANNEL]);
  delete globalThis.BroadcastChannel;
  expect(() => startSessionSync(() => {}).stop()).not.toThrow();
  globalThis.BroadcastChannel = real;
});
