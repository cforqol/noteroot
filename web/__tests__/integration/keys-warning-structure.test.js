/**
 * #269: the storage warning in Settings, Encryption exists in the real
 * index.html, is hidden until the server says keys are visible, and is
 * announced politely by a screen reader; app.js fills it through the
 * tested helper.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');
const appJs = readFileSync(join(here, '..', '..', 'app.js'), 'utf8');

describe('keys visible warning (#269)', () => {
  let doc;
  beforeEach(() => {
    doc = new DOMParser().parseFromString(html, 'text/html');
  });

  test('sits in the Encryption section, hidden, labelled and live', () => {
    const el = doc.querySelector('#set-encryption #encryption-keys-warning');
    expect(el).not.toBeNull();
    expect(el.hasAttribute('hidden')).toBe(true);
    expect(el.getAttribute('role')).toBe('note');
    expect(el.getAttribute('aria-live')).toBe('polite');
    expect(el.getAttribute('aria-label')).toBeTruthy();
  });

  test('app.js feeds it from the encryption state on every settings sync', () => {
    expect(appJs).toMatch(/applyKeysWarning\(\$\("encryption-keys-warning"\), st\)/);
    expect(appJs).toMatch(/import \{[^}]*applyKeysWarning[^}]*\} from '\/lib\/encryption\.js'/);
  });
});
