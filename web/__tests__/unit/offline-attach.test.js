/**
 * Images added while offline (#157): tokens, sniffing, caps and the queueing path.
 */
import { jest } from '@jest/globals';
import {
  OfflineAttachError, OFFLINE_ATTACH_MAX, OFFLINE_ATTACH_BUDGET, STORAGE_MARGIN,
  placeholderFor, findTokens, hasToken, resolveTokens, discardTokens, sniffImageType, queueImage, followResolved,
} from '../../lib/offline-attach.js';
import { OfflineStoreQuotaError } from '../../lib/offline-store.js';
import { sha256Hex } from '../../lib/upload.js';

const SHA_A = 'a'.repeat(64);
const SHA_B = 'b1'.repeat(32);

const PNG = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3];
// jsdom's File has no arrayBuffer(); a browser's does.
const fileOf = (bytes, name = 'pic.png', type = 'image/png') => {
  const u = new Uint8Array(bytes);
  return { name, type, size: u.length, arrayBuffer: async () => u.buffer.slice(u.byteOffset, u.byteOffset + u.length) };
};
const ascii = (s) => [...s].map((c) => c.charCodeAt(0));

describe('tokens', () => {
  test('the placeholder is an image embed of the pending scheme, with the label escaped', () => {
    expect(placeholderFor('cat.png', SHA_A)).toBe(`![cat.png](nr-upload:${SHA_A})`);
    expect(placeholderFor('a[1](x).png', SHA_A)).toBe(`![a\\[1\\]\\(x\\).png](nr-upload:${SHA_A})`);
  });

  test('a crafted file name cannot break out of the placeholder or become a link (SEC-1.3)', () => {
    const p = placeholderFor('a\r\nb](https://evil.example)\t<c>`d`', SHA_A);
    expect(p).not.toMatch(/[\r\n\t]/);
    expect(p).toBe(`![a b\\]\\(https://evil.example\\) \\<c\\>\\\`d\\\`](nr-upload:${SHA_A})`);
    expect(findTokens(p)).toEqual([SHA_A]);
    expect(placeholderFor(undefined, SHA_A)).toBe(`![undefined](nr-upload:${SHA_A})`);
  });

  test('discardTokens escapes and flattens the name so it cannot become a live link (SEC-1.3)', () => {
    const out = discardTokens(`![i](nr-upload:${SHA_A})`, SHA_A, 'a\r\nb](https://evil.example)<x>`y`');
    expect(out).toBe('[image not uploaded: a b\\]\\(https://evil.example\\)\\<x\\>\\`y\\`]');
    expect(out).not.toMatch(/[\r\n]/);
    expect(discardTokens(`![i](nr-upload:${SHA_A})`, SHA_A, 'back\\slash')).toBe('[image not uploaded: back\\\\slash]');
  });

  test('findTokens returns each strict 64 hex token once and ignores look-alikes', () => {
    const text = `x nr-upload:${SHA_A} y nr-upload:${SHA_B} z nr-upload:${SHA_A} nr-upload:${'A'.repeat(64)} nr-upload:${'a'.repeat(63)} nr-upload:${SHA_A}ab`;
    expect(findTokens(text)).toEqual([SHA_B, SHA_A].sort((p, q) => text.indexOf(p) - text.indexOf(q)));
    expect(findTokens('no scheme here')).toEqual([]);
    expect(findTokens(undefined)).toEqual([]);
    expect(findTokens(42)).toEqual([]);
    expect(hasToken(`![i](nr-upload:${SHA_A})`, SHA_A)).toBe(true);
    expect(hasToken(`![i](nr-upload:${SHA_A})`, SHA_B)).toBe(false);
  });

  test('resolveTokens swaps the scheme for the resource link, all of them or only the listed shas', () => {
    const text = `![a](nr-upload:${SHA_A}) and ![b](nr-upload:${SHA_B})`;
    expect(resolveTokens(text, 'my book')).toBe(`![a](/n/my%20book/resources/${SHA_A}) and ![b](/n/my%20book/resources/${SHA_B})`);
    expect(resolveTokens(text, 'nb', [SHA_B])).toBe(`![a](nr-upload:${SHA_A}) and ![b](/n/nb/resources/${SHA_B})`);
    expect(resolveTokens('plain', 'nb')).toBe('plain');
    expect(resolveTokens(undefined, 'nb')).toBeUndefined();
  });

  test('discardTokens turns the embed (or a bare token) into plain text and leaves other images', () => {
    const text = `a ![pic \\[x\\]](nr-upload:${SHA_A}) b nr-upload:${SHA_A} c ![o](nr-upload:${SHA_B})`;
    expect(discardTokens(text, SHA_A, 'pic.png')).toBe(`a [image not uploaded: pic.png] b [image not uploaded: pic.png] c ![o](nr-upload:${SHA_B})`);
    expect(discardTokens(`![i](nr-upload:${SHA_A})`, SHA_A, 'a\nb')).toBe('[image not uploaded: a b]');
    expect(discardTokens('nothing', SHA_A, 'n')).toBe('nothing');
    expect(discardTokens(null, SHA_A, 'n')).toBeNull();
  });
});

describe('sniffImageType', () => {
  test.each([
    ['png', PNG, 'image/png'],
    ['jpeg', [0xff, 0xd8, 0xff, 0xe0, 0], 'image/jpeg'],
    ['gif87a', ascii('GIF87a....'), 'image/gif'],
    ['gif89a', ascii('GIF89a....'), 'image/gif'],
    ['webp', [...ascii('RIFF'), 1, 2, 3, 4, ...ascii('WEBPVP8 ')], 'image/webp'],
    ['avif', [0, 0, 0, 0x1c, ...ascii('ftypavif'), 0, 0], 'image/avif'],
    ['avif sequence', [0, 0, 0, 0x1c, ...ascii('ftypavis'), 0, 0], 'image/avif'],
  ])('%s by its magic number', (_n, bytes, mime) => {
    expect(sniffImageType(new Uint8Array(bytes))).toBe(mime);
  });

  test('anything else is refused: svg, html, a wav, a short buffer, an almost-png', () => {
    expect(sniffImageType(new Uint8Array(ascii('<svg xmlns="http://www.w3.org/2000/svg"/>')))).toBeNull();
    expect(sniffImageType(new Uint8Array(ascii('<html>')))).toBeNull();
    expect(sniffImageType(new Uint8Array([...ascii('RIFF'), 0, 0, 0, 0, ...ascii('WAVEfmt ')]))).toBeNull();
    expect(sniffImageType(new Uint8Array([0x89, 0x50]))).toBeNull();
    expect(sniffImageType(new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0, 0, 0, 0]))).toBeNull();
    expect(sniffImageType(new Uint8Array([...ascii('....ftypmp42'), 0]))).toBeNull();
    expect(sniffImageType(new Uint8Array([]))).toBeNull();
  });

  test('takes an ArrayBuffer too', () => {
    expect(sniffImageType(new Uint8Array(PNG).buffer)).toBe('image/png');
  });
});

describe('queueImage', () => {
  function setup({ blobs = [], bytes = 0, protection = 'device-key', enqueueUpload } = {}) {
    const store = {
      protection,
      listBlobs: jest.fn(async () => blobs),
      blobStats: jest.fn(async () => ({ count: blobs.length, bytes })),
      enqueueUpload: enqueueUpload || jest.fn(async () => ({ seq: 1, opId: 'o1' })),
    };
    const prepareQueue = jest.fn(async () => store);
    return { store, prepareQueue };
  }
  const roomy = async () => ({ quota: 1e12, usage: 0 });

  test('stores the bytes with their sha and returns the placeholder', async () => {
    const { store, prepareQueue } = setup();
    const file = fileOf(PNG, 'cat.png');
    const r = await queueImage({ file, slug: 'nb', path: 'a.md', prepareQueue, estimate: roomy, canHash: true });
    const sha = await sha256Hex(new Uint8Array(PNG));
    expect(r).toEqual({ sha, name: 'cat.png', state: 'queued', placeholder: `![cat.png](nr-upload:${sha})` });
    expect(prepareQueue).toHaveBeenCalledWith('nb', 'a.md');
    const arg = store.enqueueUpload.mock.calls[0][0];
    expect(arg).toMatchObject({ slug: 'nb', path: 'a.md', sha, name: 'cat.png', mime: 'image/png' });
    expect(Array.from(new Uint8Array(arg.bytes))).toEqual(PNG);
  });

  test('uses the defaults: no storage estimate means no check, a nameless file is "image", WebCrypto is detected', async () => {
    const { store, prepareQueue } = setup();
    const r = await queueImage({ file: fileOf(PNG, ''), slug: 'nb', path: 'a.md', prepareQueue });
    expect(r.name).toBe('image');
    expect(store.enqueueUpload).toHaveBeenCalledTimes(1);
  });

  test('an image the browser calls text but whose bytes are an image is accepted by its bytes', async () => {
    const { prepareQueue } = setup();
    const r = await queueImage({ file: fileOf(PNG, 'x.txt', 'text/plain'), slug: 'nb', path: 'a.md', prepareQueue, estimate: roomy, canHash: true });
    expect(r.state).toBe('queued');
  });

  test.each([
    ['an svg', () => fileOf(ascii('<svg/>'), 'x.png', 'image/png'), 'type'],
    ['a file over the cap', () => ({ size: OFFLINE_ATTACH_MAX + 1, name: 'big.png', arrayBuffer: async () => { throw new Error('read'); } }), 'too-large'],
  ])('refuses %s before touching the store', async (_n, make, code) => {
    const { store, prepareQueue } = setup();
    const e = await queueImage({ file: make(), slug: 'nb', path: 'a.md', prepareQueue, estimate: roomy, canHash: true }).catch((x) => x);
    expect(e).toBeInstanceOf(OfflineAttachError);
    expect(e.code).toBe(code);
    expect(e.message).toMatch(/./);
    expect(store.enqueueUpload).not.toHaveBeenCalled();
    if (code === 'type') expect(prepareQueue).not.toHaveBeenCalled();
  });

  test('refuses without WebCrypto (an insecure page cannot hash or seal)', async () => {
    const { store, prepareQueue } = setup();
    await expect(queueImage({ file: fileOf(PNG), slug: 'nb', path: 'a.md', prepareQueue, canHash: false })).rejects.toMatchObject({ code: 'insecure' });
    expect(prepareQueue).not.toHaveBeenCalled();
    expect(store.enqueueUpload).not.toHaveBeenCalled();
  });

  test('refuses what an offline edit would refuse, and a store that is not sealed', async () => {
    const refused = Object.assign(new Error('locked notebook'), { name: 'OfflineError' });
    const a = { prepareQueue: jest.fn(async () => { throw refused; }) };
    await expect(queueImage({ file: fileOf(PNG), slug: 'nb', path: 'a.md', ...a, canHash: true })).rejects.toBe(refused);
    const b = setup({ protection: 'none' });
    await expect(queueImage({ file: fileOf(PNG), slug: 'nb', path: 'a.md', prepareQueue: b.prepareQueue, canHash: true })).rejects.toMatchObject({ code: 'no-key' });
    expect(b.store.enqueueUpload).not.toHaveBeenCalled();
  });

  test('the same image again stores nothing and reuses the token; an uploaded one gives the final link', async () => {
    const sha = await sha256Hex(new Uint8Array(PNG));
    const queued = setup({ blobs: [{ sha, state: 'queued' }, { sha: SHA_B, state: 'queued' }] });
    const r = await queueImage({ file: fileOf(PNG, 'again.png'), slug: 'nb', path: 'b.md', prepareQueue: queued.prepareQueue, canHash: true });
    expect(r).toMatchObject({ sha, state: 'queued', placeholder: `![again.png](nr-upload:${sha})` });
    expect(queued.store.enqueueUpload).not.toHaveBeenCalled();
    const done = setup({ blobs: [{ sha, state: 'done' }] });
    const d = await queueImage({ file: fileOf(PNG, 'again.png'), slug: 'nb', path: 'b.md', prepareQueue: done.prepareQueue, canHash: true });
    expect(d).toMatchObject({ sha, state: 'done', placeholder: `![again.png](/n/nb/resources/${sha})` });
    expect(done.store.enqueueUpload).not.toHaveBeenCalled();
  });

  test('refuses when the queued images would pass the device budget', async () => {
    const { store, prepareQueue } = setup({ bytes: OFFLINE_ATTACH_BUDGET - 5 });
    await expect(queueImage({ file: fileOf(PNG), slug: 'nb', path: 'a.md', prepareQueue, estimate: roomy, canHash: true })).rejects.toMatchObject({ code: 'budget' });
    expect(store.enqueueUpload).not.toHaveBeenCalled();
  });

  test('refuses when the browser has less than twice the size plus the margin free', async () => {
    const need = 2 * PNG.length + STORAGE_MARGIN;
    const tight = setup();
    await expect(queueImage({
      file: fileOf(PNG), slug: 'nb', path: 'a.md', prepareQueue: tight.prepareQueue, canHash: true, estimate: async () => ({ quota: 1000 + need, usage: 1001 }),
    })).rejects.toMatchObject({ code: 'space' });
    expect(tight.store.enqueueUpload).not.toHaveBeenCalled();
    const exact = setup();
    await queueImage({
      file: fileOf(PNG), slug: 'nb', path: 'a.md', prepareQueue: exact.prepareQueue, canHash: true, estimate: async () => ({ quota: 1000 + need, usage: 1000 }),
    });
    expect(exact.store.enqueueUpload).toHaveBeenCalled();
  });

  test('an estimate that fails or says nothing does not block the write', async () => {
    for (const estimate of [async () => { throw new Error('no'); }, async () => ({ quota: undefined, usage: 5 })]) {
      const { store, prepareQueue } = setup();
      await queueImage({ file: fileOf(PNG), slug: 'nb', path: 'a.md', prepareQueue, canHash: true, estimate });
      expect(store.enqueueUpload).toHaveBeenCalled();
    }
  });

  test('a write the browser refuses for space is a quota refusal, other errors pass through', async () => {
    const quota = setup({ enqueueUpload: async () => { throw new OfflineStoreQuotaError(); } });
    await expect(queueImage({ file: fileOf(PNG), slug: 'nb', path: 'a.md', prepareQueue: quota.prepareQueue, canHash: true })).rejects.toMatchObject({ code: 'quota', name: 'OfflineAttachError' });
    const boom = new Error('boom');
    const other = setup({ enqueueUpload: async () => { throw boom; } });
    await expect(queueImage({ file: fileOf(PNG), slug: 'nb', path: 'a.md', prepareQueue: other.prepareQueue, canHash: true })).rejects.toBe(boom);
  });
});

describe('followResolved: the open editor follows a finished upload (SEC-1.2)', () => {
  const text = (sha) => `a ![i](nr-upload:${sha}) b ![j](nr-upload:${SHA_B})`;
  const link = `/n/nb/resources/${SHA_A}`;

  test('a textarea gets the link and its caret and selection keep their place in the text', async () => {
    const ta = document.createElement('textarea');
    ta.value = text(SHA_A);
    ta.selectionStart = ta.value.indexOf(' b ');
    ta.selectionEnd = ta.value.length;
    expect(await followResolved({ mode: 'textarea', textarea: ta, slug: 'nb', sha: SHA_A })).toBe(true);
    expect(ta.value).toBe(`a ![i](${link}) b ![j](nr-upload:${SHA_B})`);
    expect(ta.selectionStart).toBe(ta.value.indexOf(' b '));
    expect(ta.selectionEnd).toBe(ta.value.length);
  });

  test('a textarea without that token is untouched', async () => {
    const ta = document.createElement('textarea');
    ta.value = 'plain';
    expect(await followResolved({ mode: 'textarea', textarea: ta, slug: 'nb', sha: SHA_A })).toBe(false);
    expect(ta.value).toBe('plain');
  });

  test('a Vim buffer holding the token is read and put back with the link', async () => {
    const editor = { getContent: jest.fn(async () => text(SHA_A)), replace: jest.fn(async () => {}) };
    expect(await followResolved({ mode: 'vim', editor, slug: 'nb', sha: SHA_A })).toBe(true);
    expect(editor.replace).toHaveBeenCalledWith(`a ![i](${link}) b ![j](nr-upload:${SHA_B})`);
  });

  test('a Vim buffer without the token is not restarted', async () => {
    const editor = { getContent: jest.fn(async () => 'plain'), replace: jest.fn() };
    expect(await followResolved({ mode: 'vim', editor, slug: 'nb', sha: SHA_A })).toBe(false);
    expect(editor.replace).not.toHaveBeenCalled();
  });

  test('a Vim that cannot be read rejects so the caller can report it, and is not restarted', async () => {
    const editor = { getContent: jest.fn(async () => { throw new Error('unreadable'); }), replace: jest.fn() };
    await expect(followResolved({ mode: 'vim', editor, slug: 'nb', sha: SHA_A })).rejects.toThrow('unreadable');
    expect(editor.replace).not.toHaveBeenCalled();
  });

  test('no editor for the mode: nothing to do', async () => {
    expect(await followResolved({ mode: 'vim', slug: 'nb', sha: SHA_A })).toBe(false);
    expect(await followResolved({ mode: 'textarea', slug: 'nb', sha: SHA_A })).toBe(false);
    expect(await followResolved({ mode: 'other', slug: 'nb', sha: SHA_A })).toBe(false);
  });
});
