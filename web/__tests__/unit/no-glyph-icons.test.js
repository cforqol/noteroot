/** @jest-environment jsdom */
// ADR 0017: every icon is a bundled SVG, never an emoji or a Unicode symbol
// glyph. This guard keeps them from creeping back into the markup and the code.
import { describe, it, expect } from '@jest/globals';
import { readFileSync, readdirSync } from 'node:fs';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { hydrateIcons } from '../../lib/icons.js';

const webDir = join(dirname(fileURLToPath(import.meta.url)), '..', '..');
const read = (p) => readFileSync(join(webDir, p), 'utf8');

const GLYPH = /\p{Extended_Pictographic}|[\u2190-\u21FF\u2300-\u23FF\u25A0-\u27BF\u2B00-\u2BFF\u22EE\u22EF\u229E\u229F\u27F3\u00D7\u2039\u203A\uFF0B]/u;
const PROSE_OK = ['Ctrl/⌘', '⌘', ' → ', 'Settings →', '↔', 'Alt+↑/↓', 'A→Z', '…'];

const stripProse = (s) => PROSE_OK.reduce((t, p) => t.split(p).join(''), s);
const isGlyphText = (s) => GLYPH.test(stripProse(s)) || ['?', '+'].includes(s.trim());

function jsFiles() {
  const out = ['app.js'];
  for (const f of readdirSync(join(webDir, 'lib'))) {
    if (f.endsWith('.js') && !f.startsWith('turndown') && f !== 'help.js') out.push(`lib/${f}`);
  }
  for (const d of readdirSync(join(webDir, 'plugins'), { withFileTypes: true })) {
    if (d.isDirectory()) out.push(`plugins/${d.name}/plugin.js`);
  }
  return out;
}

/** Lines of code that carry a glyph, without comments, prose and tagged lines. */
export function glyphLines(src) {
  const hits = [];
  src.split('\n').forEach((line, i) => {
    const t = line.trim();
    if (t.startsWith('//') || t.startsWith('*') || t.startsWith('/*')) return;
    if (line.includes('glyph-ok:')) return;
    const code = line.replace(/\s\/\/\s.*$/, '');
    if (GLYPH.test(stripProse(code))) hits.push(`${i + 1}: ${t.slice(0, 100)}`);
  });
  return hits;
}

describe('the guard itself', () => {
  it('flags emoji, arrows, geometric shapes and a bare question mark', () => {
    for (const g of ['🔍', '⚙', '▾', '▶', '↺', '✕', '⋯', '⋮', '⊞', '⟳', '☰', '✓', '×', '‹', '›', '＋', '?', '+']) expect(isGlyphText(g)).toBe(true);
  });

  it('lets keyboard and prose text through', () => {
    for (const t of ['Ctrl/⌘+S', 'Settings → Editor', 'Alt+↑/↓', 'Loading…', 'Help?', 'Copy', 'A+B']) expect(isGlyphText(t)).toBe(false);
  });

  it('skips comments and tagged lines but not code', () => {
    expect(glyphLines('// ⋯ menu\n * 🔍\nconst a = "🔍";\nconst b = "🔍"; // glyph-ok: user data\nconst c = 1; // ⚙ note')).toEqual(['3: const a = "🔍";']);
  });
});

describe('index.html', () => {
  document.body.innerHTML = read('index.html').replace(/^[\s\S]*?<body[^>]*>/i, '').replace(/<\/body>[\s\S]*$/i, '');
  hydrateIcons();

  it('has no glyph text in a button or an icon holder', () => {
    const bad = [...document.querySelectorAll('button, .caret, .sync-icon, .tree-locked-icon')]
      .filter((el) => isGlyphText(el.textContent))
      .map((el) => `${el.id || el.className}: ${el.textContent.trim()}`);
    expect(bad).toEqual([]);
  });

  it('gives an icon-only button an accessible name', () => {
    const bad = [...document.querySelectorAll('button')]
      .filter((el) => el.querySelector('svg.fa-icon') && !el.textContent.trim() && !el.getAttribute('aria-label'))
      .map((el) => el.id || el.className);
    expect(bad).toEqual([]);
  });

  it('draws an icon in every data-fa element', () => {
    for (const el of document.querySelectorAll('[data-fa]')) expect(el.querySelector('svg.fa-icon')).not.toBeNull();
  });
});

describe('source files', () => {
  it.each(jsFiles())('%s has no glyph icon', (file) => {
    expect(glyphLines(read(file))).toEqual([]);
  });
});
