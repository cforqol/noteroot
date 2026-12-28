import { jest } from '@jest/globals';
import {
  aiAvailable, ask, parseSse, createChatState, reduce, citationTarget, plainText,
  streamUrl, runsUrl, bannerFor, saveRun, fetchUsage, usageLine,
} from '../../lib/ai-chat.js';

const resp = (status, body, bad) => ({
  status, ok: status >= 200 && status < 300,
  json: async () => { if (bad) throw new Error('x'); return body; },
});

describe('aiAvailable', () => {
  const run = (f) => aiAvailable('my nb', f);
  test('ready, relative URL', async () => {
    const f = jest.fn(async () => resp(200, { notebook: 'my nb' }));
    expect(await run(f)).toBe('ready');
    expect(f.mock.calls[0][0]).toBe('/n/my%20nb/ai/health');
  });
  test.each([[404], [502], [500]])('%i unavailable', async (s) => {
    expect(await run(async () => resp(s, {}))).toBe('unavailable');
  });
  test('503 no_provider / other / unparsable', async () => {
    expect(await run(async () => resp(503, { code: 'no_provider' }))).toBe('no_provider');
    expect(await run(async () => resp(503, { code: 'x' }))).toBe('unavailable');
    expect(await run(async () => resp(503, null, true))).toBe('unavailable');
  });
  test('200 without the sidecar health body is unavailable', async () => {
    expect(await run(async () => resp(200, { name: 'nb', slug: 'nb' }))).toBe('unavailable');
    expect(await run(async () => resp(200, null, true))).toBe('unavailable');
  });
  test('network error never throws', async () => {
    expect(await run(async () => { throw new Error('down'); })).toBe('unavailable');
  });
});

describe('ask', () => {
  test('posts JSON and returns run id', async () => {
    const f = jest.fn(async () => resp(200, { run_id: 'r1' }));
    const out = await ask('nb', 'why?', { anchorPath: 'a.md', anchorHeading: 'H' }, f);
    expect(out).toEqual({ runId: 'r1' });
    const [url, init] = f.mock.calls[0];
    expect(url).toBe('/n/nb/ai/chat');
    expect(init.method).toBe('POST');
    expect(init.headers['Content-Type']).toBe('application/json');
    expect(JSON.parse(init.body)).toEqual({ question: 'why?', anchor_path: 'a.md', anchor_heading: 'H' });
  });
  test('omits empty anchors and defaults opts', async () => {
    const f = jest.fn(async () => resp(200, { run_id: 'r' }));
    await ask('nb', 'q', undefined, f);
    expect(JSON.parse(f.mock.calls[0][1].body)).toEqual({ question: 'q' });
  });
  test.each([
    [503, 'no_provider'], [429, 'daily_cap'], [429, 'monthly_cap'], [429, 'busy'],
    [423, 'locked'], [503, 'noteroot_unavailable'], [502, 'provider_unavailable'],
  ])('%i %s typed', async (s, code) => {
    const out = await ask('nb', 'q', {}, async () => resp(s, { code, error: 'msg' }));
    expect(out.error).toMatchObject({ code, message: 'msg', status: s });
    expect(out.error.banner).toBeTruthy();
  });
  test('non-JSON error body falls back to http code', async () => {
    const out = await ask('nb', 'q', {}, async () => resp(502, null, true));
    expect(out.error).toMatchObject({ code: 'http_502', message: '' });
  });
  test('2xx without run_id is bad_response', async () => {
    expect((await ask('nb', 'q', {}, async () => resp(200, {}))).error.code).toBe('bad_response');
    expect((await ask('nb', 'q', {}, async () => resp(200, null, true))).error.code).toBe('bad_response');
  });
  test('network error is typed', async () => {
    const out = await ask('nb', 'q', {}, async () => { throw new Error('x'); });
    expect(out.error.code).toBe('network');
  });
});

describe('urls and banners', () => {
  test('urls', () => {
    expect(streamUrl('nb', 'a/b')).toBe('/n/nb/ai/chat/a%2Fb/stream');
    expect(runsUrl('nb')).toBe('/n/nb/ai/runs');
  });
  test('banner fallbacks', () => {
    expect(bannerFor('zzz', 'hello')).toBe('hello');
    expect(bannerFor('zzz')).toMatch(/could not/);
  });
});

const readerOf = (chunks) => {
  const enc = new TextEncoder();
  let i = 0;
  return { read: async () => (i < chunks.length ? { value: enc.encode(chunks[i++]), done: false } : { done: true }) };
};
const collect = async (reader) => {
  const out = [];
  for await (const e of parseSse(reader)) out.push(e);
  return out;
};

describe('parseSse', () => {
  test('basic, comments, multi-line data, non-JSON, no-colon, no-data', async () => {
    const out = await collect(readerOf([
      ': hi\n\nevent: token\ndata: {"text":"a"}\n\n',
      'event: x\ndata: l1\ndata: l2\n\nevent: y\n\ndata\n\ndata:{"k":1}\n\n',
    ]));
    expect(out).toEqual([
      { name: 'token', data: { text: 'a' } },
      { name: 'x', data: 'l1\nl2' },
      { name: 'message', data: '' },
      { name: 'message', data: { k: 1 } },
    ]);
  });
  test('split byte by byte, CRLF, multibyte', async () => {
    const src = 'event: token\r\ndata: {"text":"é"}\r\n\r\nevent: done\r\ndata: {}\r\n\r\n';
    const bytes = new TextEncoder().encode(src);
    let i = 0;
    const reader = { read: async () => (i < bytes.length ? { value: bytes.slice(i, ++i), done: false } : { done: true }) };
    expect(await collect(reader)).toEqual([{ name: 'token', data: { text: 'é' } }, { name: 'done', data: {} }]);
  });
  test('final unterminated event is flushed; empty stream yields nothing', async () => {
    expect(await collect(readerOf(['event: done\ndata: {}']))).toEqual([{ name: 'done', data: {} }]);
    expect(await collect(readerOf([]))).toEqual([]);
  });
});

describe('reducer', () => {
  const ev = (name, data) => ({ name, data });
  test('sources available before first token', () => {
    let s = createChatState();
    expect(s.phase).toBe('idle');
    s = reduce(s, ev('retrieval', { chunks: [{ path: 'a.md', line_start: 1, line_end: 4 }, null], degraded: true }));
    expect(s.phase).toBe('retrieving');
    expect(s.text).toBe('');
    expect(s.sources).toEqual([{ path: 'a.md', lineStart: 1, lineEnd: 4 }, { path: '', lineStart: 0, lineEnd: 0 }]);
    expect(s.degraded).toBe(true);
  });
  test('tokens, citations, usage ignored, done; no mutation', () => {
    const s0 = createChatState();
    const s1 = reduce(s0, ev('token', { text: 'Hel' }));
    const s2 = reduce(s1, ev('token', { text: 'lo' }));
    const s3 = reduce(s2, ev('citation', { path: 'a.md', from: 2, to: 3 }));
    expect(s0.text).toBe('');
    expect(s3).toMatchObject({ phase: 'answering', text: 'Hello', citations: [{ path: 'a.md', from: 2, to: 3 }] });
    expect(reduce(s3, ev('usage', { tokens_in: 1 }))).toBe(s3);
    expect(reduce(s3, ev('mystery', {}))).toBe(s3);
    expect(reduce(s3, null)).toBe(s3);
    expect(reduce(s3, ev('done', { status: 'ok' })).phase).toBe('done');
  });
  test('retrieval without chunks, token without text, odd data', () => {
    const s = reduce(createChatState(), ev('retrieval', 'junk'));
    expect(s.sources).toEqual([]);
    expect(s.degraded).toBe(false);
    expect(reduce(s, ev('token', {})).text).toBe('');
  });
  test('error then done keeps error; error code and banner', () => {
    let s = reduce(createChatState(), ev('error', { code: 'locked', message: 'm' }));
    expect(s.error).toEqual({ code: 'locked', message: 'm', banner: bannerFor('locked') });
    expect(reduce(s, ev('done', {})).phase).toBe('error');
    s = reduce(createChatState(), ev('error', {}));
    expect(s.error.code).toBe('error');
  });
});

describe('helpers', () => {
  test('citationTarget', () => {
    expect(citationTarget({ path: 'a.md', from: 1, to: 2, extra: 1 })).toEqual({ path: 'a.md', from: 1, to: 2 });
    expect(citationTarget(null)).toEqual({ path: '', from: 0, to: 0 });
  });
  test('plainText never returns markup objects', () => {
    expect(plainText('<b>x</b>')).toBe('<b>x</b>');
    expect(plainText(5)).toBe('');
  });
});

describe('saveRun', () => {
  const ok = { path: 'ai/x.md', created: true, confidence: 'high', content: '# X\n' };
  test('posts JSON with question, path and preview', async () => {
    const f = jest.fn(async () => resp(200, ok));
    const out = await saveRun('my nb', 'r 1', { question: 'q', path: 'ai/x.md', preview: true }, f);
    expect(out).toEqual(ok);
    const [url, init] = f.mock.calls[0];
    expect(url).toBe('/n/my%20nb/ai/chat/r%201/save');
    expect(init.method).toBe('POST');
    expect(init.headers['Content-Type']).toBe('application/json');
    expect(JSON.parse(init.body)).toEqual({ question: 'q', path: 'ai/x.md', preview: true });
  });
  test('omits empty path and preview', async () => {
    const f = jest.fn(async () => resp(200, { path: 'ai/y.md', created: false, confidence: 'low' }));
    const out = await saveRun('nb', 'r', { question: 'q' }, f);
    expect(JSON.parse(f.mock.calls[0][1].body)).toEqual({ question: 'q' });
    expect(out).toEqual({ path: 'ai/y.md', created: false, confidence: 'low', content: '' });
    await saveRun('nb', 'r', undefined, f);
  });
  test.each([
    [400, 'bad_path', /not allowed/], [409, 'path_exists', /already exists/], [409, 'nothing_to_save', /no answer to save/],
    [423, 'locked', /locked/], [502, 'write_refused', /refused/], [502, 'write_failed', /download/],
    [503, 'save_unavailable', /./], [404, 'unknown_run', /./],
  ])('%i %s typed', async (s, code, re) => {
    const out = await saveRun('nb', 'r', { question: 'q' }, async () => resp(s, { code, error: 'msg' }));
    expect(out.error).toMatchObject({ code, status: s });
    expect(out.error.banner).toMatch(re);
  });
  test('2xx without a path is bad_response; non-JSON error; network error', async () => {
    expect((await saveRun('nb', 'r', {}, async () => resp(200, {}))).error.code).toBe('bad_response');
    expect((await saveRun('nb', 'r', {}, async () => resp(502, null, true))).error.code).toBe('http_502');
    const out = await saveRun('nb', 'r', {}, async () => { throw new Error('x'); });
    expect(out.error).toMatchObject({ code: 'network', status: 0 });
  });
  test('chat state starts without a run id', () => {
    expect(createChatState().runId).toBe('');
  });
});

describe('fetchUsage and usageLine', () => {
  const wire = { day_runs: 3, day_cap: 200, day_usd: 0.123, month_runs: 9, month_usd: 1.4, month_cap: 15 };
  const ok = (body) => jest.fn(async () => ({ status: 200, ok: true, json: async () => body }));

  test('valid body maps to camelCase usage', async () => {
    const f = ok(wire);
    expect(await fetchUsage('nb x', f)).toEqual({
      usage: { dayRuns: 3, dayCap: 200, dayUsd: 0.123, monthRuns: 9, monthUsd: 1.4, monthCap: 15 },
    });
    expect(f.mock.calls[0][0]).toContain('nb%20x');
  });

  test.each([
    ['negative', { ...wire, day_usd: -1 }],
    ['NaN', { ...wire, month_runs: NaN }],
    ['string', { ...wire, day_cap: '200' }],
    ['missing', { day_runs: 1 }],
    ['null body', null],
  ])('invalid numbers: %s', async (_n, body) => {
    expect(await fetchUsage('nb', ok(body))).toEqual({ error: 'bad_response' });
  });

  test('http error, non-JSON and network failure never throw', async () => {
    expect(await fetchUsage('nb', jest.fn(async () => ({ status: 500, ok: false, json: async () => ({}) })))).toEqual({ error: 'http_500' });
    expect(await fetchUsage('nb', jest.fn(async () => ({ status: 200, ok: true, json: async () => { throw new Error('x'); } })))).toEqual({ error: 'bad_response' });
    expect(await fetchUsage('nb', jest.fn(async () => { throw new Error('down'); }))).toEqual({ error: 'network' });
  });

  test('usageLine with and without caps', () => {
    const u = { dayRuns: 3, dayCap: 200, dayUsd: 0.12, monthRuns: 9, monthUsd: 1.4, monthCap: 15 };
    expect(usageLine(u)).toBe('Today: 3 runs of 200, $0.12. This month: $1.40 of $15.00');
    expect(usageLine({ ...u, dayRuns: 1, dayCap: 0, monthCap: 0 })).toBe('Today: 1 run, $0.12. This month: $1.40');
  });
});
