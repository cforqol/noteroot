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
const PREVIEW = { path: 'ai/zebrafish.md', created: true, confidence: 'high', content: '# Zebrafish\n\nbody\n' };

function setup({ save, answer = 'An answer.' } = {}) {
  const container = document.createElement('div');
  document.body.appendChild(container);
  let slug = 'nb';
  const openNoteAt = jest.fn();
  const saves = [];
  const fetchFn = jest.fn(async (url, o) => {
    if (url.endsWith('/health')) return json(200, { notebook: slug });
    if (url.endsWith('/chat')) return json(200, { run_id: 'r1' });
    if (url.endsWith('/save')) {
      const body = JSON.parse(o.body);
      saves.push({ url, body, headers: o.headers });
      return save ? save(body) : json(200, body.preview ? PREVIEW : { path: body.path, created: true, confidence: 'high' });
    }
    return streamResp([sse([['token', { text: answer }], ['done', {}]])]);
  });
  const panel = createAiPanel({ container, getSlug: () => slug, openNoteAt, fetchFn });
  return { container, openNoteAt, fetchFn, panel, saves, setSlug: (s) => { slug = s; } };
}

async function asked(opts) {
  const s = setup(opts);
  await s.panel.refresh();
  await s.panel.ask('  where do zebrafish live?  ');
  return s;
}

async function openPreview(s) {
  q(s.container, '.ai-save').click();
  await flush();
}

afterEach(() => { document.body.innerHTML = ''; });

describe('save button', () => {
  test('appears only after a finished non-empty answer with a run id', async () => {
    const s = setup();
    await s.panel.refresh();
    expect(q(s.container, '.ai-save').hidden).toBe(true);
    await s.panel.ask('x');
    const btn = q(s.container, '.ai-save');
    expect(btn.hidden).toBe(false);
    expect(btn.textContent).toBe('Save to note');
    expect(btn.getAttribute('aria-label')).toBeTruthy();
    s.panel.reset();
    expect(q(s.container, '.ai-save').hidden).toBe(true);
  });

  test('an empty answer cannot be saved', async () => {
    const s = await asked({ answer: '' });
    expect(q(s.container, '.ai-save').hidden).toBe(true);
  });
});

describe('preview', () => {
  test('shows the preview, an editable name and sends the trimmed question', async () => {
    const s = await asked();
    await openPreview(s);
    expect(s.saves).toHaveLength(1);
    expect(s.saves[0].url).toBe('/n/nb/ai/chat/r1/save');
    expect(s.saves[0].headers['Content-Type']).toBe('application/json');
    expect(s.saves[0].body).toEqual({ question: 'where do zebrafish live?', preview: true });
    expect(q(s.container, '.ai-save-preview').textContent).toBe(PREVIEW.content);
    expect(q(s.container, '.ai-save-preview').tagName).toBe('PRE');
    const name = q(s.container, '.ai-save-name');
    expect(name.value).toBe('ai/zebrafish.md');
    expect(name.disabled).toBe(false);
    expect(q(s.container, '.ai-save').hidden).toBe(true);
    for (const sel of ['.ai-save-name', '.ai-save-confirm', '.ai-save-cancel', '.ai-save-download', '.ai-save-preview']) {
      expect(q(s.container, sel).getAttribute('aria-label')).toBeTruthy();
    }
    const order = [...q(s.container, '.ai-save-area').querySelectorAll('input, button')].map((e) => e.className);
    expect(order).toEqual(['ai-save-name', 'ai-save-confirm', 'ai-save-cancel', 'ai-save-download']);
  });

  test('cancel closes the area and brings the button back', async () => {
    const s = await asked();
    await openPreview(s);
    q(s.container, '.ai-save-cancel').click();
    expect(q(s.container, '.ai-save-area').hidden).toBe(true);
    expect(q(s.container, '.ai-save-preview').textContent).toBe('');
    expect(q(s.container, '.ai-save').hidden).toBe(false);
  });

  test('a preview error is shown as an alert and nothing can be saved', async () => {
    const s = await asked({ save: () => json(409, { code: 'nothing_to_save', error: 'x' }) });
    await openPreview(s);
    expect(q(s.container, '.ai-save-alert').textContent).toMatch(/no answer to save/);
    expect(q(s.container, '.ai-save-alert').hidden).toBe(false);
    expect(q(s.container, '.ai-save-confirm').hidden).toBe(true);
    expect(q(s.container, '.ai-save-download').hidden).toBe(true);
    expect(q(s.container, '.ai-save-cancel').hidden).toBe(false);
  });

  test('a second click while the preview is loading sends one request', async () => {
    let res;
    const s = await asked({ save: () => new Promise((r) => { res = r; }) });
    const btn = q(s.container, '.ai-save');
    btn.click(); btn.click();
    await flush();
    expect(s.saves).toHaveLength(1);
    expect(btn.disabled).toBe(true);
    res(json(200, PREVIEW));
    await flush();
    expect(btn.disabled).toBe(false);
  });

  test('hostile path and content are rendered as text only', async () => {
    const evil = '<img src=x onerror=alert(1)>';
    const s = await asked({ save: () => json(200, { path: `ai/${evil}.md`, created: true, confidence: 'high', content: evil }) });
    await openPreview(s);
    expect(s.container.querySelector('img')).toBeNull();
    expect(q(s.container, '.ai-save-preview').textContent).toBe(evil);
    expect(q(s.container, '.ai-save-name').value).toBe(`ai/${evil}.md`);
  });
});

describe('confirm', () => {
  test('double click sends one request with the edited path, then shows Saved and Open', async () => {
    let res;
    const s = await asked({
      save: (b) => (b.preview ? json(200, PREVIEW) : new Promise((r) => { res = r; })),
    });
    await openPreview(s);
    q(s.container, '.ai-save-name').value = '  ai/custom.md ';
    const confirm = q(s.container, '.ai-save-confirm');
    confirm.click(); confirm.click();
    await flush();
    expect(confirm.disabled).toBe(true);
    const posts = s.saves.filter((x) => !x.body.preview);
    expect(posts).toHaveLength(1);
    expect(posts[0].body).toEqual({ question: 'where do zebrafish live?', path: 'ai/custom.md' });
    res(json(200, { path: 'ai/custom.md', created: true, confidence: 'high' }));
    await flush();
    const done = q(s.container, '.ai-save-done');
    expect(done.hidden).toBe(false);
    expect(done.textContent).toContain('Saved to ai/custom.md');
    expect(q(s.container, '.ai-save-preview').hidden).toBe(true);
    expect(q(s.container, '.ai-save-confirm').hidden).toBe(true);
    q(s.container, '.ai-save-open').click();
    expect(s.openNoteAt).toHaveBeenCalledWith('ai/custom.md');
  });

  test('created:false (saved earlier) shows the same success', async () => {
    const s = await asked({
      save: (b) => json(200, b.preview ? PREVIEW : { path: 'ai/zebrafish.md', created: false, confidence: 'high' }),
    });
    await openPreview(s);
    q(s.container, '.ai-save-confirm').click();
    await flush();
    expect(q(s.container, '.ai-save-done').textContent).toContain('Saved to ai/zebrafish.md');
  });

  test('an unsafe saved path gets no Open button; a slug change disables Open', async () => {
    const a = await asked({ save: (b) => json(200, b.preview ? PREVIEW : { path: '../x.md', created: true, confidence: 'high' }) });
    await openPreview(a);
    q(a.container, '.ai-save-confirm').click();
    await flush();
    expect(q(a.container, '.ai-save-done').textContent).toContain('Saved to ../x.md');
    expect(a.container.querySelector('.ai-save-open')).toBeNull();

    const b = await asked();
    await openPreview(b);
    q(b.container, '.ai-save-confirm').click();
    await flush();
    b.setSlug('other');
    q(b.container, '.ai-save-open').click();
    expect(b.openNoteAt).not.toHaveBeenCalled();
  });

  test('409 path_exists shows the banner, keeps the name field editable and retry works', async () => {
    let n = 0;
    const s = await asked({
      save: (b) => {
        if (b.preview) return json(200, PREVIEW);
        n += 1;
        return n === 1 ? json(409, { code: 'path_exists', error: 'x' }) : json(200, { path: b.path, created: true, confidence: 'high' });
      },
    });
    await openPreview(s);
    q(s.container, '.ai-save-confirm').click();
    await flush();
    const alert = q(s.container, '.ai-save-alert');
    expect(alert.hidden).toBe(false);
    expect(alert.textContent).toBe('A note with that name already exists. Choose another name.');
    const name = q(s.container, '.ai-save-name');
    expect(name.disabled).toBe(false);
    expect(name.hidden).toBe(false);
    expect(q(s.container, '.ai-save-confirm').disabled).toBe(false);
    name.value = 'ai/other.md';
    q(s.container, '.ai-save-confirm').click();
    await flush();
    expect(q(s.container, '.ai-save-done').textContent).toContain('Saved to ai/other.md');
    expect(q(s.container, '.ai-save-alert').hidden).toBe(true);
  });

  test('400 bad_path keeps the field editable', async () => {
    const s = await asked({ save: (b) => (b.preview ? json(200, PREVIEW) : json(400, { code: 'bad_path', error: 'x' })) });
    await openPreview(s);
    q(s.container, '.ai-save-confirm').click();
    await flush();
    expect(q(s.container, '.ai-save-alert').textContent).toMatch(/not allowed/);
    expect(q(s.container, '.ai-save-name').disabled).toBe(false);
  });

  test('502 shows the banner and Download builds a markdown file', async () => {
    const s = await asked({ save: (b) => (b.preview ? json(200, PREVIEW) : json(502, { code: 'write_failed', error: 'x' })) });
    URL.createObjectURL = jest.fn(() => 'blob:fake');
    URL.revokeObjectURL = jest.fn();
    let anchor = null;
    const click = jest.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function c() { anchor = this; });
    await openPreview(s);
    q(s.container, '.ai-save-confirm').click();
    await flush();
    expect(q(s.container, '.ai-save-alert').textContent).toMatch(/download the note instead/);
    const dl = q(s.container, '.ai-save-download');
    expect(dl.disabled).toBe(false);
    let later = null;
    const st = jest.spyOn(globalThis, 'setTimeout').mockImplementation((f) => { later = f; return 0; });
    dl.click();
    st.mockRestore();
    expect(click).toHaveBeenCalledTimes(1);
    expect(anchor.download).toBe('zebrafish.md');
    expect(anchor.getAttribute('href')).toBe('blob:fake');
    const blob = URL.createObjectURL.mock.calls[0][0];
    expect(blob.type).toBe('text/markdown');
    const text = await new Promise((r) => { const fr = new FileReader(); fr.onload = () => r(fr.result); fr.readAsText(blob); });
    expect(text).toBe(PREVIEW.content);
    expect(URL.revokeObjectURL).not.toHaveBeenCalled();
    later();
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:fake');
    expect(document.body.querySelector('a[download]')).toBeNull();
    click.mockRestore();
  });

  test('a failed preview still offers the answer as a download, except when locked', async () => {
    const s = await asked({ save: () => json(502, { code: 'write_failed', error: 'x' }) });
    URL.createObjectURL = jest.fn(() => 'blob:fb');
    URL.revokeObjectURL = jest.fn();
    let anchor = null;
    const click = jest.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function c() { anchor = this; });
    await openPreview(s);
    const dl = q(s.container, '.ai-save-download');
    expect(dl.hidden).toBe(false);
    dl.click();
    expect(anchor.download).toBe('answer.md');
    expect(q(s.container, '.ai-save-confirm').hidden).toBe(true);
    click.mockRestore();

    const l = await asked({ save: () => json(423, { code: 'locked', error: 'x' }) });
    await openPreview(l);
    expect(q(l.container, '.ai-save-download').hidden).toBe(true);

    for (const [status, code] of [[423, 'encryption_locked'], [409, 'encrypted'], [404, 'ai_encrypted_unsupported']]) {
      const x = await asked({ save: () => json(status, { code, error: 'x' }) });
      await openPreview(x);
      expect(q(x.container, '.ai-save-download').hidden).toBe(true);
    }
  });

  test('a 423 at confirm time clears the preview and hides Download', async () => {
    const s = await asked({ save: (b) => (b.preview ? json(200, PREVIEW) : json(423, { code: 'encryption_locked', error: 'x' })) });
    await openPreview(s);
    q(s.container, '.ai-save-confirm').click();
    await flush();
    expect(q(s.container, '.ai-save-download').hidden).toBe(true);
    expect(q(s.container, '.ai-save-preview').textContent).toBe('');
  });

  test('Download with an empty name falls back to answer.md; nothing without content', async () => {
    const s = await asked();
    URL.createObjectURL = jest.fn(() => 'blob:x');
    URL.revokeObjectURL = jest.fn();
    let anchor = null;
    const click = jest.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function c() { anchor = this; });
    await openPreview(s);
    q(s.container, '.ai-save-name').value = '';
    q(s.container, '.ai-save-download').click();
    expect(anchor.download).toBe('answer.md');
    click.mockRestore();

    const e = await asked({ save: () => json(409, { code: 'nothing_to_save' }) });
    await openPreview(e);
    URL.createObjectURL.mockClear();
    q(e.container, '.ai-save-download').click();
    expect(URL.createObjectURL).not.toHaveBeenCalled();
  });
});

describe('stale responses and clearing', () => {
  test('a preview response arriving after reset is ignored', async () => {
    let res;
    const s = await asked({ save: () => new Promise((r) => { res = r; }) });
    q(s.container, '.ai-save').click();
    await flush();
    s.panel.reset();
    res(json(200, PREVIEW));
    await flush();
    expect(q(s.container, '.ai-save-area').hidden).toBe(true);
    expect(q(s.container, '.ai-save-preview').textContent).toBe('');
  });

  test('a save response arriving after the notebook changed is ignored', async () => {
    let res;
    const s = await asked({ save: (b) => (b.preview ? json(200, PREVIEW) : new Promise((r) => { res = r; })) });
    await openPreview(s);
    q(s.container, '.ai-save-confirm').click();
    await flush();
    s.setSlug('other');
    res(json(200, { path: 'ai/zebrafish.md', created: true, confidence: 'high' }));
    await flush();
    expect(q(s.container, '.ai-save-done').hidden).toBe(true);
    await s.panel.refresh();
    expect(q(s.container, '.ai-save-area').hidden).toBe(true);
  });

  test('a preview response after the notebook changed is ignored', async () => {
    let res;
    const s = await asked({ save: () => new Promise((r) => { res = r; }) });
    q(s.container, '.ai-save').click();
    await flush();
    s.setSlug('other');
    res(json(200, PREVIEW));
    await flush();
    expect(q(s.container, '.ai-save-area').hidden).toBe(true);
  });

  test('a new ask clears the save area', async () => {
    const s = await asked();
    await openPreview(s);
    await s.panel.ask('another');
    expect(q(s.container, '.ai-save-area').hidden).toBe(true);
    expect(q(s.container, '.ai-save-name').value).toBe('');
    expect(q(s.container, '.ai-save').hidden).toBe(false);
  });

  test('save clicks after destroy do nothing; listeners are removed', async () => {
    const s = await asked();
    const btn = q(s.container, '.ai-save');
    s.panel.destroy();
    btn.click();
    await flush();
    expect(s.saves).toHaveLength(0);
  });

  test('a stream error that locks the notebook clears the save area', async () => {
    const s = setup();
    s.fetchFn.mockImplementation(async (url) => {
      if (url.endsWith('/health')) return json(200, { notebook: 'nb' });
      if (url.endsWith('/chat')) return json(200, { run_id: 'r1' });
      return streamResp([sse([['token', { text: 'secret' }], ['error', { code: 'locked' }]])]);
    });
    await s.panel.refresh();
    await s.panel.ask('x');
    expect(q(s.container, '.ai-save').hidden).toBe(true);
    expect(q(s.container, '.ai-save-area').hidden).toBe(true);
  });
});
