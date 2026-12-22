/** @jest-environment jsdom */
import { jest } from '@jest/globals';
import {
  planToExternal, startToExternal, planToLocal, startToLocal, describeMode, describeBooks, booksFor, createStoragePanel,
} from '../../lib/storage-local.js';

// Moving one notebook at a time (#360): the checklist and the scope of a move.

const reply = (data, ok = true, status = ok ? 200 : 409) => ({ ok, status, json: async () => data });
const tick = () => new Promise((r) => setTimeout(r, 0));

describe('scoped calls', () => {
  test('a move carries the notebooks named; none named sends the old body', async () => {
    const f = jest.fn(async () => reply({ ok: 1 }));
    await planToExternal(f, ['a']);
    await startToExternal(f, ['a', 'b']);
    await planToLocal(f, ['a']);
    await startToLocal(f, true, ['b']);
    await startToLocal(f, false, ['b']);
    await planToExternal(f, []);
    await startToExternal(f, []);
    await planToLocal(f);
    await startToLocal(f);
    const bodies = f.mock.calls.map((c) => JSON.parse(c[1].body));
    expect(bodies).toEqual([
      { notebooks: ['a'] }, { confirm: true, notebooks: ['a', 'b'] }, { notebooks: ['a'] },
      { confirm: true, replace: true, notebooks: ['b'] }, { confirm: true, notebooks: ['b'] },
      {}, { confirm: true }, {}, { confirm: true },
    ]);
  });

  test('a refusal names the notebooks it is about', async () => {
    const f = async () => reply({ error: 'no', code: 'already_external', slugs: ['a'] }, false, 409);
    await expect(planToExternal(f, ['a'])).rejects.toMatchObject({ code: 'already_external', slugs: ['a'] });
  });
});

describe('descriptions', () => {
  test('mixed storage and a move of some notebooks are said so', () => {
    expect(describeMode({ effective: 'mixed', s3Configured: true })).toMatch(/Some notebooks .* object storage, the others/);
    const mig = (state, kind) => ({ effective: 'local', migration: { state, kind, notebooks: ['a', 'b'] } });
    expect(describeMode(mig('running'))).toBe('Notes (a, b) are being copied to object storage.');
    expect(describeMode(mig('running', 'to_local'))).toBe('Notes (a, b) are being copied back to this server’s disk.');
    expect(describeMode(mig('complete'))).toMatch(/The copy \(a, b\) is verified/);
    expect(describeMode(mig('complete', 'to_local'))).toMatch(/The copy \(a, b\) is verified. Restart .* back/);
    expect(describeMode(mig('failed'))).toBe('The copy (a, b) stopped. Writes to those notebooks stay paused until it is resumed or cancelled.');
    expect(describeMode({ effective: 'local', migration: { state: 'failed', notebooks: [] } })).toBe(
      'The copy stopped. Writes stay paused until it is resumed or cancelled.',
    );
  });

  test('the checklist exists only with a choice and shows where each notebook is and its size', () => {
    expect(describeBooks(null)).toEqual([]);
    expect(describeBooks({})).toEqual([]);
    expect(describeBooks({ notebooks: [{ slug: 'a', storage: 'local' }] })).toEqual([]);
    const m = { notebooks: [{ slug: 'a', storage: 'local' }, { slug: 'b', storage: 'external' }] };
    expect(describeBooks(m, { a: 2048 }).map((b) => b.label)).toEqual([
      'a (on this server’s disk, 2.0 KB)', 'b (in object storage)',
    ]);
  });

  test('the ticked notebooks that are not there yet go with the move', () => {
    const m = { notebooks: [{ slug: 'a', storage: 'local' }, { slug: 'b', storage: 'external' }, { slug: 'c', storage: 'local' }] };
    const all = new Set(['a', 'b', 'c', 'x']);
    expect(booksFor(m, all, true)).toEqual(['a', 'c']);
    expect(booksFor(m, all, false)).toEqual(['b']);
    expect(booksFor(m, new Set(), true)).toEqual([]);
    expect(booksFor(null, all, true)).toEqual([]);
  });
});

function dom() {
  document.body.innerHTML = `
    <p id="st"></p><fieldset id="books" hidden></fieldset><button id="back" hidden></button><p id="backtxt"></p><button id="backstart" hidden></button>
    <button id="plan" hidden></button><p id="pt"></p><button id="start" hidden></button>
    <div id="prog" hidden><progress id="bar" max="100"></progress><p id="ptxt"></p><button id="resume" hidden></button></div>
    <div id="cl" hidden><p id="cltxt"></p><button id="clrun" hidden></button><button id="clkeep"></button></div>`;
  const $ = (id) => document.getElementById(id);
  return {
    status: $('st'), books: $('books'), backBtn: $('back'), backText: $('backtxt'), backStart: $('backstart'), planBtn: $('plan'),
    planText: $('pt'), start: $('start'), progress: $('prog'), bar: $('bar'), progressText: $('ptxt'), resume: $('resume'),
    cleanup: $('cl'), cleanupText: $('cltxt'), cleanupRun: $('clrun'), cleanupKeep: $('clkeep'),
  };
}

const MIXED = {
  effective: 'mixed', s3Configured: true, reverse: { available: true },
  notebooks: [{ slug: 'a', storage: 'local' }, { slug: 'b', storage: 'external' }, { slug: 'c', storage: 'local' }],
};

function server(extra = {}) {
  const calls = [];
  const f = jest.fn(async (url, init) => {
    calls.push([init.method, url, init.body ? JSON.parse(init.body) : undefined]);
    if (url.endsWith('/mode')) return reply({ ...MIXED, ...extra });
    if (url.endsWith('/to-external/plan')) {
      return reply({ objects: 3, bytes: 30, estimateSeconds: 1, notebooks: [{ slug: 'a', bytes: 10 }, { slug: 'c', bytes: 20 }, null, { bytes: 1 }, { slug: 'z', bytes: 'x' }] });
    }
    if (url.endsWith('/to-local/plan')) return reply({ objects: 1, bytes: 5, needBytes: 0, estimateSeconds: 1, notebooks: [{ slug: 'b', bytes: 5 }] });
    return reply({ migrating: true });
  });
  return { f, calls };
}

describe('the checklist in the panel', () => {
  test('lists the notebooks, remembers the ticks and learns sizes from a plan', async () => {
    const els = dom();
    const { f } = server();
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    expect(els.books.hidden).toBe(false);
    const boxes = () => [...els.books.querySelectorAll('input')];
    expect(boxes().map((b) => b.dataset.slug)).toEqual(['a', 'b', 'c']);
    expect(boxes().every((b) => !b.disabled && !b.checked)).toBe(true);
    boxes()[0].checked = true; boxes()[0].dispatchEvent(new Event('change'));
    boxes()[2].checked = true; boxes()[2].dispatchEvent(new Event('change'));
    boxes()[2].checked = false; boxes()[2].dispatchEvent(new Event('change'));
    expect(p.picked()).toEqual(['a']);
    await p.refresh();
    expect(boxes()[0].checked).toBe(true);
    await p.plan();
    expect(els.books.textContent).toContain('a (on this server’s disk, 10 B)');
    expect(els.books.textContent).toContain('c (on this server’s disk, 20 B)');
    expect(els.books.textContent).not.toContain('z (');
  });

  test('the plan and the start of a move go to the ticked notebooks of that direction', async () => {
    const els = dom();
    const { f, calls } = server();
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    const tickBox = (slug, on) => {
      const box = els.books.querySelector(`input[data-slug="${slug}"]`);
      box.checked = on; box.dispatchEvent(new Event('change'));
    };
    tickBox('a', true); tickBox('b', true);
    await p.plan();
    await p.start();
    expect(calls.filter((c) => c[1].includes('to-external')).map((c) => c[2])).toEqual([{ notebooks: ['a'] }, { confirm: true, notebooks: ['a'] }]);
    await p.backPlan();
    await p.backStart();
    expect(calls.filter((c) => c[1].includes('to-local')).map((c) => c[2])).toEqual([{ notebooks: ['b'] }, { confirm: true, notebooks: ['b'] }]);
  });

  test('nothing ticked means every notebook, and a tick with nothing to move says so', async () => {
    const els = dom();
    const { f, calls } = server();
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    await p.plan();
    await p.backPlan();
    expect(calls.filter((c) => c[0] === 'POST').map((c) => c[2])).toEqual([{}, {}]);
    const box = els.books.querySelector('input[data-slug="b"]');
    box.checked = true; box.dispatchEvent(new Event('change'));
    expect(await p.plan()).toBeNull();
    expect(els.planText.textContent).toMatch(/None of the ticked notebooks is on this server/);
    const other = els.books.querySelector('input[data-slug="a"]');
    other.checked = true; other.dispatchEvent(new Event('change'));
    box.checked = false; box.dispatchEvent(new Event('change'));
    expect(await p.backPlan()).toBeNull();
    expect(els.backText.textContent).toMatch(/None of the ticked notebooks is in object storage/);
    expect(calls.filter((c) => c[0] === 'POST')).toHaveLength(2);
  });

  test('the checklist is locked while a move runs and hidden with one notebook', async () => {
    const els = dom();
    const { f } = server({ migration: { state: 'running', objects: 1, totalObjects: 2, notebooks: ['a'] } });
    const p = createStoragePanel(els, { fetchFn: f, setTimer: () => 1, clearTimer: () => {} });
    await p.refresh();
    expect(els.books.querySelectorAll('input:disabled')).toHaveLength(3);
    expect(els.status.textContent).toBe('Notes (a) are being copied to object storage.');
    p.stop();
    const one = createStoragePanel(dom(), { fetchFn: jest.fn(async () => reply({ effective: 'local', s3Configured: true, notebooks: [{ slug: 'a', storage: 'local' }] })) });
    await one.refresh();
    expect(document.getElementById('books').hidden).toBe(true);
  });

  test('changing a tick after a plan withdraws the plan: no start, no plan text, and the start sends what is ticked', async () => {
    const els = dom();
    const { f, calls } = server();
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    const tickBox = (slug, on) => {
      const box = els.books.querySelector(`input[data-slug="${slug}"]`);
      box.checked = on; box.dispatchEvent(new Event('change'));
    };
    tickBox('a', true);
    await p.plan();
    await p.backPlan();
    expect(els.start.hidden).toBe(false);
    expect(els.planText.textContent).not.toBe('');
    tickBox('c', true);
    expect(els.start.hidden).toBe(true);
    expect(els.planText.textContent).toBe('');
    expect(els.backStart.hidden).toBe(true);
    expect(els.backText.textContent).toBe('');
    // the plan is asked again for the set that is ticked, and only then can it start
    await p.plan();
    expect(els.start.hidden).toBe(false);
    tickBox('a', false);
    await p.start();
    expect(calls.filter((c) => c[1].endsWith('start') && c[1].includes('external')).map((c) => c[2])).toEqual([{ confirm: true, notebooks: ['c'] }]);
    tickBox('b', true);
    await p.backStart();
    expect(calls.filter((c) => c[1].endsWith('start') && c[1].includes('local')).map((c) => c[2])).toEqual([{ confirm: true, notebooks: ['b'] }]);
  });

  test('a resume carries on the recorded move whatever is ticked', async () => {
    const els = dom();
    const { f, calls } = server({ migration: { state: 'failed', kind: 'to_external', notebooks: ['a'], objects: 1, totalObjects: 2 } });
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    await p.resume();
    expect(calls.find((c) => c[1].endsWith('/to-external/start'))[2]).toEqual({ confirm: true });
  });
});
