/**
 * D2 diagram-as-code blocks (#353).
 */
import { jest } from '@jest/globals';
import {
  createD2Renderer, d2Options, describeD2Error, svgDataUrl, MAX_SOURCE_CHARS, MAX_SVG_CHARS,
} from '../../lib/d2-diagrams.js';

function page(...sources) {
  document.body.innerHTML = `<div id="note">${sources.map((s) => `<pre><code class="language-d2"></code></pre>`).join('')}<pre><code class="language-js">let x</code></pre></div>`;
  [...document.querySelectorAll('code.language-d2')].forEach((c, i) => { c.textContent = sources[i]; });
  return document.getElementById('note');
}

function fakeD2({ render = async (src) => `<svg xmlns="http://www.w3.org/2000/svg"><text>${src}</text></svg>` } = {}) {
  const made = [];
  class D2 {
    constructor() { made.push(this); this.disposed = false; this.calls = []; }
    async renderSVG(src, opts) { this.calls.push(opts); return render(src, opts); }
    async dispose() { this.disposed = true; }
  }
  return { D2, made };
}

test('a d2 block becomes an image, other code is left alone, and the source is not rendered as markup', async () => {
  const { D2, made } = fakeD2();
  const note = page('a -> b');
  const renderD2 = createD2Renderer({ load: async () => D2, isDark: () => false });
  await renderD2(note);
  const img = note.querySelector('.d2-diagram img');
  expect(img).not.toBeNull();
  expect(img.alt).toBe('Diagram');
  expect(img.src.startsWith('data:image/svg+xml;charset=utf-8,')).toBe(true);
  expect(decodeURIComponent(img.src.split(',').slice(1).join(','))).toContain('a -&gt; b'.replace('&gt;', '>'));
  expect(note.querySelector('pre > code.language-js')).not.toBeNull();
  expect(note.querySelector('pre > code.language-d2')).toBeNull();
  expect(made).toHaveLength(1);
});

test('the SVG is never inserted into the page: scripts in it stay text inside the data URL', async () => {
  const evil = '<svg xmlns="http://www.w3.org/2000/svg"><script>window.__pwned = 1</script><a href="javascript:alert(1)"><text>x</text></a></svg>';
  const { D2 } = fakeD2({ render: async () => evil });
  const note = page('a -> b');
  await createD2Renderer({ load: async () => D2, isDark: () => false })(note);
  expect(note.querySelector('svg')).toBeNull();
  expect(note.querySelector('script')).toBeNull();
  expect(window.__pwned).toBeUndefined();
  expect(note.querySelectorAll('.d2-diagram > *')).toHaveLength(1);
});

test('one engine serves every block of the note and the next note too', async () => {
  const { D2, made } = fakeD2();
  const renderD2 = createD2Renderer({ load: async () => D2, isDark: () => false });
  await renderD2(page('a -> b', 'c -> d'));
  expect(document.querySelectorAll('.d2-diagram')).toHaveLength(2);
  await renderD2(page('e -> f'));
  expect(made).toHaveLength(1);
  expect(made[0].calls).toHaveLength(3);
});

test('the options follow the colour scheme', async () => {
  const { D2, made } = fakeD2();
  let dark = false;
  const renderD2 = createD2Renderer({ load: async () => D2, isDark: () => dark });
  await renderD2(page('a -> b'));
  dark = true;
  await renderD2(page('a -> b'));
  expect(made[0].calls[0]).toMatchObject({ themeID: 0, layout: 'dagre' });
  expect(made[0].calls[0].themeOverrides.b6).toBe('#dae8fc');
  expect(made[0].calls[1]).toMatchObject({ themeID: 200 });
  expect(d2Options(true).themeOverrides).toBeUndefined();
});

test('a source that sets its own theme keeps it: no theme option is passed', async () => {
  const { D2, made } = fakeD2();
  await createD2Renderer({ load: async () => D2, isDark: () => false })(page('vars: {\n  d2-config: {\n    theme-id: 4\n  }\n}\na -> b'));
  expect(made[0].calls[0].themeID).toBeUndefined();
  expect(made[0].calls[0].themeOverrides).toBeUndefined();
  expect(made[0].calls[0]).toMatchObject({ layout: 'dagre' });
  expect(d2Options(false, 'a -> b').themeID).toBe(0);
});

test('a compile error shows its message above the source, which stays visible', async () => {
  const { D2 } = fakeD2({ render: async () => { throw new Error('[{"range":"index,0:0:0-0:4:4","errmsg":"index:1:1: connection missing destination"}]'); } });
  const note = page('a -> ');
  await createD2Renderer({ load: async () => D2, isDark: () => false })(note);
  const msg = note.querySelector('.d2-error-msg');
  expect(msg.textContent).toBe('D2: index:1:1: connection missing destination');
  expect(msg.getAttribute('role')).toBe('alert');
  expect(note.querySelector('pre.d2-error code.language-d2')).not.toBeNull();
  // rendering the same note again does not stack a second message
  await createD2Renderer({ load: async () => D2, isDark: () => false })(note);
  expect(note.querySelectorAll('.d2-error-msg')).toHaveLength(1);
});

test('d2.js that cannot be loaded leaves every block as plain code', async () => {
  const note = page('a -> b', 'c -> d');
  await createD2Renderer({ load: async () => null, isDark: () => false })(note);
  expect(note.querySelectorAll('pre > code.language-d2')).toHaveLength(2);
  expect(note.querySelector('.d2-error-msg')).toBeNull();
});

test('empty and oversized blocks are not rendered', async () => {
  const { D2, made } = fakeD2();
  const note = page('   ', 'x'.repeat(MAX_SOURCE_CHARS + 1));
  await createD2Renderer({ load: async () => D2, isDark: () => false })(note);
  expect(note.querySelectorAll('pre > code.language-d2')).toHaveLength(2);
  expect(made).toHaveLength(0);
});

test('a note with no d2 block never loads d2.js', async () => {
  const load = jest.fn(async () => null);
  document.body.innerHTML = '<div id="n"><pre><code class="language-js">x</code></pre></div>';
  await createD2Renderer({ load, isDark: () => false })(document.getElementById('n'));
  expect(load).not.toHaveBeenCalled();
});

test('a block that left the page while rendering is skipped', async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const { D2 } = fakeD2({ render: async () => { await gate; return '<svg/>'; } });
  const note = page('a -> b');
  const pending = createD2Renderer({ load: async () => D2, isDark: () => false })(note);
  note.innerHTML = '<p>another note</p>';
  release();
  await pending;
  expect(note.querySelector('.d2-diagram')).toBeNull();
});

test('a layout that never finishes is abandoned, the engine restarted, and the next diagram still renders', async () => {
  let n = 0;
  const { D2, made } = fakeD2({ render: (src) => (++n === 1 ? new Promise(() => {}) : Promise.resolve(`<svg>${src}</svg>`)) });
  const renderD2 = createD2Renderer({ load: async () => D2, isDark: () => false, timeoutMs: 20, log: { warn() {} } });
  const first = page('slow');
  await renderD2(first);
  expect(first.querySelector('.d2-error-msg').textContent).toContain('took too long');
  expect(made[0].disposed).toBe(true);
  const second = page('quick');
  await renderD2(second);
  expect(second.querySelector('.d2-diagram img')).not.toBeNull();
  expect(made).toHaveLength(2);
});

test('a failing dispose during a restart is ignored', async () => {
  class D2 {
    renderSVG() { return new Promise(() => {}); }
    dispose() { return Promise.reject(new Error('gone')); }
  }
  const note = page('slow');
  await createD2Renderer({ load: async () => D2, isDark: () => false, timeoutMs: 10 })(note);
  expect(note.querySelector('.d2-error-msg')).not.toBeNull();
});

test('a loader that throws shows the error on the block; an unexpected failure is logged and the queue keeps working', async () => {
  const note = page('a -> b');
  await createD2Renderer({ load: async () => { throw new Error('boom'); }, isDark: () => false })(note);
  expect(note.querySelector('.d2-error-msg').textContent).toBe('D2: boom');

  const warn = jest.fn();
  const renderD2 = createD2Renderer({ load: async () => null, isDark: () => false, log: { warn } });
  const broken = { querySelector: () => true, querySelectorAll: () => { throw new Error('dom'); } };
  await renderD2(broken);
  expect(warn).toHaveBeenCalledTimes(1);
  await renderD2(broken);
  expect(warn).toHaveBeenCalledTimes(2);
});

test('the diagrams of one note share a time budget; later blocks stay code with a message', async () => {
  let t = 0;
  const { D2 } = fakeD2({ render: async () => { t += 40_000; return '<svg/>'; } });
  const note = page('a -> b', 'c -> d', 'e -> f');
  await createD2Renderer({ load: async () => D2, isDark: () => false, now: () => t })(note);
  expect(note.querySelectorAll('.d2-diagram')).toHaveLength(2);
  expect(note.querySelectorAll('.d2-error-msg')).toHaveLength(1);
  expect(note.querySelector('.d2-error-msg').textContent).toContain('time allowed for diagrams');
  expect(note.querySelector('pre.d2-error code.language-d2')).not.toBeNull();
});

test('an SVG over the size cap is not shown', async () => {
  const { D2 } = fakeD2({ render: async () => `<svg>${'x'.repeat(MAX_SVG_CHARS)}</svg>` });
  const note = page('a -> b');
  await createD2Renderer({ load: async () => D2, isDark: () => false })(note);
  expect(note.querySelector('.d2-diagram')).toBeNull();
  expect(note.querySelector('.d2-error-msg').textContent).toContain('too large');
});

test('describeD2Error reads D2.js error lists and plain errors', () => {
  expect(describeD2Error(new Error('[{"errmsg":"one"},{"errmsg":"two"},{}]'))).toBe('one\ntwo');
  expect(describeD2Error(new Error('Error: plain failure'))).toBe('plain failure');
  expect(describeD2Error(new Error('[not json'))).toBe('[not json');
  expect(describeD2Error(new Error('[]'))).toBe('[]');
  expect(describeD2Error(null)).toBe('The diagram could not be rendered.');
  expect(describeD2Error('x'.repeat(1000)).length).toBe(400);
});

test('svgDataUrl escapes what would end a URL', () => {
  const url = svgDataUrl('<svg a="#b" c=\'%\'>é</svg>');
  expect(url).not.toMatch(/[<>"# ]/);
  expect(decodeURIComponent(url.split(',')[1])).toBe('<svg a="#b" c=\'%\'>é</svg>');
});
