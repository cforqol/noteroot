/**
 * #400, ADR 0018: the Show icon labels setting is wired in the markup and the
 * label-hiding CSS is scoped, accessible and free of the old literal height.
 */
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..');
const html = readFileSync(join(root, 'index.html'), 'utf8');
const css = readFileSync(join(root, 'style.css'), 'utf8');
const doc = new DOMParser().parseFromString(html, 'text/html');

test('Appearance holds the checkbox, right after Text size', () => {
  const cb = doc.querySelector('#set-appearance input[type=checkbox][data-setting="iconLabels"]');
  expect(cb).not.toBeNull();
  const label = cb.closest('label');
  expect(label.textContent).toContain('Show icon labels');
  expect(label.previousElementSibling.textContent).toContain('Text size');
});

const rules = [...css.replace(/\/\*[\s\S]*?\*\//g, '').matchAll(/([^{}]+)\{([^}]*)\}/g)].map((m) => ({ sel: m[1].trim(), body: m[2] }));

test('every .btn-label rule under data-icon-labels is scoped by a container and never display:none', () => {
  const hide = rules.filter((r) => /\[data-icon-labels="off"\]/.test(r.sel));
  expect(hide.length).toBeGreaterThan(0);
  for (const r of hide) {
    for (const part of r.sel.split(/,(?![^(]*\))/).map((p) => p.trim())) {
      if (!part.includes('.btn-label')) continue;
      expect(part).toMatch(/:is\([^)]*(topbar|note-bar|toolbar|tree-tools|multi-bar|dock)/);
    }
    expect(r.body).not.toMatch(/display\s*:\s*none/);
  }
  expect(hide.some((r) => /clip/.test(r.body))).toBe(true);
});

test('the search popup follows --topbar-h; no literal 49px remains', () => {
  expect(css).not.toMatch(/\b49px\b/);
  const popup = rules.find((r) => /^\.search-popup$/.test(r.sel));
  expect(popup.body).toMatch(/top:\s*var\(--topbar-h\)/);
  expect(css).toMatch(/--topbar-h:\s*39px/);
});
