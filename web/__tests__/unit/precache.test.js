import { jest } from '@jest/globals';
import { precacheNotes, setOnline } from '../../lib/offline.js';

afterEach(() => setOnline(true));

const paths = (n) => Array.from({ length: n }, (_, i) => `n${i}.md`);

test('fetches every path once and reports the totals', async () => {
  const seen = [];
  const res = await precacheNotes(paths(5), async (p) => { seen.push(p); });
  expect(seen.sort()).toEqual(paths(5));
  expect(res).toEqual({ total: 5, done: 5, failed: 0, cancelled: false, offline: false });
});

test('an empty list is a no-op', async () => {
  const fetchOne = jest.fn();
  expect(await precacheNotes([], fetchOne)).toEqual({ total: 0, done: 0, failed: 0, cancelled: false, offline: false });
  expect(fetchOne).not.toHaveBeenCalled();
});

test('never runs more than `concurrency` fetches at once', async () => {
  let active = 0;
  let peak = 0;
  const fetchOne = async () => {
    active += 1;
    peak = Math.max(peak, active);
    await new Promise((r) => setTimeout(r, 2));
    active -= 1;
  };
  await precacheNotes(paths(12), fetchOne, { concurrency: 3 });
  expect(peak).toBe(3);
});

test('defaults to a small bounded concurrency and clamps nonsense', async () => {
  let peak = 0;
  let active = 0;
  const fetchOne = async () => {
    active += 1;
    peak = Math.max(peak, active);
    await new Promise((r) => setTimeout(r, 1));
    active -= 1;
  };
  await precacheNotes(paths(20), fetchOne);
  expect(peak).toBeGreaterThan(1);
  expect(peak).toBeLessThanOrEqual(4);
  active = 0; peak = 0;
  await precacheNotes(paths(4), fetchOne, { concurrency: 0 });
  expect(peak).toBe(1);
});

test('reports progress after each note, counting failures', async () => {
  const progress = [];
  const fetchOne = async (p) => { if (p === 'n1.md') throw new Error('boom'); };
  const res = await precacheNotes(paths(3), fetchOne, { concurrency: 1, onProgress: (p) => progress.push({ ...p }) });
  expect(progress).toEqual([
    { done: 1, failed: 0, total: 3 },
    { done: 2, failed: 1, total: 3 },
    { done: 3, failed: 1, total: 3 },
  ]);
  expect(res).toMatchObject({ done: 3, failed: 1, cancelled: false });
});

test('one failing note does not stop the others', async () => {
  const seen = [];
  await precacheNotes(paths(4), async (p) => { seen.push(p); if (p === 'n0.md') throw new Error('x'); }, { concurrency: 1 });
  expect(seen).toHaveLength(4);
});

test('an abort signal stops starting new fetches and says so', async () => {
  const ctl = new AbortController();
  const seen = [];
  const res = await precacheNotes(paths(10), async (p) => {
    seen.push(p);
    if (seen.length === 2) ctl.abort();
  }, { concurrency: 1, signal: ctl.signal });
  expect(seen).toHaveLength(2);
  expect(res.cancelled).toBe(true);
  expect(res.done).toBe(2);
  expect(res.total).toBe(10);
});

test('an already-aborted signal fetches nothing', async () => {
  const ctl = new AbortController();
  ctl.abort();
  const fetchOne = jest.fn();
  const res = await precacheNotes(paths(3), fetchOne, { signal: ctl.signal });
  expect(fetchOne).not.toHaveBeenCalled();
  expect(res.cancelled).toBe(true);
});

test('stops cleanly when the connection drops mid-run', async () => {
  const seen = [];
  const res = await precacheNotes(paths(10), async (p) => {
    seen.push(p);
    if (seen.length === 3) setOnline(false);
  }, { concurrency: 1 });
  expect(seen).toHaveLength(3);
  expect(res).toMatchObject({ offline: true, cancelled: false, done: 3 });
});

test('does not start at all while offline', async () => {
  setOnline(false);
  const fetchOne = jest.fn();
  const res = await precacheNotes(paths(3), fetchOne);
  expect(fetchOne).not.toHaveBeenCalled();
  expect(res).toMatchObject({ offline: true, done: 0 });
});

test('a throwing onProgress cannot break the run', async () => {
  const res = await precacheNotes(paths(2), async () => {}, { onProgress: () => { throw new Error('ui'); } });
  expect(res.done).toBe(2);
});
