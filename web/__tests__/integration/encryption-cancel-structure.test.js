/**
 * #278: the Cancel run button exists in Settings, Encryption, starts hidden,
 * and app.js shows it only while a run is going and sends the cancel.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');
const appJs = readFileSync(join(here, '..', '..', 'app.js'), 'utf8');

describe('cancel run button (#278)', () => {
  test('is a real button in the Encryption section, hidden until a run goes', () => {
    const doc = new DOMParser().parseFromString(html, 'text/html');
    const el = doc.querySelector('#set-encryption button#encryption-cancel');
    expect(el).not.toBeNull();
    expect(el.hasAttribute('hidden')).toBe(true);
    expect(el.textContent.trim()).toBe('Cancel run');
  });

  test('app.js shows it while running, sends the cancel and words a 202 as stopping', () => {
    expect(appJs).toMatch(/\$\("encryption-cancel"\)\.hidden = !running;/);
    expect(appJs).toMatch(/\$\("encryption-cancel"\)\?\.addEventListener\("click", actionCancelEncryption\)/);
    expect(appJs).toMatch(/notesApi\.cancelEncryption\(slug\)/);
    expect(appJs).toMatch(/Stopping the run/);
  });
});
