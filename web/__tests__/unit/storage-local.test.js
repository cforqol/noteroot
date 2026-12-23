/** @jest-environment jsdom */
import { jest } from '@jest/globals';
import {
  readMode, planToExternal, startToExternal, declineToExternal, runCleanup, declineCleanup,
  humanBytes, humanDuration, describeMode, describePlan, describeProgress, describeCleanup,
  planToLocal, startToLocal, describeBackPlan, describeSpaceError, backStartLabel,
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

  test('the move back posts to its own routes and an error keeps the space figures', async () => {
    const f = jest.fn(async () => reply({ ok: 1 }));
    await planToLocal(f);
    await startToLocal(f);
    expect(f.mock.calls.map((c) => c[0])).toEqual(['/api/v1/storage/to-local/plan', '/api/v1/storage/to-local/start']);
    expect(f.mock.calls[1][1].body).toBe(JSON.stringify({ confirm: true }));
    expect(f.mock.calls[1][1].headers['X-CSRF-Token']).toBe('1');
    await startToLocal(f, true);
    expect(f.mock.calls[2][1].body).toBe(JSON.stringify({ confirm: true, replace: true }));
    const short = async () => reply({ error: 'no room', code: 'insufficient_space', needBytes: 5, freeBytes: 2, requiredBytes: 9 }, false, 409);
    await expect(planToLocal(short)).rejects.toMatchObject({ code: 'insufficient_space', needBytes: 5, freeBytes: 2, requiredBytes: 9 });
  });

  test('every call uses the page fetch by default', async () => {
    const g = global.fetch;
    global.fetch = jest.fn(async () => reply({}));
    try {
      await readMode(); await planToExternal(); await startToExternal();
      await declineToExternal(); await runCleanup(); await declineCleanup();
      await planToLocal(); await startToLocal();
      expect(global.fetch).toHaveBeenCalledTimes(8);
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
    expect(describeMode({ migration: { state: 'running', kind: 'to_local' } })).toMatch(/copied back to this server/);
    expect(describeMode({ migration: { state: 'complete', kind: 'to_local' } })).toMatch(/switch back to this server.*stays as it is/);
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
    expect(describeProgress({ objects: 1, totalObjects: 2, state: 'failed', reason: 'insufficient_space' }).text).toMatch(/not enough free space/);
    expect(describeBackPlan(null)).toBe('');
    expect(describeBackPlan({ needBytes: 0, needObjects: 0, objects: 3 })).toMatch(/already on this disk/);
    const plan = { needBytes: 2048, needObjects: 2, objects: 5, estimateSeconds: 30, spaceChecked: true, freeBytes: 10 * 1024 * 1024, requiredBytes: 300 * 1024 * 1024 };
    expect(describeBackPlan(plan)).toMatch(/2\.0 KB \(2 of 5 objects\).*about 30 s.*Free space: 10 MB \(300 MB are needed with a safety margin\).*not changed or removed/);
    expect(describeBackPlan({ ...plan, spaceChecked: false })).toMatch(/could not be measured/);
    // what the move leaves in the store, and what it replaces on the disk, is said plainly
    expect(describeBackPlan({ ...plan, skippedObjects: 3 })).toMatch(/3 objects in the store do not belong on this disk \(unplaceable, orphaned or never uploaded\) and stay there\.$/);
    expect(describeBackPlan({ ...plan, skippedObjects: 1 })).toMatch(/1 object in the store do not belong on this disk \(unplaceable, orphaned or never uploaded\) and stays there\.$/);
    expect(describeBackPlan({ needBytes: 0, needObjects: 0, objects: 3, skippedObjects: 2 })).toMatch(/already on this disk.*2 objects in the store do not belong on this disk/);
    expect(describeBackPlan({ ...plan, skippedObjects: 0 })).not.toMatch(/do not belong on this disk/);
    expect(describeBackPlan({ ...plan, replacedObjects: 2, newObjects: 0 })).toMatch(/2 files on this disk differ from the copy in object storage and will be replaced by it \(0 new\)\. Changes made directly on the disk.*would be lost/);
    expect(describeBackPlan({ ...plan, replacedObjects: 1 })).toMatch(/1 file on this disk differ.*\(0 new\)/);
    expect(describeBackPlan({ ...plan, replacedObjects: 0 })).not.toMatch(/replaced/);
    expect(backStartLabel(null)).toBe('Copy the notes back now');
    expect(backStartLabel({ replacedObjects: 0 })).toBe('Copy the notes back now');
    expect(backStartLabel({ replacedObjects: 1 })).toBe('Copy and replace 1 file');
    expect(backStartLabel({ replacedObjects: 4 })).toBe('Copy and replace 4 files');
    expect(describeProgress({ objects: 1, totalObjects: 2, state: 'failed', reason: 'local_write' }).text).toMatch(/could not write to this server.s disk/);
    expect(describeProgress({ objects: 1, totalObjects: 2, state: 'failed', reason: 'local_write' }).text).not.toMatch(/object store is not reachable/);
    expect(describeSpaceError(null)).toBe('');
    expect(describeSpaceError({ code: 'other' })).toBe('');
    expect(describeSpaceError({ code: 'insufficient_space', needBytes: 2048, requiredBytes: 4096, freeBytes: 1024 }))
      .toMatch(/needs 2\.0 KB \(4\.0 KB with a safety margin\) but only 1\.0 KB is free/);
    expect(describeCleanup(null)).toBe('');
    expect(describeCleanup({ offered: false })).toBe('');
    expect(describeCleanup({ offered: true, files: 0 })).toMatch(/already gone/);
    expect(describeCleanup({ offered: true, files: 1, bytes: 10 })).toMatch(/1 attachment file \(10 B\)/);
    expect(describeCleanup({ offered: true, files: 2, bytes: 10 })).toMatch(/2 attachment files/);
  });
});

function panelDom() {
  document.body.innerHTML = `
    <p id="st"></p><button id="back" hidden></button><p id="backtxt"></p><button id="backstart" hidden></button>
    <button id="plan" hidden></button><p id="pt"></p><button id="start" hidden></button>
    <div id="prog" hidden><progress id="bar" max="100"></progress><p id="ptxt"></p><button id="resume" hidden></button></div>
    <div id="cl" hidden><p id="cltxt"></p><button id="clrun" hidden></button><button id="clkeep"></button></div>`;
  const $ = (id) => document.getElementById(id);
  return {
    status: $('st'), backBtn: $('back'), backText: $('backtxt'), backStart: $('backstart'), planBtn: $('plan'), planText: $('pt'), start: $('start'), progress: $('prog'), bar: $('bar'),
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

describe('panel, the move back', () => {
  const routes = (table) => jest.fn(async (url, init) => {
    const r = table[`${init.method} ${url}`];
    if (!r) return reply({ error: 'x' }, false, 404);
    return typeof r === 'function' ? r() : reply(r);
  });
  const tick = () => new Promise((r) => setTimeout(r, 0));
  const external = { effective: 'external', s3Configured: true, reverse: { available: true } };
  const plan = { objects: 5, needObjects: 2, needBytes: 2048, freeBytes: 5 * 1024 ** 3, requiredBytes: 3000, estimateSeconds: 4, spaceChecked: true };

  test('is offered only where the server says it is available and nothing runs', async () => {
    const els = panelDom();
    let body = external;
    const p = createStoragePanel(els, { fetchFn: async () => reply(body) });
    await p.refresh();
    expect(els.backBtn.hidden).toBe(false);
    expect(els.planBtn.hidden).toBe(true);
    body = { ...external, reverse: { available: false, reason: 'not_external' } };
    await p.refresh();
    expect(els.backBtn.hidden).toBe(true);
    body = { ...external, migration: { state: 'running', kind: 'to_local', objects: 0, totalObjects: 1 } };
    await p.refresh();
    expect(els.backBtn.hidden).toBe(true);
    body = { effective: 'external' };
    await p.refresh();
    expect(els.backBtn.hidden).toBe(true);
    p.stop();
  });

  test('plan shows the bytes against the free space, start announces the paused writes', async () => {
    const els = panelDom();
    const f = routes({
      'GET /api/v1/storage/mode': external,
      'POST /api/v1/storage/to-local/plan': plan,
      'POST /api/v1/storage/to-local/start': { migrating: true },
    });
    const toast = jest.fn();
    const p = createStoragePanel(els, { fetchFn: f, toast });
    await p.refresh();
    els.backBtn.click();
    await tick();
    expect(els.backText.textContent).toMatch(/2\.0 KB \(2 of 5 objects\).*Free space: 5\.0 GB/);
    expect(els.backStart.hidden).toBe(false);
    els.backStart.click();
    await tick();
    expect(toast).toHaveBeenCalledWith(expect.stringMatching(/back to this server.*Writes are paused/));
    expect(els.backStart.hidden).toBe(true);
    expect(els.backText.textContent).toBe('');
  });

  test('a plan that replaces files is named in the start button and the start says so', async () => {
    const els = panelDom();
    const start = jest.fn(() => reply({ migrating: true }));
    const f = routes({
      'GET /api/v1/storage/mode': external,
      'POST /api/v1/storage/to-local/plan': { ...plan, newObjects: 1, replacedObjects: 3, skippedObjects: 2 },
      'POST /api/v1/storage/to-local/start': start,
    });
    const p = createStoragePanel(els, { fetchFn: f, toast: () => {} });
    await p.refresh();
    await p.backPlan();
    expect(els.backText.textContent).toMatch(/3 files on this disk differ.*2 objects in the store do not belong on this disk/);
    expect(els.backStart.textContent).toBe('Copy and replace 3 files');
    await p.backStart();
    const sent = f.mock.calls.find((c) => c[0].endsWith('/to-local/start'));
    expect(JSON.parse(sent[1].body)).toEqual({ confirm: true, replace: true });
    // the next plan with nothing to replace puts the plain label and the plain confirm back
    f.mockClear();
    const g = routes({
      'GET /api/v1/storage/mode': external,
      'POST /api/v1/storage/to-local/plan': { ...plan, replacedObjects: 0 },
      'POST /api/v1/storage/to-local/start': { migrating: true },
    });
    const q = createStoragePanel(panelDom(), { fetchFn: g, toast: () => {} });
    await q.refresh();
    await q.backPlan();
    await q.backStart();
    expect(JSON.parse(g.mock.calls.find((c) => c[0].endsWith('/to-local/start'))[1].body)).toEqual({ confirm: true });
  });

  test('a start the server wants confirmed again shows its words', async () => {
    const els = panelDom();
    const f = routes({
      'GET /api/v1/storage/mode': external,
      'POST /api/v1/storage/to-local/plan': plan,
      'POST /api/v1/storage/to-local/start': () => reply({ error: 'some files would be replaced', code: 'replace_confirm_required' }, false, 400),
    });
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    await p.backPlan();
    await p.backStart();
    expect(els.backText.textContent).toBe('Not started: some files would be replaced');
  });

  test('not enough room is explained with the figures, at the plan and at the start', async () => {
    const els = panelDom();
    const short = () => reply({ error: 'no room', code: 'insufficient_space', needBytes: 2048, freeBytes: 1024, requiredBytes: 4096 }, false, 409);
    const f = routes({
      'GET /api/v1/storage/mode': external,
      'POST /api/v1/storage/to-local/plan': short,
      'POST /api/v1/storage/to-local/start': short,
    });
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    expect(await p.backPlan()).toBeNull();
    expect(els.backText.textContent).toMatch(/Not enough free space: the move needs 2\.0 KB .* but only 1\.0 KB is free/);
    expect(els.backStart.hidden).toBe(true);
    await p.backStart();
    expect(els.backText.textContent).toMatch(/Not enough free space/);
  });

  test('any other refusal is shown as it is', async () => {
    const els = panelDom();
    const f = routes({
      'GET /api/v1/storage/mode': external,
      'POST /api/v1/storage/to-local/plan': () => reply({ error: 'a conversion is running' }, false, 409),
      'POST /api/v1/storage/to-local/start': () => reply({ error: 'busy' }, false, 409),
    });
    const p = createStoragePanel(els, { fetchFn: f });
    await p.refresh();
    await p.backPlan();
    expect(els.backText.textContent).toBe('Not possible: a conversion is running');
    await p.backStart();
    expect(els.backText.textContent).toBe('Not started: busy');
  });

  test('a failed move back is resumed by the back route, a failed move out by its own', async () => {
    const calls = [];
    let kind = 'to_local';
    const f = jest.fn(async (url, init) => {
      calls.push(`${init.method} ${url}`);
      if (url.endsWith('/mode')) {
        return reply({ ...external, reverse: { available: false }, migration: { state: 'failed', kind, reason: 'insufficient_space', objects: 1, totalObjects: 3 } });
      }
      return reply({ migrating: true });
    });
    const els = panelDom();
    const p = createStoragePanel(els, { fetchFn: f, toast: () => {}, setTimer: () => 1, clearTimer: () => {} });
    await p.refresh();
    expect(els.progressText.textContent).toMatch(/not enough free space/);
    els.resume.click();
    await tick();
    expect(calls).toContain('POST /api/v1/storage/to-local/start');
    kind = 'to_external';
    await p.refresh();
    els.resume.click();
    await tick();
    expect(calls).toContain('POST /api/v1/storage/to-external/start');
  });

  test('a panel without the back elements still paints', async () => {
    const els = { status: document.createElement('p'), cleanupText: document.createElement('p'), progressText: document.createElement('p'), bar: document.createElement('progress') };
    const p = createStoragePanel(els, { fetchFn: async () => reply(external), setTimer: () => 1, clearTimer: () => {} });
    await p.refresh();
    expect(els.status.textContent).toMatch(/object storage/);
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
