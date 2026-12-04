/**
 * #145: the Settings nav is grouped under headings, and the body sections
 * follow the nav order. Parses the real index.html.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const GROUPS = [
  ['Interface', ['appearance', 'localization', 'tree', 'topbar', 'status', 'homepage']],
  ['Writing', ['editor', 'keybindings', 'templates', 'daily', 'attachments']],
  ['Notebook', ['data', 'trash', 'offline']],
  ['Security', ['lock', 'encryption']],
  ['Extensions', ['integrations', 'plugins']],
  ['System', ['server', 'about']],
];

let doc;
beforeEach(() => {
  doc = new DOMParser().parseFromString(html, 'text/html');
});

describe('settings structure (#145)', () => {
  test('the nav lists six group headings, each followed by its entries in order', () => {
    const nav = doc.querySelector('.settings-nav');
    const seen = [];
    for (const el of nav.children) {
      if (el.classList.contains('settings-nav-group')) seen.push([el.textContent.trim(), []]);
      else seen[seen.length - 1][1].push(el.dataset.target.replace(/^set-/, ''));
    }
    expect(seen).toEqual(GROUPS);
  });

  test('group headings are not buttons and not focusable', () => {
    for (const h of doc.querySelectorAll('.settings-nav-group')) {
      expect(h.tagName).not.toBe('BUTTON');
      expect(h.hasAttribute('tabindex')).toBe(false);
    }
  });

  test('body sections appear in the same order as the nav', () => {
    const nav = [...doc.querySelectorAll('.settings-nav button')].map((b) => b.dataset.target);
    const body = [...doc.querySelectorAll('#settings-body > .settings-section')].map((s) => s.id);
    expect(body).toEqual(nav);
  });

  test('every nav target still resolves to a section', () => {
    for (const b of doc.querySelectorAll('.settings-nav button')) {
      expect(doc.getElementById(b.dataset.target)).not.toBeNull();
    }
  });
});
