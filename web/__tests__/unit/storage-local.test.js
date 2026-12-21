/** @jest-environment jsdom */
import { jest } from '@jest/globals';
import {
  readMode, planToExternal, startToExternal, declineToExternal, runCleanup, declineCleanup,
  humanBytes, humanDuration, describeMode, describePlan, describeProgress, describeCleanup,
  createStoragePanel, askToMove,
} from '../../lib/storage-local.js';

const reply = (data, ok = true, status = ok ? 200 : 409) => ({ ok, status, json: async () => data });

describe('calls', () => {
  test('reads send no body and no CSRF header; posts carry both', async () => {
    const f = jest.fn(async () => reply({ ok: 1 }));
    await readMode(f);
    expect(f.mock.calls[0][0]).toBe('/api/v1/storage/mode');
    expect(f.mock.calls[0][1].method).toBe('GET');
    expect(f.mock.calls[0][1].headers['X-CSRF-Token']).toBeUndefined();
    await startToExternal(f);
    expect(f.mock.calls[1][1].body).toBe(JSON.stringify({ confirm: true }));
    expect(f.mock.calls[1][1].headers['X-CSRF-Token']).toBe('1');
    await planToExternal(f);
    await declineToExternal(f);
    await runCleanup(f);
    await declineCleanup(f);
    expect(f.mock.calls.map((c) => c[0])).toEqual([
      '/api/v1/storage/mode', '/api/v1/storage/to-external/start', '/api/v1/storage/to-external/plan',
      '/api/v1/storage/to-external/decline', '/api/v1/storage/cleanup', '/api/v1/storage/cleanup/decline',
    ]);
  });

  test('every call uses the page fetch by default', async () => {
    const g = global.fetch;
    global.fetch = jest.fn(async () => reply({}));
    try {
      await readMode(); await planToExternal(); await startToExternal();
      await declineToExternal(); await runCleanup(); await declineCleanup();
      expect(global.fetch).toHaveBeenCalledTimes(6);
    } finally {
      global.fetch = g;
    }
  });

  test('an error carries the server message, code and status', async () => {
    const f = async () => reply({ error: 'nope', code: 'confirm_required' }, false, 400);
    await expect(startToExternal(f)).rejects.toMatchObject({ message: 'nope', code: 'confirm_required', status: 400 });
    const g = async () => reply({ reason: 'store_read_only' }, false, 409);
    await expect(runCleanup(g)).rejects.toThrow('store_read_only');
    const h = async () => ({ ok: false, status: 500, json: async () => { throw new Error('x'); } });
    await expect(readMode(h)).rejects.toThrow('HTTP 500');
  });
});

describe('text', () => {
  test('bytes and durations', () => {
    expect(humanBytes(-1)).toBe('—');
    expect(humanBytes(NaN)).toBe('—');
    expect(humanBytes(10)).toBe('10 B');
    expect(humanBytes(1536)).toBe('1.5 KB');
    expect(humanBytes(20 * 1024 * 1024)).toBe('20 MB');
    expect(humanBytes(5 * 1024 ** 4)).toBe('5.0 TB');
    expect(humanDuration(5)).toBe('5 s');
    expect(humanDuration(600)).toBe('10 min');
    expect(humanDuration(4000)).toBe('1 h 7 min');
    expect(humanDuration('x')).toBe('0 s');
  });

  test('mode lines', () => {
    expect(describeMode(null)).toMatch(/not available/);
    expect(describeMode({ migration: { state: 'running' } })).toMatch(/being copied/);
    expect(describeMode({ migration: { state: 'complete' } })).toMatch(/Restart/);
    expect(describeMode({ migration: { state: 'failed' } })).toMatch(/paused/);
    expect(describeMode({ effective: 'external' })).toMatch(/stored in object storage/);
    expect(describeMode({ effective: 'local', s3Configured: false })).toMatch(/not configured/);
    expect(describeMode({ effective: 'local', s3Configured: true })).toMatch(/can take them over/);
  });

  test('plan, progress and cleanup', () => {
    expect(describePlan(null)).toBe('');
    expect(describePlan({ objects: 3, bytes: 2048, estimateSeconds: 30, notebooks: [{}] })).toMatch(/3 objects \(2\.0 KB\) in 1 notebook, about 30 s/);
    expect(describePlan({ objects: 3, bytes: 1, estimateSeconds: 1, notebooks: [{}, {}] })).toMatch(/2 notebooks/);
    expect(describePlan({ objects: 0, bytes: 0, estimateSeconds: 1 })).toMatch(/0 notebooks/);
    expect(describeProgress(null)).toEqual({ text: '', percent: 0 });
    expect(describeProgress({ objects: 5, totalObjects: 10, bytes: 1, totalBytes: 2, state: 'running' }).percent).toBe(50);
    expect(describeProgress({ objects: 0, totalObjects: 0, state: 'complete' }).percent).toBe(100);
    expect(describeProgress({ objects: 0, totalObjects: 0, state: 'running' }).percent).toBe(0);
    expect(describeProgress({ objects: 99, totalObjects: 10, state: 'running' }).percent).toBe(100);
    expect(describeProgress({ objects: 1, totalObjects: 2, state: 'failed', reason: 'verify' }).text).toMatch(/did not read back/);
    expect(describeProgress({ objects: 1, totalObjects: 2, state: 'failed', reason: 'zzz' }).text).toMatch(/an error/);
    expect(describeCleanup(null)).toBe('');
    expect(describeCleanup({ offered: false })).toBe('');
    expect(describeCleanup({ offered: true, files: 0 })).toMatch(/already gone/);
    expect(describeCleanup({ offered: true, files: 1, bytes: 10 })).toMatch(/1 attachment file \(10 B\)/);
    expect(describeCleanup({ offered: true, files: 2, bytes: 10 })).toMatch(/2 attachment files/);
  });
});

function panelDom() {
  document.body.innerHTML = `
    <p id="st"></p><button id="plan" hidden></button><p id="pt"></p><button id="start" hidden></button>
    <div id="prog" hidden><progress id="bar" max="100"></progress><p id="ptxt"></p><button id="resume" hidden></button></div>
    <div id="cl" hidden><p id="cltxt"></p><button id="clrun" hidden></button><button id="clkeep"></button></div>`;
  const $ = (id) => document.getElementById(id);
  return {
    status: $('st'), planBtn: $('plan'), planText: $('pt'), start: $('start'), progress: $('prog'), bar: $('bar'),
    progressText: $('ptxt'), resume: $('resume'), cleanup: $('cl'), cleanupText: $('cltxt'), cleanupRun: $('clrun'), cleanupKeep: $('clkeep'),
  };
}

describe('panel', () => {
  const routes = (table) => jest.fn(async (url, init) => {
    const r = table[`${init.method} ${url}`];
    if (!r) return reply({ error: 'x' }, false, 404);
    return typeof r === 'function' ? r() : reply(r);
  });

  test('offers the plan when object storage is configured and notes are local', async () => {
    const els = panelDom();
    const f = routes({
      'GET /api/v1/storage/mode': { effective: 'local', s3Configured: true },
      'POST /api/v1/storage/to-external/plan': { objects: 2, bytes: 10, estimateSeconds: 2, notebooks: [{ slug: 'a' }] },
      'POST /api/v1/storage/to-external/start': { migrating: true },
    });
    const toast = jest.fn();
    const p = createStoragePanel(els, { fetchFn: f, toast });
    await p.refresh();
    expect(els.planBtn.hidden).toBe(false);
    expect(els.progress.hidden).toBe(true);
    els.planBtn.click();
    await new Promise((r) => setTimeout(r, 0));
    expect(els.planText.textContent).toMatch(/2 objects/);
    expect(els.start.hidden).toBe(false);
    els.start.click();
    await new Promise((r) => setTimeout(r, 0));
    expect(toast).toHaveBeenCalledWith(expect.stringMatching(/Writes are paused/));
    expect(els.start.hidden).toBe(true);
  });

  test('a refused plan or start is explained', async () => {
    const els = panelDom();
    const f = routes({
      'GET /api/v1/storage/mode': { effective: 'local', s3Configured: true },
      'POST /api/v1/storage/to-external/plan': () => reply({ error: 'a conversion is running' }, false, 409),
      'POST /api/v1/storage/to-external/start': () => reply({ error: 'busy' }, false, 409),
    });
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    expect(await p.plan()).toBeNull();
    expect(els.planText.textContent).toBe('Not possible: a conversion is running');
    await p.start();
    expect(els.planText.textContent).toBe('Not started: busy');
  });

  test('shows progress, polls while running and offers a resume after a failure', async () => {
    const els = panelDom();
    let state = 'running';
    const f = routes({
      'GET /api/v1/storage/mode': () => reply({
        effective: 'local', s3Configured: true,
        migration: { state, objects: 1, totalObjects: 4, bytes: 1, totalBytes: 4, reason: state === 'failed' ? 'verify' : '' },
      }),
    });
    const timers = [];
    const p = createStoragePanel(els, { fetchFn: f, setTimer: (fn) => { timers.push(fn); return timers.length; }, clearTimer: () => {} });
    await p.refresh();
    expect(els.progress.hidden).toBe(false);
    expect(els.bar.value).toBe(25);
    expect(els.planBtn.hidden).toBe(true);
    expect(els.resume.hidden).toBe(true);
    expect(timers).toHaveLength(1);
    state = 'failed';
    await p.refresh();
    expect(els.resume.hidden).toBe(false);
    expect(els.progressText.textContent).toMatch(/stopped/);
    expect(timers).toHaveLength(1);
    p.stop();
  });

  test('not configured or already external: no move is offered; an unreadable mode is tolerated', async () => {
    const els = panelDom();
    let body = { effective: 'local', s3Configured: false };
    const f = jest.fn(async () => reply(body));
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    expect(els.planBtn.hidden).toBe(true);
    body = { effective: 'external', s3Configured: true };
    await p.refresh();
    expect(els.planBtn.hidden).toBe(true);
    const bad = createStoragePanel(panelDom(), { fetchFn: async () => reply({}, false, 500) });
    expect(await bad.refresh()).toBeNull();
  });

  test('the cleanup is shown, run and declined', async () => {
    const els = panelDom();
    let offered = true;
    const f = routes({
      'GET /api/v1/storage/mode': () => reply({ effective: 'external', s3Configured: true, cleanup: { offered, files: offered ? 3 : 0, bytes: 30 } }),
      'POST /api/v1/storage/cleanup': () => { offered = false; return reply({ removed: 3 }); },
      'POST /api/v1/storage/cleanup/decline': () => reply({ declined: true }),
    });
    const toast = jest.fn();
    const p = createStoragePanel(els, { fetchFn: f, toast });
    await p.refresh();
    expect(els.cleanup.hidden).toBe(false);
    expect(els.cleanupRun.hidden).toBe(false);
    els.cleanupRun.click();
    await new Promise((r) => setTimeout(r, 0));
    expect(toast).toHaveBeenCalledWith('Removed 3 local attachment copies.');
    expect(els.cleanup.hidden).toBe(true);
    await p.keepLocal();
    for (const [body, text] of [
      [{ removed: 1, skipped: 1, failed: 1, left: 1 }, 'Removed 1 local attachment copies; 2 kept.'],
      [{ removed: 2, left: 4 }, 'Removed 2 local attachment copies; 4 kept.'],
    ]) {
      const t2 = jest.fn();
      const q = createStoragePanel(panelDom(), {
        fetchFn: routes({
          'GET /api/v1/storage/mode': { effective: 'external', cleanup: { offered: true, files: 1, bytes: 1 } },
          'POST /api/v1/storage/cleanup': () => reply(body),
        }),
        toast: t2,
      });
      await q.cleanup();
      expect(t2).toHaveBeenCalledWith(text);
    }
    const failing = createStoragePanel(panelDom(), {
      fetchFn: routes({
        'GET /api/v1/storage/mode': { effective: 'external', cleanup: { offered: true, files: 1, bytes: 1 } },
        'POST /api/v1/storage/cleanup': () => reply({ error: 'store down' }, false, 502),
        'POST /api/v1/storage/cleanup/decline': () => reply({}, false, 500),
      }),
      toast,
    });
    await failing.refresh();
    await failing.cleanup();
    expect(toast).toHaveBeenCalledWith('Cleanup stopped: store down', true);
    await failing.keepLocal();
  });

  test('a panel with missing optional elements still paints', async () => {
    const els = { status: document.createElement('p'), cleanupText: document.createElement('p'), progressText: document.createElement('p'), bar: document.createElement('progress') };
    const p = createStoragePanel(els, { fetchFn: async () => reply({ effective: 'local', s3Configured: true, migration: { state: 'failed', objects: 0, totalObjects: 0 }, cleanup: { offered: true, files: 1 } }), setTimer: () => 1, clearTimer: () => {} });
    await p.refresh();
    expect(els.status.textContent).toMatch(/paused/);
  });

  test('default timers and toast work without injection', async () => {
    const els = panelDom();
    const g = global.fetch;
    global.fetch = jest.fn(async () => reply({ effective: 'local', s3Configured: true, migration: { state: 'running', objects: 0, totalObjects: 1 } }));
    jest.useFakeTimers();
    try {
      const p = createStoragePanel(els);
      await p.refresh();
      expect(p.mode().effective).toBe('local');
      els.cleanupRun.click();
      p.stop();
      jest.runOnlyPendingTimers();
    } finally {
      jest.useRealTimers();
      global.fetch = g;
    }
  });
});

describe('askToMove', () => {
  test('nothing to ask without the ask flag', async () => {
    const dialog = jest.fn();
    expect(await askToMove(null, dialog)).toBeNull();
    expect(await askToMove({ ask: false }, dialog)).toBeNull();
    expect(dialog).not.toHaveBeenCalled();
  });

  test('yes opens the review, no is remembered by the server', async () => {
    const f = jest.fn(async () => reply({ declined: true }));
    expect(await askToMove({ ask: true }, async () => ({}), f)).toBe(true);
    expect(f).not.toHaveBeenCalled();
    expect(await askToMove({ ask: true }, async () => null, f)).toBe(false);
    expect(f.mock.calls[0][0]).toBe('/api/v1/storage/to-external/decline');
    const bad = jest.fn(async () => reply({}, false, 500));
    expect(await askToMove({ ask: true }, async () => null, bad)).toBe(false);
  });
});
