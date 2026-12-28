import { jest } from '@jest/globals';
import { createAiPanel } from '../../lib/ai-panel.js';

const enc = new TextEncoder();
const json = (status, body) => ({ status, ok: status < 300, json: async () => body });
const sse = (events) => events.map(([n, d]) => `event: ${n}\ndata: ${JSON.stringify(d)}\n\n`).join('');
function streamResp(chunks, status = 200) {
  let i = 0;
  return {
    status,
    ok: status < 300,
    body: { getReader: () => ({ read: async () => (i < chunks.length ? { value: enc.encode(chunks[i++]), done: false } : { done: true }) }) },
  };
}
const flush = () => new Promise((r) => setTimeout(r, 0));
const nonUsage = (fn) => fn.mock.calls.filter(([u]) => !u.endsWith('/usage')).length;

function setup(handlers = {}, health = () => json(200, { notebook: 'nb' })) {
  const container = document.createElement('div');
  document.body.appendChild(container);
  const openNoteAt = jest.fn();
  const fetchFn = jest.fn(async (url, o) => {
    if (url.endsWith('/health')) return health();
    if (url.endsWith('/usage')) return json(404, {});
    if (url.endsWith('/chat')) return handlers.chat ? handlers.chat(o) : json(200, { run_id: 'r1' });
    return handlers.stream ? handlers.stream(o) : streamResp([sse([['done', {}]])]);
  });
  const panel = createAiPanel({ container, getSlug: () => 'nb', getAnchor: () => ({ path: 'a.md', heading: 'H' }), openNoteAt, fetchFn });
  return { container, openNoteAt, fetchFn, panel };
}
const q = (c, s) => c.querySelector(s);
const STOP = 'button[aria-label="Stop the answer"]';

afterEach(() => { document.body.innerHTML = ''; });

test('unavailable hides the panel', async () => {
  const { container, panel } = setup({}, () => json(404, {}));
  await panel.refresh();
  expect(q(container, 'section').hidden).toBe(true);
  await panel.ask('x');
  expect(q(container, '.ai-answer').textContent).toBe('');
});

test('no_provider shows notice and disabled input', async () => {
  const { container, panel } = setup({}, () => json(503, { code: 'no_provider' }));
  await panel.refresh();
  expect(q(container, '.ai-notice').textContent).toMatch(/No AI provider is configured/);
  expect(q(container, 'input').disabled).toBe(true);
  expect(q(container, 'section').hidden).toBe(false);
  await panel.ask('x');
  expect(q(container, '.ai-answer').textContent).toBe('');
});

test('ready flow: sources before first token, tokens, citations, degraded', async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  let i = 0;
  const parts = [
    sse([['retrieval', { degraded: true, chunks: [{ path: 'a.md', line_start: 1, line_end: 3 }, { path: 'b.md', line_start: 5, line_end: 5 }] }]]),
    sse([['token', { text: 'Hello ' }], ['token', { text: 'world' }]]),
    sse([['citation', { path: 'a.md', from: 1, to: 3 }], ['done', {}]]),
  ];
  const { container, panel, openNoteAt, fetchFn } = setup({
    stream: () => ({
      status: 200,
      ok: true,
      body: { getReader: () => ({ read: async () => { if (i === 1) await gate; return i < parts.length ? { value: enc.encode(parts[i++]), done: false } : { done: true }; } }) },
    }),
  });
  await panel.refresh();
  q(container, 'input').value = 'why?';
  q(container, 'form').dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  expect(q(container, '.ai-answer').textContent).toBe('');
  const src = container.querySelectorAll('.ai-sources button');
  expect(src).toHaveLength(2);
  expect(src[0].textContent).toBe('a.md:1-3');
  expect(src[1].textContent).toBe('b.md:5');
  expect(q(container, '.ai-badge').hidden).toBe(false);
  expect(q(container, '.ai-badge').textContent).toBe('lexical only');
  expect(q(container, STOP).hidden).toBe(false);
  src[0].click();
  expect(openNoteAt).toHaveBeenCalledWith('a.md', 1, 3);
  release();
  await flush(); await flush();
  expect(q(container, '.ai-answer').textContent).toBe('Hello world');
  expect(q(container, '.ai-answer').getAttribute('style')).toBeNull();
  expect(q(container, '.ai-answer').getAttribute('aria-live')).toBe('polite');
  q(container, '.ai-citations button').click();
  expect(openNoteAt).toHaveBeenLastCalledWith('a.md', 1, 3);
  expect(q(container, STOP).hidden).toBe(true);
  expect(fetchFn.mock.calls.every(([u]) => u.startsWith('/n/nb/ai/'))).toBe(true);
  expect(JSON.parse(fetchFn.mock.calls.find(([u]) => u.endsWith('/chat'))[1].body)).toMatchObject({ anchor_path: 'a.md', anchor_heading: 'H' });
});

test('error banner from the chat call and from the stream', async () => {
  const a = setup({ chat: () => json(429, { code: 'daily_cap' }) });
  await a.panel.refresh();
  await a.panel.ask('x');
  expect(q(a.container, '[role=alert]').textContent).toMatch(/daily/);
  expect(q(a.container, '[role=alert]').hidden).toBe(false);
  const b = setup({ stream: () => streamResp([sse([['error', { code: 'busy' }]])]) });
  await b.panel.refresh();
  await b.panel.ask('x');
  expect(q(b.container, '[role=alert]').textContent).toMatch(/busy/);
});

test('chat 423 is locked', async () => {
  const a = setup({ chat: () => json(423, {}) });
  await a.panel.refresh();
  await a.panel.ask('x');
  expect(q(a.container, '[role=alert]').textContent).toMatch(/locked/);
});

test('stream http error, no body, network throw', async () => {
  const a = setup({ stream: () => ({ status: 500, ok: false, body: null }) });
  await a.panel.refresh(); await a.panel.ask('x');
  expect(q(a.container, '[role=alert]').hidden).toBe(false);
  const b = setup({ stream: () => ({ status: 423, ok: false, body: null }) });
  await b.panel.refresh(); await b.panel.ask('x');
  expect(q(b.container, '[role=alert]').textContent).toMatch(/locked/);
  const c = setup({ stream: () => { throw new Error('x'); } });
  await c.panel.refresh(); await c.panel.ask('x');
  expect(q(c.container, '[role=alert]').hidden).toBe(false);
});

test('stop aborts and ends cleanly; second ask cancels first', async () => {
  const signals = [];
  const { container, panel } = setup({ stream: (o) => { signals.push(o.signal); return new Promise(() => {}); } });
  await panel.refresh();
  panel.ask('one');
  await flush();
  panel.ask('two');
  await flush();
  expect(signals[0].aborted).toBe(true);
  expect(signals[1].aborted).toBe(false);
  q(container, STOP).click();
  expect(signals[1].aborted).toBe(true);
  expect(q(container, STOP).hidden).toBe(true);
  expect(q(container, '[role=alert]').hidden).toBe(true);
});

test('stream that rejects after cancel is ignored', async () => {
  let rej;
  const { container, panel } = setup({ stream: () => new Promise((_, r) => { rej = r; }) });
  await panel.refresh();
  panel.ask('x');
  await flush();
  panel.cancel();
  rej(new Error('aborted'));
  await flush();
  expect(q(container, '[role=alert]').hidden).toBe(true);
});

test('cancel during chat call and during stream read is ignored', async () => {
  let res;
  const a = setup({ chat: () => new Promise((r) => { res = r; }) });
  await a.panel.refresh();
  const p = a.panel.ask('x');
  await flush();
  a.panel.cancel();
  res(json(200, { run_id: 'r' }));
  await p;
  expect(q(a.container, '[role=alert]').hidden).toBe(true);

  let rel;
  const gate = new Promise((r) => { rel = r; });
  const b = setup({ stream: () => Promise.resolve({ status: 200, ok: true, body: { getReader: () => ({ read: async () => { await gate; return { value: enc.encode(sse([['token', { text: 'late' }]])), done: false }; } }) } }) });
  await b.panel.refresh();
  const p2 = b.panel.ask('x');
  await flush();
  b.panel.cancel();
  rel();
  await p2;
  expect(q(b.container, '.ai-answer').textContent).toBe('');

  let rel2;
  const gate2 = new Promise((r) => { rel2 = r; });
  const c = setup({ stream: () => gate2 });
  await c.panel.refresh();
  const p3 = c.panel.ask('x');
  await flush();
  c.panel.cancel();
  rel2(streamResp([sse([['token', { text: 'late' }]])]));
  await p3;
  expect(q(c.container, '.ai-answer').textContent).toBe('');
});

test('XSS strings stay text', async () => {
  const evil = '<img src=x onerror=alert(1)>';
  const { container, panel } = setup({
    stream: () => streamResp([sse([
      ['retrieval', { chunks: [{ path: evil, line_start: 1, line_end: 1 }] }],
      ['token', { text: evil }],
      ['citation', { path: evil, from: 1, to: 2 }],
      ['done', {}],
    ])]),
  });
  await panel.refresh(); await panel.ask('x');
  expect(container.querySelector('img')).toBeNull();
  expect(q(container, '.ai-answer').textContent).toBe(evil);
  expect(q(container, '.ai-sources button').textContent).toContain(evil);
});

test('lock clears text', async () => {
  const { container, panel } = setup({
    stream: () => streamResp([sse([['retrieval', { chunks: [{ path: 'a', line_start: 1, line_end: 1 }] }], ['token', { text: 'secret' }], ['error', { code: 'locked' }]])]),
  });
  await panel.refresh(); await panel.ask('x');
  expect(q(container, '.ai-answer').textContent).toBe('');
  expect(container.querySelectorAll('.ai-sources button')).toHaveLength(0);
  expect(q(container, '[role=alert]').textContent).toMatch(/locked/);
});

test('ask guards, no getAnchor, destroy removes listeners', async () => {
  const container = document.createElement('div');
  document.body.appendChild(container);
  const fetchFn = jest.fn(async (u) => (u.endsWith('/health') ? json(200, { notebook: 'nb' }) : u.endsWith('/usage') ? json(404, {}) : u.endsWith('/chat') ? json(200, { run_id: 'r' }) : streamResp([sse([['done', {}]])])));
  const panel = createAiPanel({ container, getSlug: () => 'nb', openNoteAt: jest.fn(), fetchFn });
  await panel.ask('x');
  await panel.refresh();
  await panel.ask('   ');
  await panel.ask(5);
  expect(nonUsage(fetchFn)).toBe(1);
  await panel.ask('real');
  expect(nonUsage(fetchFn)).toBe(3);
  const form = q(container, 'form');
  q(container, 'input').value = 'again';
  panel.destroy();
  panel.destroy();
  expect(container.querySelector('section')).toBeNull();
  form.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  expect(nonUsage(fetchFn)).toBe(3);
  await panel.ask('z');
});

test('refresh resolving after destroy is a no-op', async () => {
  const { panel } = setup();
  const p = panel.refresh();
  panel.destroy();
  await p;
});

describe('notebook binding, reset, path safety, caps', () => {
  function slugSetup(handlers = {}) {
    const container = document.createElement('div');
    document.body.appendChild(container);
    let slug = 'nb';
    const openNoteAt = jest.fn();
    const fetchFn = jest.fn(async (url, o) => {
      if (url.endsWith('/health')) return json(200, { notebook: slug });
      if (url.endsWith('/usage')) return json(404, {});
      if (url.endsWith('/chat')) return json(200, { run_id: 'r1' });
      return handlers.stream ? handlers.stream(o) : streamResp([sse([['done', {}]])]);
    });
    const panel = createAiPanel({ container, getSlug: () => slug, openNoteAt, fetchFn });
    return { container, openNoteAt, fetchFn, panel, setSlug: (s) => { slug = s; } };
  }

  test('reset cancels the stream and clears answer, sources, citations, banner, input', async () => {
    const signals = [];
    const { container, panel } = slugSetup({
      stream: (o) => {
        signals.push(o.signal);
        return streamResp([sse([['retrieval', { chunks: [{ path: 'a.md', line_start: 1, line_end: 1 }] }], ['token', { text: 'hi' }], ['citation', { path: 'a.md', from: 1, to: 1 }], ['error', { code: 'busy' }]])]);
      },
    });
    await panel.refresh();
    q(container, 'input').value = 'q';
    await panel.ask('q');
    expect(q(container, '.ai-answer').textContent).toBe('hi');
    panel.reset();
    expect(q(container, '.ai-answer').textContent).toBe('');
    expect(container.querySelectorAll('.ai-sources button, .ai-citations button')).toHaveLength(0);
    expect(q(container, '[role=alert]').hidden).toBe(true);
    expect(q(container, 'input').value).toBe('');
  });

  test('reset aborts a running stream', async () => {
    const signals = [];
    const { container, panel } = slugSetup({ stream: (o) => { signals.push(o.signal); return new Promise(() => {}); } });
    await panel.refresh();
    panel.ask('q');
    await flush();
    panel.reset();
    expect(signals[0].aborted).toBe(true);
    expect(q(container, STOP).hidden).toBe(true);
  });

  test('reset after destroy is safe', async () => {
    const { panel } = slugSetup();
    panel.destroy();
    panel.reset();
  });

  test('slug change mid-stream: late tokens of the old run are dropped, refresh resets', async () => {
    let rel;
    const gate = new Promise((r) => { rel = r; });
    const { container, panel, setSlug } = slugSetup({
      stream: () => Promise.resolve({ status: 200, ok: true, body: { getReader: () => ({ read: async () => { await gate; return { value: enc.encode(sse([['token', { text: 'late' }]])), done: false }; } }) } }),
    });
    await panel.refresh();
    q(container, 'input').value = 'typed';
    const p = panel.ask('x');
    await flush();
    setSlug('other');
    rel();
    await p;
    expect(q(container, '.ai-answer').textContent).toBe('');
    await panel.refresh();
    expect(q(container, STOP).hidden).toBe(true);
    expect(q(container, 'input').value).toBe('');
  });

  test('slug change while the chat call and the stream open are pending drops them', async () => {
    let res;
    const a = slugSetup();
    a.fetchFn.mockImplementation(async (url) => {
      if (url.endsWith('/health')) return json(200, { notebook: 'nb' });
      return new Promise((r) => { res = r; });
    });
    await a.panel.refresh();
    const p = a.panel.ask('x');
    await flush();
    a.setSlug('other');
    res(json(429, { code: 'daily_cap' }));
    await p;
    expect(q(a.container, '[role=alert]').hidden).toBe(true);

    let res2;
    const b = slugSetup({ stream: () => new Promise((r) => { res2 = r; }) });
    await b.panel.refresh();
    const p2 = b.panel.ask('x');
    await flush();
    b.setSlug('other');
    res2(streamResp([sse([['token', { text: 'late' }]])]));
    await p2;
    expect(q(b.container, '.ai-answer').textContent).toBe('');
  });

  test('a citation button of a run does nothing after the slug changed', async () => {
    const { container, panel, openNoteAt, setSlug } = slugSetup({
      stream: () => streamResp([sse([['citation', { path: 'a.md', from: 1, to: 2 }], ['done', {}]])]),
    });
    await panel.refresh(); await panel.ask('x');
    setSlug('other');
    q(container, '.ai-citations button').click();
    expect(openNoteAt).not.toHaveBeenCalled();
  });

  test('unsafe paths are plain text, not buttons', async () => {
    const bad = ['/etc/passwd', '../x.md', 'a/../b.md', 'a\\b.md', 'a\nb.md', '', 'x'.repeat(1025)];
    const { container, panel } = slugSetup({
      stream: () => streamResp([sse([...bad.map((p) => ['citation', { path: p, from: 1, to: 1 }]), ['done', {}]])]),
    });
    await panel.refresh(); await panel.ask('x');
    expect(container.querySelectorAll('.ai-citations li')).toHaveLength(bad.length);
    expect(container.querySelectorAll('.ai-citations button')).toHaveLength(0);
  });

  test('tokens append to the same text node', async () => {
    let i = 0;
    const parts = [sse([['token', { text: 'ab' }]]), sse([['token', { text: 'cd' }]])];
    const { container, panel } = slugSetup({
      stream: () => ({ status: 200, ok: true, body: { getReader: () => ({ read: async () => { await flush(); return i < parts.length ? { value: enc.encode(parts[i++]), done: false } : { done: true }; } }) } }),
    });
    await panel.refresh();
    const p = panel.ask('x');
    await flush(); await flush();
    const node = q(container, '.ai-answer').firstChild;
    expect(node.data).toBe('ab');
    await p;
    expect(q(container, '.ai-answer').firstChild).toBe(node);
    expect(q(container, '.ai-answer').textContent).toBe('abcd');
  });

  test('sources cap at 12, citations at 20', async () => {
    const chunks = Array.from({ length: 30 }, (_, n) => ({ path: `n${n}.md`, line_start: 1, line_end: 1 }));
    const evs = Array.from({ length: 40 }, (_, n) => ['citation', { path: `n${n}.md`, from: 1, to: 1 }]);
    const { container, panel } = slugSetup({ stream: () => streamResp([sse([['retrieval', { chunks }], ...evs, ['done', {}]])]) });
    await panel.refresh(); await panel.ask('x');
    expect(container.querySelectorAll('.ai-sources li')).toHaveLength(12);
    expect(container.querySelectorAll('.ai-citations li')).toHaveLength(20);
  });
});
