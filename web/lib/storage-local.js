/**
 * Settings, Server: move the notes from this server's disk to object storage
 * (#358, ADR 0007) and back (#359). The server plans, copies, verifies and
 * pauses writes; this file asks the owner, shows the plan and the progress,
 * and offers the cleanup of the local attachment copies once everything is
 * verified. Going back shows the bytes needed against the free space and the
 * reason when they do not fit. Counts and codes only: no key, endpoint or
 * credential is ever shown.
 */

const BASE = '/api/v1/storage';

async function call(url, method, body, f) {
  const init = { method, headers: { Accept: 'application/json' } };
  if (body !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  if (method !== 'GET') init.headers['X-CSRF-Token'] = '1';
  const r = await f(url, init);
  const data = await r.json().catch(() => ({}));
  if (!r.ok) {
    const err = new Error(data.error || data.reason || `HTTP ${r.status}`);
    err.code = data.code;
    err.status = r.status;
    err.needBytes = data.needBytes;
    err.freeBytes = data.freeBytes;
    err.requiredBytes = data.requiredBytes;
    err.slugs = data.slugs;
    throw err;
  }
  return data;
}

export const readMode = (f = fetch) => call(`${BASE}/mode`, 'GET', undefined, f);
// A move covers the notebooks named (#360); none named means every notebook
// that is not yet where the move goes.
const scoped = (body, notebooks) => (notebooks && notebooks.length ? { ...body, notebooks } : body);

export const planToExternal = (f = fetch, notebooks) => call(`${BASE}/to-external/plan`, 'POST', scoped({}, notebooks), f);
export const startToExternal = (f = fetch, notebooks) => call(`${BASE}/to-external/start`, 'POST', scoped({ confirm: true }, notebooks), f);
export const declineToExternal = (f = fetch) => call(`${BASE}/to-external/decline`, 'POST', {}, f);
export const planToLocal = (f = fetch, notebooks) => call(`${BASE}/to-local/plan`, 'POST', scoped({}, notebooks), f);
export const startToLocal = (f = fetch, replace = false, notebooks) => call(`${BASE}/to-local/start`, 'POST', scoped(replace ? { confirm: true, replace: true } : { confirm: true }, notebooks), f);
export const runCleanup = (f = fetch) => call(`${BASE}/cleanup`, 'POST', { confirm: true }, f);
export const declineCleanup = (f = fetch) => call(`${BASE}/cleanup/decline`, 'POST', {}, f);

export function humanBytes(n) {
  if (!Number.isFinite(n) || n < 0) return '—';
  if (n < 1024) return `${n} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i += 1; }
  return `${v >= 10 ? Math.round(v) : v.toFixed(1)} ${units[i]}`;
}

export function humanDuration(seconds) {
  const s = Math.max(0, Math.round(Number(seconds) || 0));
  if (s < 60) return `${s} s`;
  const m = Math.round(s / 60);
  if (m < 60) return `${m} min`;
  const h = Math.floor(m / 60);
  return `${h} h ${m % 60} min`;
}

const REASONS = {
  verify: 'a copied object did not read back the same',
  source_changed: 'the source changed',
  timeout: 'the object store did not answer in time',
  access_denied: 'the object store refused access',
  unavailable: 'the object store is not reachable',
  local_write: 'could not write to this server\u2019s disk',
  not_configured: 'object storage is not configured',
  unsupported: 'this kind of move is not supported',
  insufficient_space: 'there is not enough free space on this server\u2019s disk',
};

/** " (a, b)" for a move limited to some notebooks, "" for the whole server. */
function scopeOf(mig) {
  return Array.isArray(mig?.notebooks) && mig.notebooks.length ? ` (${mig.notebooks.join(', ')})` : '';
}

/** The one-line status of where the notes live. */
export function describeMode(m) {
  if (!m) return 'Storage status is not available.';
  const back = m.migration && m.migration.kind === 'to_local';
  const scope = scopeOf(m.migration);
  if (m.migration && m.migration.state === 'running') {
    return back ? `Notes${scope} are being copied back to this server\u2019s disk.` : `Notes${scope} are being copied to object storage.`;
  }
  if (m.migration && m.migration.state === 'complete') {
    return back
      ? `The copy${scope} is verified. Restart NoteRoot to switch back to this server\u2019s disk. The object storage copy stays as it is.`
      : `The copy${scope} is verified. Restart NoteRoot to switch to object storage.`;
  }
  if (m.migration && m.migration.state === 'failed') {
    return `The copy${scope} stopped. Writes${scope ? ' to those notebooks' : ''} stay paused until it is resumed or cancelled.`;
  }
  if (m.effective === 'mixed') return 'Some notebooks are stored in object storage, the others on this server\u2019s disk.';
  if (m.effective === 'external') return 'Notes are stored in object storage.';
  if (!m.s3Configured) return 'Notes are stored on this server\u2019s disk. Object storage is not configured.';
  return 'Notes are stored on this server\u2019s disk. Object storage is configured and can take them over.';
}

/** The plan the owner confirms: what is copied, how long it may take. */
export function describePlan(p) {
  if (!p) return '';
  const nb = Array.isArray(p.notebooks) ? p.notebooks.length : 0;
  return `${p.objects} objects (${humanBytes(p.bytes)}) in ${nb} notebook${nb === 1 ? '' : 's'}, about ${humanDuration(p.estimateSeconds)}. `
    + 'Writes are paused while it copies. Your files on this disk are not changed or removed.';
}

const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

/**
 * The notebooks of the checklist (#360): slug, where its notes live and, once
 * a plan told, how much a move of it copies. Empty unless there is more than
 * one notebook to choose from.
 */
export function describeBooks(m, sizes = {}) {
  const list = Array.isArray(m?.notebooks) ? m.notebooks : [];
  if (list.length < 2) return [];
  return list.map((b) => {
    const where = b.storage === 'external' ? 'in object storage' : 'on this server’s disk';
    const size = Number.isFinite(sizes[b.slug]) ? `, ${humanBytes(sizes[b.slug])}` : '';
    return { slug: b.slug, storage: b.storage, label: `${b.slug} (${where}${size})` };
  });
}

/** Where the checked notebooks go: the checked ones that are not there yet. */
export function booksFor(m, picked, toExternal) {
  const from = toExternal ? 'local' : 'external';
  const list = Array.isArray(m?.notebooks) ? m.notebooks : [];
  return list.filter((b) => picked.has(b.slug) && b.storage === from).map((b) => b.slug);
}

/** The plan of the move back: what is written, whether it fits, how long. */
export function describeBackPlan(p) {
  if (!p) return '';
  let text;
  if (!p.needBytes) {
    text = 'Everything is already on this disk; the move only verifies it. Writes are paused for a moment.';
  } else {
    text = `${humanBytes(p.needBytes)} (${p.needObjects} of ${p.objects} objects) will be written to this server\u2019s disk, about ${humanDuration(p.estimateSeconds)}. `;
    text += p.spaceChecked
      ? `Free space: ${humanBytes(p.freeBytes)} (${humanBytes(p.requiredBytes)} are needed with a safety margin). `
      : 'The free space could not be measured on this system. ';
    text += 'Writes are paused while it copies. The object storage copy is not changed or removed.';
  }
  if (p.replacedObjects > 0) {
    text += ` ${plural(p.replacedObjects, 'file')} on this disk differ from the copy in object storage and will be replaced by it`
      + ` (${p.newObjects || 0} new). Changes made directly on the disk, outside NoteRoot, would be lost.`;
  }
  if (p.skippedObjects > 0) {
    text += ` ${plural(p.skippedObjects, 'object')} in the store do not belong on this disk (unplaceable, orphaned or never uploaded) and ${p.skippedObjects === 1 ? 'stays' : 'stay'} there.`;
  }
  return text;
}

/** The label of the start button: a replace is named in it. */
export function backStartLabel(p) {
  const n = p?.replacedObjects || 0;
  return n > 0 ? `Copy and replace ${plural(n, 'file')}` : 'Copy the notes back now';
}

/** Why a move back was refused for lack of room, in the owner's words. */
export function describeSpaceError(e) {
  if (!e || e.code !== 'insufficient_space') return '';
  return `Not enough free space: the move needs ${humanBytes(e.needBytes)} (${humanBytes(e.requiredBytes)} with a safety margin) `
    + `but only ${humanBytes(e.freeBytes)} is free on this server\u2019s disk. Free some space and review the move again.`;
}

/** Progress of a recorded migration: text and a 0-100 percentage. */
export function describeProgress(mig) {
  if (!mig) return { text: '', percent: 0 };
  const total = mig.totalObjects || 0;
  const done = mig.objects || 0;
  const percent = total > 0 ? Math.min(100, Math.floor((done * 100) / total)) : (mig.state === 'complete' ? 100 : 0);
  let text = `${done} of ${total} objects (${humanBytes(mig.bytes)} of ${humanBytes(mig.totalBytes)})`;
  if (mig.state === 'failed') text += `, stopped: ${REASONS[mig.reason] || 'an error'}`;
  return { text, percent };
}

/** The cleanup offer after a verified move. */
export function describeCleanup(c) {
  if (!c || !c.offered) return '';
  if (!c.files) return 'Every local attachment copy is already gone.';
  return `${c.files} attachment file${c.files === 1 ? '' : 's'} (${humanBytes(c.bytes)}) are also on this disk. `
    + 'Each one is compared with its copy in object storage before it is removed. Notes and history stay.';
}

/**
 * The panel in Settings > Server. `els` are the elements, `deps` the
 * injectables ({fetchFn, confirm, toast, poll, now}).
 */
export function createStoragePanel(els, deps = {}) {
  const f = deps.fetchFn || ((...a) => fetch(...a));
  const toast = deps.toast || (() => {});
  const setTimer = deps.setTimer || ((fn, ms) => setTimeout(fn, ms));
  const clearTimer = deps.clearTimer || ((t) => clearTimeout(t));
  let timer = null;
  let mode = null;
  let backReplace = false;
  // the checklist (#360): the notebooks the owner ticked and the sizes a plan told
  const picked = new Set();
  const sizes = {};

  const show = (el, on) => { if (el) el.hidden = !on; };

  // A plan is for the notebooks that were ticked when it was made: a change of
  // a tick withdraws it, so what moves is always what is shown ticked.
  function withdrawPlans() {
    show(els.start, false);
    show(els.backStart, false);
    els.planText.textContent = '';
    els.backText.textContent = '';
  }

  function paintBooks(locked) {
    if (!els.books) return;
    const books = describeBooks(mode, sizes);
    show(els.books, books.length > 0);
    els.books.replaceChildren();
    for (const b of books) {
      const label = document.createElement('label');
      label.className = 'sl-book';
      const box = document.createElement('input');
      box.type = 'checkbox';
      box.dataset.slug = b.slug;
      box.checked = picked.has(b.slug);
      box.disabled = locked;
      box.addEventListener('change', () => {
        if (box.checked) picked.add(b.slug); else picked.delete(b.slug);
        withdrawPlans();
      });
      label.append(box, ` ${b.label}`);
      els.books.append(label);
    }
  }

  const learnSizes = (p) => {
    if (Array.isArray(p?.notebooks)) {
      for (const b of p.notebooks) if (b && b.slug && Number.isFinite(b.bytes)) sizes[b.slug] = b.bytes;
    }
  };

  // The slugs of a move in a direction: the ticked notebooks that are not
  // there yet; none ticked means all.
  const scope = (toExternal) => (picked.size ? booksFor(mode, picked, toExternal) : []);

  function paint() {
    els.status.textContent = describeMode(mode);
    const running = mode?.migration && ['running', 'failed', 'complete'].includes(mode.migration.state);
    const can = !!mode && mode.s3Configured && mode.effective !== 'external' && !running;
    show(els.planBtn, can);
    show(els.backBtn, !!mode?.reverse?.available && !running);
    show(els.progress, !!running);
    paintBooks(!!running);
    if (running) {
      const p = describeProgress(mode.migration);
      els.progressText.textContent = p.text;
      els.bar.value = p.percent;
    }
    if (mode?.migration?.state === 'failed') {
      show(els.resume, true);
    } else {
      show(els.resume, false);
    }
    const cleanup = describeCleanup(mode?.cleanup);
    show(els.cleanup, !!cleanup);
    els.cleanupText.textContent = cleanup;
    show(els.cleanupRun, !!mode?.cleanup?.files);
  }

  async function refresh() {
    try {
      mode = await readMode(f);
    } catch {
      mode = null;
    }
    paint();
    clearTimer(timer);
    timer = mode?.migration?.state === 'running' ? setTimer(refresh, 2000) : null;
    return mode;
  }

  async function plan() {
    els.planText.textContent = 'Reading the notes\u2026';
    show(els.start, false);
    const books = scope(true);
    if (picked.size && !books.length) {
      els.planText.textContent = 'None of the ticked notebooks is on this server\u2019s disk.';
      return null;
    }
    try {
      const p = await planToExternal(f, books);
      learnSizes(p);
      paintBooks(false);
      els.planText.textContent = describePlan(p);
      show(els.start, true);
      return p;
    } catch (e) {
      els.planText.textContent = `Not possible: ${e.message}`;
      return null;
    }
  }

  async function start() {
    show(els.start, false);
    try {
      await startToExternal(f, scope(true));
      els.planText.textContent = '';
      toast('Copying the notes to object storage. Writes are paused until it is done.');
    } catch (e) {
      els.planText.textContent = `Not started: ${e.message}`;
    }
    return refresh();
  }

  async function backPlan() {
    els.backText.textContent = 'Reading the notes and measuring the free space\u2026';
    show(els.backStart, false);
    const books = scope(false);
    if (picked.size && !books.length) {
      els.backText.textContent = 'None of the ticked notebooks is in object storage.';
      return null;
    }
    try {
      const p = await planToLocal(f, books);
      learnSizes(p);
      paintBooks(false);
      els.backText.textContent = describeBackPlan(p);
      backReplace = p.replacedObjects > 0;
      els.backStart.textContent = backStartLabel(p);
      show(els.backStart, true);
      return p;
    } catch (e) {
      els.backText.textContent = describeSpaceError(e) || `Not possible: ${e.message}`;
      return null;
    }
  }

  async function backStart() {
    show(els.backStart, false);
    try {
      await startToLocal(f, backReplace, scope(false));
      els.backText.textContent = '';
      toast('Copying the notes back to this server\u2019s disk. Writes are paused until it is done.');
    } catch (e) {
      els.backText.textContent = describeSpaceError(e) || `Not started: ${e.message}`;
    }
    return refresh();
  }

  async function resume() {
    return mode?.migration?.kind === 'to_local' ? backStart() : start();
  }

  async function cleanup() {
    try {
      const r = await runCleanup(f);
      const kept = Math.max(r.left ?? 0, (r.skipped ?? 0) + (r.failed ?? 0));
      toast(`Removed ${r.removed} local attachment copies${kept > 0 ? `; ${kept} kept` : ''}.`);
    } catch (e) {
      toast(`Cleanup stopped: ${e.message}`, true);
    }
    return refresh();
  }

  async function keepLocal() {
    await declineCleanup(f).catch(() => {});
    return refresh();
  }

  els.planBtn?.addEventListener('click', plan);
  els.start?.addEventListener('click', start);
  els.resume?.addEventListener('click', resume);
  els.backBtn?.addEventListener('click', backPlan);
  els.backStart?.addEventListener('click', backStart);
  els.cleanupRun?.addEventListener('click', cleanup);
  els.cleanupKeep?.addEventListener('click', keepLocal);

  return {
    refresh, plan, start, backPlan, backStart, resume, cleanup, keepLocal, mode: () => mode, stop: () => clearTimer(timer),
    picked: () => [...picked],
  };
}

/**
 * The first-run question when object storage is configured and notes are on
 * the disk: resolves true to review the move, false when the owner keeps
 * the notes where they are (remembered by the server).
 */
export async function askToMove(m, dialog, f = fetch) {
  if (!m || !m.ask) return null;
  const res = await dialog({
    title: 'Move your notes to object storage?',
    message: 'Object storage is configured, but your notes are still on this server\u2019s disk.\n'
      + 'Moving copies them, checks every file and pauses writes while it runs. Nothing on this disk is removed unless you say so afterwards.\n'
      + 'If you keep them here, new notes stay on this disk. You can move later from Settings > Server.',
    okLabel: 'Review the move',
    cancelLabel: 'Keep them here',
  });
  if (res) return true;
  await declineToExternal(f).catch(() => {});
  return false;
}
