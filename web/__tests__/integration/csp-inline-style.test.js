/**
 * #130: the CSP is `style-src 'self'`, which blocks inline `style=`
 * attributes. index.html must therefore carry none.
 */
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');
const css = readFileSync(join(here, '..', '..', 'style.css'), 'utf8');

describe('CSP style-src compliance', () => {
  it('index.html has no inline style attributes', () => {
    expect(html.match(/\sstyle\s*=/gi) || []).toEqual([]);
  });

  it('the spacing helpers that replaced them exist in style.css', () => {
    expect(css).toMatch(/\.settings-subheading--spaced\s*\{[^}]*margin-top:\s*1\.5rem/);
    expect(css).toMatch(/\.setting--spaced\s*\{[^}]*margin-top:\s*0\.75rem/);
  });
});
