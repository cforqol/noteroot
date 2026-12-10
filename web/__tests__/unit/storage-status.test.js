import { jest } from '@jest/globals';
import { createStorageStatus, recovered, STORAGE_BANNER_TEXT } from '../../lib/storage-status.js';
import { getStorageStatus } from '../../lib/notes-api.js';

function harness(responses) {
  const timers = [];
  const seen = [];
  const fetchStatus = jest.fn(async () => {
    const next = responses.length > 1 ? responses.shift() : responses[0];
    if (next instanceof Error) throw next;
    return next;
  });
  const svc = createStorageStatus({
    fetchStatus,
    onChange: (s) => seen.push(s),
    setTimer: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimer: (id) => { if (timers[id - 1]) timers[id - 1].fn = null; },
  });
  const fire = async () => {
    const t = timers.filter((x) => x.fn).pop();
    const fn = t.fn;
    t.fn = null;
    await fn();
  };
  return { svc, timers, seen, fetchStatus, fire };
}

describe('createStorageStatus (#231)', () => {
  test('a store that is not used is asked once and never polled', async () => {
    const h = harness([{ enabled: false, readOnly: false }]);
    await h.svc.refresh();
    expect(h.seen).toEqual([{ enabled: false, readOnly: false }]);
    expect(h.timers.filter((t) => t.fn)).toHaveLength(0);
  });

  test('writable: polls slowly; read-only: polls fast; reports every change once', async () => {
    const h = harness([
      { enabled: true, readOnly: false },
      { enabled: true, readOnly: false },
      { enabled: true, readOnly: true },
      { enabled: true, readOnly: true },
      { enabled: true, readOnly: false },
    ]);
    await h.svc.refresh();
    expect(h.timers.filter((t) => t.fn).pop().ms).toBe(60000);
    await h.fire(); // still writable: no new report
    await h.fire(); // flips to read-only
    expect(h.timers.filter((t) => t.fn).pop().ms).toBe(10000);
    await h.fire(); // unchanged
    await h.fire(); // recovered
    expect(h.seen.map((s) => s.readOnly)).toEqual([false, true, false]);
  });

  test('a failed poll keeps the state and tries again at the slow pace', async () => {
    const h = harness([{ enabled: true, readOnly: true }, new Error('offline')]);
    await h.svc.refresh();
    await h.fire();
    expect(h.seen).toHaveLength(1);
    expect(h.timers.filter((t) => t.fn).pop().ms).toBe(60000);
  });

  test('an old server without the route (404) stops for good', async () => {
    const e = new Error('not found');
    e.status = 404;
    const h = harness([e]);
    await h.svc.refresh();
    expect(h.timers.filter((t) => t.fn)).toHaveLength(0);
    expect(h.seen).toEqual([]);
  });

  test('refresh restarts the schedule instead of stacking timers; stop cancels', async () => {
    const h = harness([{ enabled: true, readOnly: false }]);
    await h.svc.refresh();
    await h.svc.refresh();
    expect(h.timers.filter((t) => t.fn)).toHaveLength(1);
    h.svc.stop();
    expect(h.timers.filter((t) => t.fn)).toHaveLength(0);
  });

  test('the banner text says what is wrong and what still works', () => {
    expect(STORAGE_BANNER_TEXT).toMatch(/read-only|paused/i);
    expect(STORAGE_BANNER_TEXT).toMatch(/read/i);
    expect(STORAGE_BANNER_TEXT).toMatch(/not lost|stays in the editor|keep/i);
  });
});

describe('recovered', () => {
  test('only a read-only to writable change counts', () => {
    const ro = { enabled: true, readOnly: true };
    const ok = { enabled: true, readOnly: false };
    expect(recovered(ro, ok)).toBe(true);
    expect(recovered(ok, ro)).toBe(false);
    expect(recovered(null, ok)).toBe(false); // the first answer
    expect(recovered(ok, ok)).toBe(false);
    expect(recovered({ enabled: false, readOnly: true }, ok)).toBe(false);
  });
});

describe('getStorageStatus', () => {
  test('reads the notes part of the answer', async () => {
    const f = jest.fn(async () => ({
      ok: true, status: 200, headers: { get: () => '' },
      json: async () => ({ notes: { enabled: true, readOnly: true, since: 5, nextProbe: 9 } }),
    }));
    expect(await getStorageStatus(f)).toEqual({ enabled: true, readOnly: true, since: 5, nextProbe: 9 });
    expect(f.mock.calls[0][0]).toBe('/api/v1/storage/status');
  });
  test('a missing notes part reads as not used', async () => {
    const f = jest.fn(async () => ({ ok: true, status: 200, headers: { get: () => '' }, json: async () => ({}) }));
    expect(await getStorageStatus(f)).toEqual({ enabled: false, readOnly: false });
  });
});
