/**
 * D2 diagram-as-code blocks (#353): a fenced `d2` block renders as a diagram,
 * in a draw.io-like look. D2 is plain text (shapes, containers, arrows,
 * labels), rendered in the browser by the vendored d2.js (WebAssembly).
 *
 * The SVG D2 produces is shown through an <img> with a data URL, never put
 * into the page: in that context scripts do not run, links are inert and
 * nothing is loaded from another host, whatever the diagram source asks for.
 */

export const D2_SELECTOR = 'pre > code.language-d2';

/** A block longer than this is left as code (the renderer is not a place for megabytes of text). */
export const MAX_SOURCE_CHARS = 100_000;
/** A layout that takes longer is abandoned and the renderer restarted. */
export const RENDER_TIMEOUT_MS = 15_000;
/** All the diagrams of one note together may take this long; later blocks stay code. */
export const NOTE_BUDGET_MS = 60_000;
/** An SVG larger than this (fonts are embedded in it) is not shown. */
export const MAX_SVG_CHARS = 6_000_000;

// A draw.io-like palette (light): the blue ramp b1 (lines, accents) to b6
// (fills) follows draw.io's default blue; text and neutrals are soft greys.
const LIGHT_OVERRIDES = {
  b1: '#4a6fa5', b2: '#6c8ebf', b3: '#93b0d8', b4: '#b4cbe9', b5: '#cfdff3', b6: '#dae8fc',
  n1: '#1f2933', n2: '#52606d', n3: '#7b8794', n4: '#9aa5b1', n5: '#cbd2d9', n6: '#e4e7eb', n7: '#ffffff',
};
const LIGHT_THEME_ID = 0;
const DARK_THEME_ID = 200;

/**
 * The compile options for the page's colour scheme. A source that picks its
 * own theme (`vars: { d2-config: { theme-id: 4 } }`) keeps it: explicit
 * options would win over the source, so they are left out then.
 */
export function d2Options(dark, source = '') {
  const own = /\btheme-id\s*:/.test(source);
  if (own) return { pad: 24, layout: 'dagre' };
  return dark
    ? { themeID: DARK_THEME_ID, pad: 24, layout: 'dagre' }
    : { themeID: LIGHT_THEME_ID, themeOverrides: LIGHT_OVERRIDES, pad: 24, layout: 'dagre' };
}

/** The text of a D2 compile error (D2.js rejects with a JSON list of errors). */
export function describeD2Error(e) {
  const raw = String(e?.message ?? e ?? '');
  const start = raw.indexOf('[');
  if (start >= 0) {
    try {
      const list = JSON.parse(raw.slice(start));
      const msgs = list.map((x) => x?.errmsg).filter(Boolean);
      if (msgs.length) return msgs.slice(0, 5).join('\n');
    } catch { /* not JSON: show it as it is */ }
  }
  return raw.replace(/^Error:\s*/, '').slice(0, 400) || 'The diagram could not be rendered.';
}

export function svgDataUrl(svg) {
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
}

/**
 * @param {object} o
 * @param {() => Promise<new () => {renderSVG:Function, dispose:Function}>} o.load  resolves the D2 class
 * @param {() => boolean} o.isDark
 * @param {Document} [o.doc]
 * @param {number} [o.timeoutMs]
 * @param {{warn:Function}} [o.log]
 * @returns {(container: ParentNode) => Promise<void>}
 */
export function createD2Renderer({
  load, isDark, doc = document, timeoutMs = RENDER_TIMEOUT_MS, budgetMs = NOTE_BUDGET_MS, now = () => Date.now(), log = console,
}) {
  let instance = null;
  let queue = Promise.resolve(); // one worker: diagrams render one after the other

  async function engine() {
    if (!instance) {
      const D2 = await load();
      if (!D2) return null;
      instance = new D2();
    }
    return instance;
  }

  async function restart() {
    const old = instance;
    instance = null;
    try { await old?.dispose(); } catch { /* already gone */ }
  }

  async function renderOne(source) {
    const d2 = await engine();
    if (!d2) return null;
    let timer;
    const timeout = new Promise((_, reject) => {
      timer = setTimeout(() => reject(Object.assign(new Error('The diagram took too long to lay out.'), { d2Timeout: true })), timeoutMs);
    });
    try {
      return await Promise.race([d2.renderSVG(source, d2Options(isDark(), source)), timeout]);
    } catch (e) {
      if (e?.d2Timeout) await restart();
      throw e;
    } finally {
      clearTimeout(timer);
    }
  }

  function showError(pre, message) {
    pre.classList.add('d2-error');
    const note = doc.createElement('div');
    note.className = 'd2-error-msg';
    note.setAttribute('role', 'alert');
    note.textContent = `D2: ${message}`;
    pre.before(note);
  }

  async function renderBlocks(container) {
    const blocks = [...container.querySelectorAll(D2_SELECTOR)];
    const started = now();
    for (const code of blocks) {
      const pre = code.parentElement;
      if (!pre?.isConnected || pre.classList.contains('d2-error')) continue;
      const source = code.textContent;
      if (!source.trim() || source.length > MAX_SOURCE_CHARS) continue;
      if (now() - started > budgetMs) {
        showError(pre, 'This note has used up the time allowed for diagrams; the rest stay as code.');
        continue;
      }
      try {
        const svg = await renderOne(source);
        if (svg === null) return; // d2.js could not be loaded: stay as plain code
        if (svg.length > MAX_SVG_CHARS) throw new Error('The diagram is too large to show.');
        if (!pre.isConnected) continue; // the note changed meanwhile
        const box = doc.createElement('div');
        box.className = 'd2-diagram';
        const img = doc.createElement('img');
        img.alt = 'Diagram';
        img.src = svgDataUrl(svg);
        box.append(img);
        pre.replaceWith(box);
      } catch (e) {
        showError(pre, describeD2Error(e));
      }
    }
  }

  return function renderD2(container) {
    if (!container.querySelector(D2_SELECTOR)) return Promise.resolve();
    queue = queue.then(() => renderBlocks(container)).catch((e) => log.warn('[d2] rendering failed', e));
    return queue;
  };
}
