/** @jest-environment jsdom */
import { describe, it, expect, beforeEach } from '@jest/globals';
import { readFileSync, readdirSync } from 'node:fs';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { ICONS, hasIcon, icon, setIcon, hydrateIcons } from '../../lib/icons.js';

const webDir = join(dirname(fileURLToPath(import.meta.url)), '..', '..');
const read = (p) => readFileSync(join(webDir, p), 'utf8');
const FIRST = Object.keys(ICONS)[0];

describe('icon()', () => {
  it('builds an aria-hidden svg that draws in currentColor', () => {
    const svg = icon('bars');
    expect(svg.namespaceURI).toBe('http://www.w3.org/2000/svg');
    expect(svg.tagName).toBe('svg');
    expect(svg.getAttribute('class')).toBe('fa-icon');
    expect(svg.getAttribute('aria-hidden')).toBe('true');
    expect(svg.getAttribute('focusable')).toBe('false');
    expect(svg.getAttribute('viewBox')).toMatch(/^0 0 \d+ \d+$/);
    expect(svg.children).toHaveLength(1);
    const path = svg.firstElementChild;
    expect(path.namespaceURI).toBe('http://www.w3.org/2000/svg');
    expect(path.getAttribute('fill')).toBe('currentColor');
    expect(path.getAttribute('d').length).toBeGreaterThan(20);
  });

  it('returns a fresh element each time', () => {
    expect(icon('bars')).not.toBe(icon('bars'));
  });

  it('throws on an unknown name, so a typo fails a test and not the UI', () => {
    expect(() => icon('no-such-icon')).toThrow(/unknown icon/);
    expect(() => icon('constructor')).toThrow(/unknown icon/);
    expect(() => icon(undefined)).toThrow(/unknown icon/);
  });

  it('keeps the map frozen', () => {
    expect(Object.isFrozen(ICONS)).toBe(true);
    expect(Object.isFrozen(ICONS[FIRST])).toBe(true);
  });

  it('only own keys are names', () => {
    expect(hasIcon('bars')).toBe(true);
    for (const n of ['constructor', '__proto__', 'toString', 'hasOwnProperty', '', null, 5]) {
      expect(hasIcon(n)).toBe(false);
    }
  });
});

describe('setIcon()', () => {
  let el;
  beforeEach(() => { document.body.replaceChildren(); el = document.createElement('button'); document.body.append(el); });

  it('draws only the icon for a bare button and records the name', () => {
    setIcon(el, 'bars');
    expect(el.children).toHaveLength(1);
    expect(el.firstElementChild.classList.contains('fa-icon')).toBe(true);
    expect(el.textContent).toBe('');
    expect(el.dataset.fa).toBe('bars');
  });

  it('keeps the label text after the icon', () => {
    setIcon(el, 'bars', 'Edit');
    expect(el.firstElementChild.tagName).toBe('svg');
    expect(el.textContent.trim()).toBe('Edit');
    expect(el.lastElementChild.className).toBe('btn-label');
  });

  it('replaces, never stacks, the previous icon', () => {
    setIcon(el, 'bars', 'A');
    setIcon(el, 'xmark', 'B');
    setIcon(el, 'bars');
    expect(el.querySelectorAll('svg')).toHaveLength(1);
    expect(el.textContent).toBe('');
    expect(el.dataset.fa).toBe('bars');
  });

  it('draws a plugin glyph as plain text and leaves no data-fa', () => {
    setIcon(el, 'bars');
    setIcon(el, '🍅');
    expect(el.children).toHaveLength(0);
    expect(el.textContent).toBe('🍅');
    expect('fa' in el.dataset).toBe(false);
    setIcon(el, '🍅', 'Pomodoro');
    expect(el.textContent).toBe('🍅 Pomodoro');
  });

  it('wraps the label in span.btn-label and marks the element with-label (#400)', () => {
    setIcon(el, 'pen', 'Edit');
    const label = el.querySelector('span.btn-label');
    expect(label.textContent.trim()).toBe('Edit');
    expect(el.classList.contains('with-label')).toBe(true);
    expect(el.textContent.trim()).toBe('Edit');
    expect(el.firstElementChild.tagName).toBe('svg');
  });

  it('does not stack labels and drops with-label when called without text', () => {
    setIcon(el, 'pen', 'Edit');
    setIcon(el, 'pen', 'Edit');
    expect(el.querySelectorAll('.btn-label')).toHaveLength(1);
    setIcon(el, 'pen');
    expect(el.querySelector('.btn-label')).toBeNull();
    expect(el.classList.contains('with-label')).toBe(false);
  });

  it('gives a plugin glyph neither a span nor with-label, and clears an earlier one', () => {
    setIcon(el, 'pen', 'Edit');
    setIcon(el, '🍅', 'Pomodoro');
    expect(el.querySelector('.btn-label')).toBeNull();
    expect(el.classList.contains('with-label')).toBe(false);
    setIcon(el, 'constructor', 'x');
    expect(el.children).toHaveLength(0);
    expect(el.classList.contains('with-label')).toBe(false);
  });

  it('returns the element', () => {
    expect(setIcon(el, 'bars')).toBe(el);
  });
});

describe('security: a string is never markup', () => {
  it('renders an HTML-looking name as one text node', () => {
    const el = document.createElement('button');
    setIcon(el, '<img src=x onerror=1>');
    expect(el.children).toHaveLength(0);
    expect(el.childNodes).toHaveLength(1);
    expect(el.firstChild.nodeType).toBe(3);
    expect(el.textContent).toBe('<img src=x onerror=1>');
    expect('fa' in el.dataset).toBe(false);
  });

  it.each(['constructor', '__proto__', 'toString'])('treats "%s" as text, not an icon', (name) => {
    const el = document.createElement('button');
    setIcon(el, name);
    expect(el.children).toHaveLength(0);
    expect(el.textContent).toBe(name);
    expect('fa' in el.dataset).toBe(false);
  });

  it('hydrate ignores a data-fa that is not a bundled icon', () => {
    const root = document.createElement('div');
    root.innerHTML = '<button data-fa="constructor">x</button><button data-fa="&lt;b&gt;">y</button>';
    hydrateIcons(root);
    expect(root.querySelectorAll('svg')).toHaveLength(0);
    expect(root.querySelectorAll('[data-fa]')).toHaveLength(0);
    expect(root.textContent).toBe('xy');
  });

  it('icons.js never parses HTML', () => {
    const src = read('lib/icons.js');
    for (const bad of ['innerHTML', 'insertAdjacentHTML', 'outerHTML', 'DOMParser', 'fetch(', 'XMLHttpRequest']) {
      expect(src).not.toContain(bad);
    }
  });

  it('every path is plain path data', () => {
    for (const { vb, d } of Object.values(ICONS)) {
      expect(vb).toMatch(/^0 0 \d+ \d+$/);
      expect(d).toMatch(/^[A-Za-z0-9 .,-]+$/);
    }
  });

  it('the vendor README pins an exact version and SHA-256 sums', () => {
    const readme = read('lib/vendor/fontawesome/README.md');
    expect(readme).toMatch(/Font Awesome Free \d+\.\d+\.\d+/);
    expect(readme).toMatch(/\b[0-9a-f]{64}\b/);
    const header = read('lib/icons.js').split('\n').slice(0, 2).join('\n');
    expect(header).toMatch(/Font Awesome Free \d+\.\d+\.\d+ by @fontawesome - https:\/\/fontawesome\.com/);
    expect(header).toContain('https://fontawesome.com/license/free (Icons: CC BY 4.0)');
    const version = /Font Awesome Free (\d+\.\d+\.\d+)/.exec(header)[1];
    expect(readme).toContain(version);
  });

  it('the README lists a source file and checksum for every bundled icon', () => {
    const readme = read('lib/vendor/fontawesome/README.md');
    for (const name of Object.keys(ICONS)) {
      expect(readme).toMatch(new RegExp(`\\| \`${name}\` \\| \`svgs/solid/${name}\\.svg\` \\| \`[0-9a-f]{64}\` \\|`));
    }
  });

  it('Settings > About credits Font Awesome Free with its licence link (CC BY 4.0)', () => {
    document.body.innerHTML = read('index.html').replace(/^[\s\S]*?<body[^>]*>/i, '').replace(/<\/body>[\s\S]*$/i, '');
    const about = document.getElementById('set-about');
    expect(about.textContent).toMatch(/Font Awesome Free 6\.7\.2/);
    expect(about.textContent).toContain('CC BY 4.0');
    const a = about.querySelector('a[href="https://fontawesome.com/license/free"]');
    expect(a).not.toBeNull();
    expect(a.getAttribute('rel')).toContain('noopener');
    const version = /Font Awesome Free (\d+\.\d+\.\d+)/.exec(read('lib/icons.js'))[1];
    expect(about.textContent).toContain(`Font Awesome Free ${version}`);
  });

  it('ships the licence text', () => {
    expect(read('lib/vendor/fontawesome/LICENSE.txt')).toContain('Font Awesome Free License');
  });
});

describe('hydrateIcons()', () => {
  it('draws a bare button', () => {
    document.body.innerHTML = '<button id="a" data-fa="bars" aria-label="Menu"></button>';
    hydrateIcons();
    const b = document.getElementById('a');
    expect(b.querySelector('svg.fa-icon')).not.toBeNull();
    expect(b.getAttribute('aria-label')).toBe('Menu');
  });

  it('keeps the label of a labelled button', () => {
    document.body.innerHTML = '<button id="a" data-fa="xmark">  Close </button>';
    hydrateIcons();
    const b = document.getElementById('a');
    expect(b.querySelectorAll('svg')).toHaveLength(1);
    expect(b.textContent.trim()).toBe('Close');
    expect(b.dataset.fa).toBe('xmark');
  });

  it('only touches the given root', () => {
    document.body.innerHTML = '<div id="r"><b data-fa="bars"></b></div><i id="o" data-fa="bars"></i>';
    hydrateIcons(document.getElementById('r'));
    expect(document.querySelectorAll('svg')).toHaveLength(1);
    expect(document.getElementById('o').children).toHaveLength(0);
  });

  it('is idempotent', () => {
    document.body.innerHTML = '<button id="a" data-fa="bars">Menu</button>';
    hydrateIcons();
    hydrateIcons();
    const b = document.getElementById('a');
    expect(b.querySelectorAll('svg')).toHaveLength(1);
    expect(b.textContent.trim()).toBe('Menu');
  });
});

describe('name integrity (ADR 0017)', () => {
  const sources = () => {
    const files = ['app.js', 'index.html'];
    for (const f of readdirSync(join(webDir, 'lib'))) if (f.endsWith('.js') && f !== 'icons.js' && !f.startsWith('turndown')) files.push(`lib/${f}`);
    for (const d of readdirSync(join(webDir, 'plugins'), { withFileTypes: true })) if (d.isDirectory()) files.push(`plugins/${d.name}/plugin.js`);
    return files.map((f) => [f, read(f)]);
  };
  const names = new Set(Object.keys(ICONS));

  it('every name given to data-fa, setIcon or an icon: property is a bundled icon', () => {
    const bad = [];
    for (const [file, src] of sources()) {
      const found = [
        ...src.matchAll(/data-fa="([^"]*)"/g),
        ...src.matchAll(/\bsetIcon\([^,()]+(?:\([^()]*\))?,\s*['"]([a-z0-9-]+)['"]/g),
        ...src.matchAll(/\bicon:\s*['"]([a-z0-9-]+)['"]/g),
      ];
      for (const m of found) if (!names.has(m[1])) bad.push(`${file}: ${m[1]}`);
    }
    expect(bad).toEqual([]);
  });

  it('every bundled icon is used at least once, so the map stays minimal', () => {
    const all = sources().map(([, s]) => s).join('\n');
    const unused = [...names].filter((n) => !new RegExp(`["'\`]${n}["'\`]`).test(all));
    expect(unused).toEqual([]);
  });

  it('the CSS marks use a mask with its -webkit- twin', () => {
    const css = read('style.css');
    expect(css).toContain('-webkit-mask: url("data:image/svg+xml');
    expect(css).toMatch(/[^-]mask: url\("data:image\/svg\+xml/);
  });
});
