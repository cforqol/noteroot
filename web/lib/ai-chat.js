// Browser client of the AI sidecar chat. It reaches the sidecar only through
// the noteroot proxy (the notebook's own ai/ routes). Same-origin JSON POSTs
// carry Content-Type: application/json, which is what noteroot's CSRF layer
// accepts (see lib/notes-api.js). Model text is untrusted: nothing here
// builds HTML.

const base = (slug) => `/n/${encodeURIComponent(slug)}/ai`;

const BANNERS = {
  no_provider: 'The assistant has no provider configured.',
  locked: 'This notebook is locked. Unlock it to ask questions.',
  daily_cap: 'The daily assistant limit is reached. Try again tomorrow.',
  monthly_cap: 'The monthly assistant limit is reached.',
  busy: 'The assistant is busy with another question. Try again shortly.',
  noteroot_unavailable: 'Noteroot is unreachable, so no answer can be given.',
  path_exists: 'A note with that name already exists. Choose another name.',
  bad_path: 'That name is not allowed. Use letters, digits, dot, dash and slashes under ai/.',
  write_failed: 'Noteroot could not be written. You can download the note instead.',
  write_refused: 'Noteroot refused the write. You can download the note instead.',
  nothing_to_save: 'There is no answer to save.',
  save_unavailable: 'Saving is not available right now. You can download the note instead.',
  unknown_run: 'This answer is no longer available to save.',
};

export function bannerFor(code, message) {
  return BANNERS[code] || message || 'The assistant could not answer.';
}

export async function aiAvailable(slug, fetchFn = globalThis.fetch) {
  try {
    const r = await fetchFn(`${base(slug)}/health`, { headers: { Accept: 'application/json' } });
    if (r.status !== 200 && r.status !== 503) return 'unavailable';
    let body = null;
    try { body = await r.json(); } catch { /* not JSON */ }
    // Without a sidecar the path falls through to noteroot's own notebook route
    // (200, no "notebook" key): only the sidecar's health body counts as ready.
    if (r.status === 200) return typeof body?.notebook === 'string' ? 'ready' : 'unavailable';
    return body?.code === 'no_provider' ? 'no_provider' : 'unavailable';
  } catch {
    return 'unavailable';
  }
}

function typedError(code, message, status) {
  return { error: { code, message: message || '', banner: bannerFor(code, message), status } };
}

// Resolves { runId } or { error: {code, message, banner, status} }; never throws.
export async function ask(slug, question, opts = {}, fetchFn = globalThis.fetch) {
  const payload = { question };
  if (opts.anchorPath) payload.anchor_path = opts.anchorPath;
  if (opts.anchorHeading) payload.anchor_heading = opts.anchorHeading;
  let r;
  try {
    r = await fetchFn(`${base(slug)}/chat`, {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal: opts.signal,
    });
  } catch {
    return typedError('network', 'network error', 0);
  }
  let body = null;
  try { body = await r.json(); } catch { /* not JSON */ }
  if (r.ok && typeof body?.run_id === 'string' && body.run_id) return { runId: body.run_id };
  if (r.ok) return typedError('bad_response', 'unexpected answer', r.status);
  return typedError(typeof body?.code === 'string' ? body.code : `http_${r.status}`, body?.error, r.status);
}

// Resolves { path, created, confidence, content } or { error: {...} }; never throws.
export async function saveRun(slug, runId, opts = {}, fetchFn = globalThis.fetch) {
  const payload = { question: opts.question };
  if (opts.path) payload.path = opts.path;
  if (opts.preview) payload.preview = true;
  let r;
  try {
    r = await fetchFn(`${base(slug)}/chat/${encodeURIComponent(runId)}/save`, {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
  } catch {
    return typedError('network', 'network error', 0);
  }
  let body = null;
  try { body = await r.json(); } catch { /* not JSON */ }
  if (r.ok && typeof body?.path === 'string' && body.path) {
    return {
      path: body.path,
      created: body.created === true,
      confidence: typeof body.confidence === 'string' ? body.confidence : '',
      content: typeof body.content === 'string' ? body.content : '',
    };
  }
  if (r.ok) return typedError('bad_response', 'unexpected answer', r.status);
  return typedError(typeof body?.code === 'string' ? body.code : `http_${r.status}`, body?.error, r.status);
}

export function streamUrl(slug, runId) {
  return `${base(slug)}/chat/${encodeURIComponent(runId)}/stream`;
}

export const runsUrl = (slug) => `${base(slug)}/runs`;

function parseBlock(block) {
  let name = 'message';
  const data = [];
  for (const line of block.split('\n')) {
    if (!line || line.startsWith(':')) continue;
    const c = line.indexOf(':');
    const field = c < 0 ? line : line.slice(0, c);
    let val = c < 0 ? '' : line.slice(c + 1);
    if (val.startsWith(' ')) val = val.slice(1);
    if (field === 'event') name = val;
    else if (field === 'data') data.push(val);
  }
  if (!data.length) return null;
  const raw = data.join('\n');
  try { return { name, data: JSON.parse(raw) }; } catch { return { name, data: raw }; }
}

// Async generator over an SSE body reader ({ read() } as from
// ReadableStream.getReader()); yields { name, data } with data JSON-parsed
// (raw string when it is not JSON). Unknown events are the reducer's to ignore.
export async function* parseSse(reader) {
  const decoder = new TextDecoder();
  let buf = '';
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });
    // a lone trailing CR may be half of a CRLF: hold it for the next chunk
    const held = buf.endsWith('\r') ? '\r' : '';
    if (held) buf = buf.slice(0, -1);
    buf = buf.replace(/\r\n?/g, '\n');
    let i = buf.indexOf('\n\n');
    while (i >= 0) {
      const ev = parseBlock(buf.slice(0, i));
      buf = buf.slice(i + 2);
      if (ev) yield ev;
      i = buf.indexOf('\n\n');
    }
    buf += held;
  }
  buf = (buf + decoder.decode()).replace(/\r\n?/g, '\n');
  const last = parseBlock(buf);
  if (last) yield last;
}

export function createChatState() {
  return {
    phase: 'idle', runId: '', sources: [], text: '', citations: [], degraded: false, error: null,
  };
}

export const MAX_SOURCES = 12;
export const MAX_CITATIONS = 20;

const str = (v) => (typeof v === 'string' ? v : '');
const num = (v) => (Number.isFinite(v) ? v : 0);

// Pure: returns a new state, never mutates. Unknown events leave it as is.
export function reduce(state, event) {
  const d = event?.data && typeof event.data === 'object' ? event.data : {};
  switch (event?.name) {
    case 'retrieval':
      return {
        ...state,
        phase: 'retrieving',
        degraded: d.degraded === true,
        sources: (Array.isArray(d.chunks) ? d.chunks : []).slice(0, MAX_SOURCES).map((c) => ({
          path: str(c?.path), lineStart: num(c?.line_start), lineEnd: num(c?.line_end),
        })),
      };
    case 'token':
      return { ...state, phase: 'answering', text: state.text + str(d.text) };
    case 'citation':
      if (state.citations.length >= MAX_CITATIONS) return state;
      return { ...state, citations: [...state.citations, { path: str(d.path), from: num(d.from), to: num(d.to) }] };
    case 'done':
      return state.phase === 'error' ? state : { ...state, phase: 'done' };
    case 'error': {
      const code = str(d.code) || 'error';
      const message = str(d.message);
      return { ...state, phase: 'error', error: { code, message, banner: bannerFor(code, message) } };
    }
    default:
      return state;
  }
}

export const citationTarget = (c) => ({ path: str(c?.path), from: num(c?.from), to: num(c?.to) });

// Model output is shown as text only (textContent), never HTML.
export const plainText = (s) => (typeof s === 'string' ? s : '');

const USAGE_FIELDS = [
  ['dayRuns', 'day_runs'], ['dayCap', 'day_cap'], ['dayUsd', 'day_usd'],
  ['monthRuns', 'month_runs'], ['monthUsd', 'month_usd'], ['monthCap', 'month_cap'],
];

// Resolves { usage: {dayRuns, dayCap, dayUsd, monthRuns, monthUsd, monthCap} } or
// { error }; never throws. Every number must be finite and >= 0.
export async function fetchUsage(slug, fetchFn = globalThis.fetch) {
  let r;
  try {
    r = await fetchFn(`${base(slug)}/usage`, { headers: { Accept: 'application/json' } });
  } catch {
    return { error: 'network' };
  }
  let body = null;
  try { body = await r.json(); } catch { /* not JSON */ }
  if (!r.ok) return { error: `http_${r.status}` };
  const usage = {};
  for (const [k, wire] of USAGE_FIELDS) {
    const v = body?.[wire];
    if (typeof v !== 'number' || !Number.isFinite(v) || v < 0) return { error: 'bad_response' };
    usage[k] = v;
  }
  return { usage };
}

const usd = (n) => `$${n.toFixed(2)}`;

// e.g. "Today: 3 runs of 200, $0.12. This month: $1.40 of $15.00"; a cap of 0 means none.
export function usageLine(u) {
  const runs = `${u.dayRuns} ${u.dayRuns === 1 ? 'run' : 'runs'}`;
  const today = `Today: ${runs}${u.dayCap > 0 ? ` of ${u.dayCap}` : ''}, ${usd(u.dayUsd)}.`;
  const month = `This month: ${usd(u.monthUsd)}${u.monthCap > 0 ? ` of ${usd(u.monthCap)}` : ''}`;
  return `${today} ${month}`;
}

// A note path from the stream is untrusted: only a plain relative path may be opened.
const hasControl = (p) => [...p].some((ch) => ch.charCodeAt(0) < 32 || ch.charCodeAt(0) === 127);
export function safeNotePath(p) {
  return typeof p === 'string' && p.length > 0 && p.length <= 1024
    && !p.startsWith('/') && !p.includes('..') && !p.includes(String.fromCharCode(92)) && !hasControl(p);
}
