/**
 * Images added to a note while offline (#157, ADR 0013).
 *
 * An attachment is addressed by the sha256 of its bytes, so the final link
 * `/n/<slug>/resources/<sha>` is known before anything is uploaded. While the
 * file waits on this device the editor holds the same link with a scheme in
 * place of the path: `![name](nr-upload:<sha>)`. When the upload is done the
 * scheme is swapped for the real one; nothing depends on a server answer.
 * A text that still holds such a token is never sent to the server (the sync
 * engine's gate), and only a token made of 64 lowercase hex digits counts.
 *
 * This module has the pure token helpers (used by the store and the engine)
 * and `queueImage`, the guarded path from "a file was dropped" to "its bytes
 * and an upload operation are stored". It never logs names, paths or shas.
 */

import { sha256Hex, resourceURL, markdownFor } from './upload.js';

export const OFFLINE_ATTACH_MAX = 10 * 1024 * 1024;
export const OFFLINE_ATTACH_BUDGET = 50 * 1024 * 1024;
/** Room kept free in the browser's storage on top of the copies a write needs. */
export const STORAGE_MARGIN = 5 * 1024 * 1024;
export const TOKEN_SCHEME = 'nr-upload:';
/** How long the metadata of an uploaded image is kept so a late autosave can still be rewritten. */
export const DONE_KEEP_MS = 7 * 24 * 3600 * 1000;

const SHA = '[a-f0-9]{64}(?![a-f0-9])';
const escapeRe = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

/** Why an image was not queued; `code` is for the caller, `message` is shown. */
export class OfflineAttachError extends Error {
  constructor(code, message) {
    super(message);
    this.name = 'OfflineAttachError';
    this.code = code;
  }
}

const MESSAGES = {
  type: 'Only PNG, JPEG, GIF, WebP and AVIF images can be added while offline.',
  'too-large': `Images added while offline can be at most ${OFFLINE_ATTACH_MAX / 1024 / 1024} MiB each.`,
  budget: `Too many images are waiting to upload (limit ${OFFLINE_ATTACH_BUDGET / 1024 / 1024} MiB). Go online to send them first.`,
  insecure: 'Images can only be added while offline on a secure connection (https).',
  'no-key': 'Images cannot be kept on this device because its offline storage is not encrypted here.',
  space: 'Not enough browser storage for this image.',
  quota: 'Not enough browser storage for this image.',
};
const fail = (code) => new OfflineAttachError(code, MESSAGES[code]);

/** A file name as note text: control characters become spaces, markdown link and markup characters are escaped. */
const safeName = (name) => String(name).replace(/[\x00-\x1f\x7f]+/g, ' ').replace(/([\\[\]()<>`])/g, '\\$1');

/** The placeholder markdown for an image waiting to upload (the label is escaped like an uploaded one's). */
export function placeholderFor(name, sha) {
  return `![${safeName(name)}](${TOKEN_SCHEME}${sha})`;
}

const tokenRe = () => new RegExp(`${TOKEN_SCHEME}(${SHA})`, 'g');

/** The shas of every `nr-upload:` token in the text, each once, in order. */
export function findTokens(text) {
  if (typeof text !== 'string' || !text.includes(TOKEN_SCHEME)) return [];
  return [...new Set([...text.matchAll(tokenRe())].map((m) => m[1]))];
}

export const hasToken = (text, sha) => findTokens(text).includes(sha);

/** Swap the scheme for the final link: every token whose sha is in `shas` (all tokens when omitted). */
export function resolveTokens(text, slug, shas) {
  if (typeof text !== 'string' || !text.includes(TOKEN_SCHEME)) return text;
  const only = shas ? new Set(shas) : null;
  return text.replace(tokenRe(), (m, sha) => (only && !only.has(sha) ? m : resourceURL(slug, sha)));
}

/**
 * The open editor follows a finished upload (#157): the placeholders of `sha` in its live
 * text become the final link, so the next autosave cannot bring the token back. A textarea
 * keeps its caret; a Vim buffer is read and put back whole (the restart of Vim is the only
 * way in, so it happens only when the buffer holds the token). Resolves to whether the live
 * text changed; a Vim that cannot be read or restarted rejects and the caller reports it.
 *
 * @param {{mode:string, textarea?:HTMLTextAreaElement, editor?:{getContent:()=>Promise<string>, replace:(s:string)=>Promise<void>}}} o
 */
export async function followResolved({ mode, textarea, editor, slug, sha }) {
  if (mode === 'textarea' && textarea) {
    if (!textarea.value.includes(sha)) return false;
    const old = textarea.value;
    const at = resolveTokens(old.slice(0, textarea.selectionStart), slug, [sha]).length;
    const end = resolveTokens(old.slice(0, textarea.selectionEnd), slug, [sha]).length;
    textarea.value = resolveTokens(old, slug, [sha]);
    textarea.selectionStart = at;
    textarea.selectionEnd = end;
    return true;
  }
  if (mode === 'vim' && editor) {
    const live = await editor.getContent();
    const next = resolveTokens(live, slug, [sha]);
    if (next === live) return false;
    await editor.replace(next);
    return true;
  }
  return false;
}

/** A discarded upload: its image embed becomes plain text so nothing silently dangles. */
export function discardTokens(text, sha, name) {
  if (typeof text !== 'string' || !text.includes(sha)) return text;
  const note = `[image not uploaded: ${safeName(name)}]`;
  const embed = new RegExp(`!?\\[(?:\\\\.|[^\\]\\\\])*\\]\\(${escapeRe(TOKEN_SCHEME)}${sha}\\)`, 'g');
  return text.replace(embed, () => note).replace(new RegExp(`${escapeRe(TOKEN_SCHEME)}${sha}`, 'g'), () => note);
}

const ascii = (b, from, to) => String.fromCharCode(...b.subarray(from, to));

/** The image type of the bytes by their magic number (the extension and the browser's type are not trusted), or null. SVG is not allowed. */
export function sniffImageType(bytes) {
  const b = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
  if (b.length >= 8 && b[0] === 0x89 && ascii(b, 1, 4) === 'PNG' && b[4] === 0x0d && b[5] === 0x0a && b[6] === 0x1a && b[7] === 0x0a) return 'image/png';
  if (b.length >= 3 && b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return 'image/jpeg';
  if (b.length >= 6 && /^GIF8[79]a$/.test(ascii(b, 0, 6))) return 'image/gif';
  if (b.length >= 12 && ascii(b, 0, 4) === 'RIFF' && ascii(b, 8, 12) === 'WEBP') return 'image/webp';
  if (b.length >= 12 && ascii(b, 4, 8) === 'ftyp' && /^avi[fs]$/.test(ascii(b, 8, 12))) return 'image/avif';
  return null;
}

/**
 * Keep a dropped or pasted image on this device and queue its upload.
 *
 * Every refusal happens before anything is written, and a write that fails
 * leaves nothing behind, so the caller inserts the placeholder only after this
 * resolves. Throws {@link OfflineAttachError} (`code`: type, too-large, budget,
 * insecure, no-key, space, quota) or what `prepareQueue` throws (excluded,
 * locked or unchecked notebook, another account's changes). Resolves to
 * `{sha, name, state, placeholder}`: `state` is 'queued', or 'done' when this
 * very image was uploaded already (then `placeholder` is the final embed).
 *
 * @param {object} o
 * @param {File} o.file
 * @param {string} o.slug
 * @param {string} o.path  the note the image is added to
 * @param {(slug:string, path:string) => Promise<object>} o.prepareQueue  the checks of an offline edit; resolves to the store
 * @param {() => Promise<{quota?:number, usage?:number}>} [o.estimate]  navigator.storage.estimate
 * @param {boolean} [o.canHash]  WebCrypto is available
 */
export async function queueImage({
  file, slug, path, prepareQueue, estimate = async () => ({}), canHash = !!globalThis.crypto?.subtle,
}) {
  if (file.size > OFFLINE_ATTACH_MAX) throw fail('too-large');
  if (!canHash) throw fail('insecure');
  const bytes = await file.arrayBuffer();
  const mime = sniffImageType(new Uint8Array(bytes, 0, Math.min(bytes.byteLength, 32)));
  if (!mime) throw fail('type');
  const store = await prepareQueue(slug, path);
  if (store.protection === 'none') throw fail('no-key');
  const sha = await sha256Hex(bytes);
  const name = file.name || 'image';
  const known = (await store.listBlobs(slug)).find((b) => b.sha === sha);
  if (known?.state === 'done') {
    return { sha, name, state: 'done', placeholder: markdownFor(slug, { sha, filename: name, mime }) };
  }
  if (known) return { sha, name, state: 'queued', placeholder: placeholderFor(name, sha) };
  if ((await store.blobStats()).bytes + bytes.byteLength > OFFLINE_ATTACH_BUDGET) throw fail('budget');
  const { quota, usage } = await estimate().catch(() => ({}));
  if (Number.isFinite(quota) && Number.isFinite(usage) && quota - usage < 2 * bytes.byteLength + STORAGE_MARGIN) throw fail('space');
  try {
    await store.enqueueUpload({ slug, path, sha, name, mime, bytes });
  } catch (e) {
    if (e?.kind === 'quota') throw fail('quota');
    throw e;
  }
  return { sha, name, state: 'queued', placeholder: placeholderFor(name, sha) };
}
