import { jest } from '@jest/globals';
import { createAiPanel } from '../../lib/ai-panel.js';

const enc = new TextEncoder();
const json = (status, body) => ({ status, ok: status < 300, json: async () => body });
const sse = (events) => events.map(([n, d]) => `event: ${n}\ndata: ${JSON.stringify(d)}\n\n`).join('');
function streamResp(chunks) {
  let i = 0;
  return {
    status: 200,
    ok: true,
    body: { getReader: () => ({ read: async () => (i < chunks.length ? { value: enc.encode(chunks[i++]), done: false } : { done: true }) }) },
  };
}
const flush = () => new Promise((r) => setTimeout(r, 0));
const q = (c, s) => c.querySelector(s);
const qa = (c, s) => [...c.querySelectorAll(s)];
const USAGE = { day_runs: 3, day_cap: 200, day_usd: 0.12, month_runs: 9, month_usd: 1.4, month_cap: 15 };
const NOTE = '---\ntags: [ai-unreviewed]\n---\nbody\n';

function setup({ tags, usage = () => json(200, USAGE) } = {}) {
  const container = document.createElement('div');
  document.body.appendChild(container);
  let slug = 'nb';
  const openNoteAt = jest.fn();
  const reviewApi = {
    listTags: jest.fn(async () => ({ tags: tags || { 'ai-unreviewed': ['ai/a.md', 'ai/b.md'], other: ['x.md'] } })),
    getSource: jest.fn(async () => ({ text: NOTE, sha: 's1' })),
    saveNote: jest.fn(async () => ({})),
  };
  const fetchFn = jest.fn(async (url) => {
    if (url.endsWith('/health')) return json(200, { notebook: slug });
    if (url.endsWith('/usage')) return usage();
    if (url.endsWith('/chat')) return json(200, { run_id: 'r1' });
    if (url.endsWith('/save')) return json(200, { path: 'ai/z.md', created: true, confidence: 'medium', content: '# Z\n' });
    return streamResp([sse([['token', { text: 'An answer.' }], ['done', {}]])]);
  });
  const panel = createAiPanel({ container, getSlug: () => slug, openNoteAt, fetchFn, reviewApi });
  return { container, openNoteAt, reviewApi, panel, setSlug: (s) => { slug = s; } };
}

async function openQueue(s) {
  await s.panel.refresh();
  q(s.container, '.ai-review-toggle').click();
  await flush();
}

afterEach(() => { document.body.innerHTML = ''; });

describe('review queue', () => {
  test('lists only ai-unreviewed paths and opens a note', async () => {
    const s = setup();
    await openQueue(s);
    expect(qa(s.container, '.ai-review-path').map((e) => e.textContent)).toEqual(['ai/a.md', 'ai/b.md']);
    qa(s.container, '.ai-review-open')[1].click();
    expect(s.openNoteAt).toHaveBeenCalledWith('ai/b.md');
  });

  test('unsafe paths are dropped and hostile text stays text', async () => {
    const hostile = 'ai/<img src=x onerror=alert(1)>.md';
    const s = setup({ tags: { 'ai-unreviewed': ['../up.md', '/abs.md', hostile] } });
    await openQueue(s);
    expect(qa(s.container, '.ai-review-path').map((e) => e.textContent)).toEqual([hostile]);
    expect(q(s.container, '.ai-review-list img')).toBeNull();
  });

  test('Mark reviewed saves with the base sha and removes the row', async () => {
    const s = setup();
    await openQueue(s);
    qa(s.container, '.ai-review-mark')[0].click();
    expect(qa(s.container, '.ai-review-mark')[0].disabled).toBe(true);
    await flush();
    expect(s.reviewApi.saveNote).toHaveBeenCalledTimes(1);
    expect(s.reviewApi.saveNote.mock.calls[0][1]).toBe('ai/a.md');
    expect(s.reviewApi.saveNote.mock.calls[0][3]).toMatchObject({ baseSha: 's1' });
    expect(qa(s.container, '.ai-review-path').map((e) => e.textContent)).toEqual(['ai/b.md']);
  });

  test('a 412 shows the message and keeps the row', async () => {
    const s = setup();
    s.reviewApi.saveNote.mockRejectedValue(Object.assign(new Error('x'), { status: 412 }));
    await openQueue(s);
    qa(s.container, '.ai-review-mark')[0].click();
    await flush();
    const row = qa(s.container, '.ai-review-row')[0];
    const alert = q(row, '[role=alert]');
    expect(alert.hidden).toBe(false);
    expect(alert.textContent).toMatch(/changed since you opened/);
    expect(qa(s.container, '.ai-review-row')).toHaveLength(2);
    expect(q(row, '.ai-review-mark').disabled).toBe(false);
  });

  test('a response arriving after reset is ignored and the queue is closed', async () => {
    const s = setup();
    await s.panel.refresh();
    let release;
    s.reviewApi.listTags.mockImplementation(() => new Promise((r) => { release = () => r({ tags: { 'ai-unreviewed': ['ai/a.md'] } }); }));
    q(s.container, '.ai-review-toggle').click();
    s.panel.reset();
    release();
    await flush();
    expect(qa(s.container, '.ai-review-row')).toHaveLength(0);
    expect(q(s.container, '.ai-review-list').hidden).toBe(true);
  });

  test('the toggle closes the queue', async () => {
    const s = setup();
    await openQueue(s);
    q(s.container, '.ai-review-toggle').click();
    expect(q(s.container, '.ai-review-list').hidden).toBe(true);
  });

  test('a save from the panel refreshes an open queue', async () => {
    const s = setup();
    await openQueue(s);
    await s.panel.ask('q');
    q(s.container, '.ai-save').click();
    await flush();
    s.reviewApi.listTags.mockClear();
    q(s.container, '.ai-save-confirm').click();
    await flush();
    expect(s.reviewApi.listTags).toHaveBeenCalledTimes(1);
  });
});

describe('cost line', () => {
  test('shows the usage numbers on refresh and after an answer', async () => {
    const s = setup();
    await s.panel.refresh();
    await flush();
    const line = q(s.container, '.ai-usage');
    expect(line.hidden).toBe(false);
    expect(line.textContent).toBe('Today: 3 runs of 200, $0.12. This month: $1.40 of $15.00');
    await s.panel.ask('q');
    await flush();
    expect(line.textContent).toContain('3 runs');
  });

  test('a failure hides it and reset clears it', async () => {
    const bad = setup({ usage: () => json(500, {}) });
    await bad.panel.refresh();
    await flush();
    expect(q(bad.container, '.ai-usage').hidden).toBe(true);
    const s = setup();
    await s.panel.refresh();
    await flush();
    s.panel.reset();
    expect(q(s.container, '.ai-usage').hidden).toBe(true);
    expect(q(s.container, '.ai-usage').textContent).toBe('');
  });
});

describe('confidence', () => {
  test('the preview shows the confidence label', async () => {
    const s = setup();
    await s.panel.refresh();
    await s.panel.ask('q');
    q(s.container, '.ai-save').click();
    await flush();
    expect(q(s.container, '.ai-save-confidence').textContent).toBe('Confidence: medium');
    expect(q(s.container, '.ai-save-confidence').hidden).toBe(false);
  });
});
