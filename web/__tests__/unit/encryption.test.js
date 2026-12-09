import { jest } from '@jest/globals';
import {
  encryptionStatus, encryptionEstimate, enableEncryption, unlockEncryption,
  lockEncryption, disableEncryption, resumeEncryption, hideNames, cancelEncryption,
} from '../../lib/notes-api.js';
import {
  describeEncryption, describeJob, describeEstimate, describeKeysVisible, applyKeysWarning, formatDuration, isEncryptionLocked, MIN_PASSWORD_LEN,
} from '../../lib/encryption.js';
import { setOnline } from '../../lib/offline.js';

afterEach(() => setOnline(true));

function mockFetch(responses) {
  const calls = [];
  const f = jest.fn(async (url, init) => {
    calls.push({ url, init });
    const next = responses.shift() ?? { status: 200, body: {} };
    return {
      ok: next.status >= 200 && next.status < 300,
      status: next.status,
      statusText: '',
      headers: { get: () => '' },
      json: async () => next.body,
      clone() { return this; },
    };
  });
  f.calls = calls;
  return f;
}

describe('encryption API client', () => {
  test('status and estimate are plain GETs', async () => {
    const f = mockFetch([{ status: 200, body: { enabled: false } }, { status: 200, body: { noteFiles: 2 } }]);
    expect(await encryptionStatus('my nb', f)).toEqual({ enabled: false });
    expect((await encryptionEstimate('nb', f)).noteFiles).toBe(2);
    expect(f.calls[0].url).toBe('/n/my%20nb/encryption');
    expect(f.calls[0].init.method).toBe('GET');
    expect(f.calls[1].url).toBe('/n/nb/encryption/estimate');
  });

  test('enable/unlock/resume POST the password as JSON', async () => {
    const f = mockFetch([{ status: 202, body: {} }, { status: 200, body: {} }, { status: 202, body: {} }]);
    await enableEncryption('nb', 'pw-one-two', f);
    await unlockEncryption('nb', 'pw-one-two', f);
    await resumeEncryption('nb', 'pw-one-two', f);
    expect(f.calls.map((c) => c.url)).toEqual([
      '/n/nb/encryption/enable', '/n/nb/encryption/unlock', '/n/nb/encryption/resume',
    ]);
    for (const c of f.calls) {
      expect(c.init.method).toBe('POST');
      expect(c.init.headers['Content-Type']).toBe('application/json');
      expect(JSON.parse(c.init.body)).toEqual({ password: 'pw-one-two' });
    }
  });

  test('disable always sends confirm: true', async () => {
    const f = mockFetch([{ status: 202, body: {} }]);
    await disableEncryption('nb', 'pw-one-two', f);
    expect(JSON.parse(f.calls[0].init.body)).toEqual({ password: 'pw-one-two', confirm: true });
  });

  test('lock POSTs with no password', async () => {
    const f = mockFetch([{ status: 200, body: {} }]);
    await lockEncryption('nb', f);
    expect(f.calls[0].url).toBe('/n/nb/encryption/lock');
    expect(f.calls[0].init.body).toBeUndefined();
  });

  test('errors carry status and the encryption code', async () => {
    const f = mockFetch([
      { status: 403, body: { error: 'wrong password' } },
      { status: 423, body: { error: 'notebook is locked', code: 'encryption_locked' } },
    ]);
    await expect(unlockEncryption('nb', 'x', f)).rejects.toMatchObject({ status: 403, message: 'wrong password' });
    await expect(encryptionStatus('nb', f)).rejects.toMatchObject({ status: 423, code: 'encryption_locked' });
  });

  test('mutations are refused offline', async () => {
    setOnline(false);
    const f = mockFetch([]);
    await expect(enableEncryption('nb', 'pw-one-two', f)).rejects.toThrow();
    expect(f.calls).toHaveLength(0);
  });
});

describe('encryption display helpers', () => {
  test('describeEncryption', () => {
    expect(describeEncryption(null)).toMatch(/open a notebook/i);
    expect(describeEncryption({ enabled: false })).toMatch(/not encrypted/i);
    expect(describeEncryption({ enabled: true, locked: false })).toMatch(/encrypted.*unlocked/i);
    expect(describeEncryption({ enabled: true, locked: true })).toMatch(/locked/i);
    expect(describeEncryption({ enabled: true, locked: false, pending: 'encrypt' })).toMatch(/unfinished.*encrypt/i);
    expect(describeEncryption({ enabled: true, locked: false, pending: 'decrypt' })).toMatch(/unfinished.*decrypt/i);
  });

  test('describeEncryption does not call a running conversion unfinished', () => {
    const run = (direction) => ({ enabled: true, locked: false, pending: direction, job: { state: 'running', direction } });
    expect(describeEncryption(run('encrypt'))).toMatch(/encrypting/i);
    expect(describeEncryption(run('encrypt'))).not.toMatch(/unfinished|resume/i);
    expect(describeEncryption(run('decrypt'))).toMatch(/decrypting/i);
    // A stopped or absent job still means an unfinished run.
    const failed = { enabled: true, pending: 'encrypt', job: { state: 'failed' } };
    expect(describeEncryption(failed)).toMatch(/unfinished/i);
  });

  test('describeJob says Starting… for a request that has not returned yet', () => {
    expect(describeJob({ state: 'starting', direction: 'encrypt' })).toBe('Starting…');
  });

  test('describeEncryption says when file names are still visible', () => {
    const open = { enabled: true, locked: false };
    expect(describeEncryption({ ...open, namesHidden: false })).toMatch(/file names are still visible/i);
    expect(describeEncryption({ ...open, locked: true, namesHidden: false })).toMatch(/file names are still visible/i);
    expect(describeEncryption({ ...open, namesHidden: true })).not.toMatch(/visible/i);
    // An older server does not send the field: say nothing rather than guess.
    expect(describeEncryption(open)).not.toMatch(/visible/i);
    expect(describeEncryption({ enabled: false, namesHidden: false })).not.toMatch(/visible/i);
  });

  test('describeKeysVisible warns in plain words only when the server says keys are visible', () => {
    const plain = describeKeysVisible({ enabled: false, keysVisible: true });
    expect(plain).toMatch(/note names, folder structure and sizes/i);
    expect(plain).toMatch(/object keys/i);
    expect(plain).toMatch(/encrypt/i);
    expect(plain).toMatch(/approximate sizes stay visible/i);
    // An encrypted notebook with plain file names is told to hide them.
    expect(describeKeysVisible({ enabled: true, namesHidden: false, keysVisible: true })).toMatch(/hide file names/i);
    // A locked notebook cannot hide names until it is unlocked.
    expect(describeKeysVisible({ enabled: true, locked: true, namesHidden: false, keysVisible: true })).toMatch(/unlock this notebook, then use hide file names/i);
    // The hide button is not offered while a run is unfinished.
    const pend = describeKeysVisible({ enabled: true, pending: 'encrypt', keysVisible: true });
    expect(pend).toMatch(/resume the unfinished run/i);
    expect(pend).not.toMatch(/use hide file names/i);
    // Nothing for a hidden, absent or older-server answer.
    expect(describeKeysVisible({ enabled: true, namesHidden: true, keysVisible: false })).toBe('');
    expect(describeKeysVisible({ enabled: false })).toBe('');
    expect(describeKeysVisible(null)).toBe('');
  });

  test('applyKeysWarning fills and shows the element, or hides it', () => {
    const el = document.createElement('p');
    el.hidden = true;
    applyKeysWarning(el, { enabled: false, keysVisible: true });
    expect(el.hidden).toBe(false);
    expect(el.textContent).toMatch(/object keys/);
    applyKeysWarning(el, { enabled: true, namesHidden: true, keysVisible: false });
    expect(el.hidden).toBe(true);
    expect(el.textContent).toBe('');
    expect(() => applyKeysWarning(null, {})).not.toThrow();
  });

  test('cancelEncryption POSTs to cancel and returns the status', async () => {
    const f = mockFetch([{ status: 200, body: { job: { state: 'canceled' } } }]);
    expect(await cancelEncryption('my nb', f)).toEqual({ job: { state: 'canceled' } });
    expect(f.calls[0].url).toBe('/n/my%20nb/encryption/cancel');
    expect(f.calls[0].init.method).toBe('POST');
  });

  test('describeJob words a canceled and a paused run', () => {
    expect(describeJob({ state: 'canceled', direction: 'encrypt' })).toBe('Encrypting canceled. Resume to finish.');
    expect(describeJob({ state: 'running', direction: 'decrypt', paused: true, done: 2, total: 9 }))
      .toBe('Decrypting paused: waiting for the storage to come back… 2 of 9 files');
    expect(describeJob({ state: 'running', direction: 'encrypt', done: 2, total: 9 })).toBe('Encrypting… 2 of 9 files');
  });

  test('hideNames POSTs the password to hide-names', async () => {
    const f = mockFetch([{ status: 202, body: { namesHidden: false } }]);
    expect(await hideNames('my nb', 'pw-one-two', f)).toEqual({ namesHidden: false });
    expect(f.calls[0].url).toBe('/n/my%20nb/encryption/hide-names');
    expect(f.calls[0].init.method).toBe('POST');
    expect(JSON.parse(f.calls[0].init.body)).toEqual({ password: 'pw-one-two' });
  });

  test('describeJob', () => {
    expect(describeJob(null)).toBe('');
    expect(describeJob({ state: 'running', direction: 'encrypt', done: 3, total: 10 })).toBe('Encrypting… 3 of 10 files');
    expect(describeJob({ state: 'running', direction: 'decrypt', done: 0, total: 0 })).toBe('Decrypting…');
    expect(describeJob({ state: 'done', direction: 'encrypt', done: 10, total: 10 })).toBe('Finished encrypting 10 files.');
    expect(describeJob({ state: 'done', direction: 'decrypt', done: 1, total: 1 })).toBe('Finished decrypting 1 file.');
    expect(describeJob({ state: 'failed', direction: 'encrypt', error: 'stopped at vault/a.md: i/o error' }))
      .toBe('Encrypting stopped: stopped at vault/a.md: i/o error');
  });

  test('describeEstimate and formatDuration', () => {
    expect(formatDuration(0.2)).toBe('under a second');
    expect(formatDuration(1)).toBe('about 1 second');
    expect(formatDuration(45)).toBe('about 45 seconds');
    expect(formatDuration(90)).toBe('about 2 minutes');
    expect(formatDuration(3 * 3600)).toBe('about 3 hours');
    const t = describeEstimate({ noteFiles: 2, notesBytes: 2048, resourceFiles: 1, resourcesBytes: 5 * 1024 * 1024, estimatedSeconds: 30 });
    expect(t).toContain('2 notes');
    expect(t).toContain('2.0 KB');
    expect(t).toContain('1 attachment');
    expect(t).toContain('5.0 MB');
    expect(t).toContain('about 30 seconds');
  });

  test('isEncryptionLocked recognises only the encryption 423', () => {
    expect(isEncryptionLocked({ status: 423, code: 'encryption_locked' })).toBe(true);
    expect(isEncryptionLocked({ status: 423, message: 'locked' })).toBe(false);
    expect(isEncryptionLocked(null)).toBe(false);
  });

  test('min password length matches the server', () => {
    expect(MIN_PASSWORD_LEN).toBe(8);
  });
});

describe('getTrashedNote', () => {
  test('GETs the preview by trash entry name', async () => {
    const { getTrashedNote } = await import('../../lib/notes-api.js');
    const f = mockFetch([{ status: 200, body: { html: '<p>x</p>', origPath: 'a.md' } }]);
    expect((await getTrashedNote('my nb', 'a b_c.md', f)).origPath).toBe('a.md');
    expect(f.calls[0].url).toBe('/n/my%20nb/trash/note?name=a%20b_c.md');
    expect(f.calls[0].init.method).toBe('GET');
  });
});

describe('describeJob with an unknown state', () => {
  test('says nothing rather than guessing', () => {
    expect(describeJob({ state: 'queued', direction: 'encrypt' })).toBe('');
  });
});
