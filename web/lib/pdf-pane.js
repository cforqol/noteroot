/**
 * The PDF reader pane (#364): a PDF beside the note, or below it on a phone.
 * This file holds the rules that need no DOM: which links may open in the pane,
 * the layout for a viewport, the divider's limits and what is remembered per browser.
 */

export const PHONE_MAX_WIDTH = 720;
export const MIN_FRACTION = 0.2;
export const MAX_FRACTION = 0.8;
export const DEFAULT_FRACTION = 0.5;
export const STEP = 0.05;

const KEY = 'nr.pdfPane';
const RESOURCE = /^\/n\/([a-z0-9][a-z0-9-]*)\/resources\/([a-f0-9]{64})$/;

/**
 * The same-origin path of a notebook resource, or null. Only the notebook's own
 * attachment URL is accepted, so the pane never frames another site or a page of the app.
 */
export function pdfSrc(href, slug, base = 'http://localhost/') {
  if (typeof href !== 'string' || !slug) return null;
  let url;
  try {
    url = new URL(href, base);
  } catch {
    return null;
  }
  if (url.origin !== new URL(base).origin) return null;
  const m = RESOURCE.exec(url.pathname);
  if (!m || m[1] !== slug) return null;
  return url.pathname;
}

/** Wide screens put the PDF beside the note, phones below it. */
export function layoutFor(width) {
  return width > PHONE_MAX_WIDTH ? 'side' : 'stack';
}

/** The PDF's share of the content area, kept inside the limits; junk falls back to the default. */
export function clampFraction(f) {
  const n = Number(f);
  if (!Number.isFinite(n)) return DEFAULT_FRACTION;
  return Math.min(MAX_FRACTION, Math.max(MIN_FRACTION, n));
}

/** The PDF share when the divider is dragged to `pos` inside an area that starts at `start` and is `size` long. */
export function fractionAt(pos, start, size) {
  if (!(size > 0)) return DEFAULT_FRACTION;
  return clampFraction(1 - (pos - start) / size);
}

/** Grid track sizes (note, PDF) in fr for a PDF share. They are whole percents: fr values adding up to less than 1 would not fill the grid. */
export function tracks(fraction) {
  const f = clampFraction(fraction);
  return { note: Math.round((1 - f) * 1000) / 10, pdf: Math.round(f * 1000) / 10 };
}

function defaultStorage() {
  try {
    return globalThis.localStorage;
  } catch {
    return null;
  }
}

function read(storage) {
  try {
    const v = JSON.parse(storage?.getItem(KEY) || 'null');
    return v && typeof v === 'object' && !Array.isArray(v) ? v : {};
  } catch {
    return {};
  }
}

function write(state, storage) {
  try {
    storage?.setItem(KEY, JSON.stringify(state));
  } catch {
    /* best effort */
  }
}

/** What the browser remembers: the divider position and, per notebook, the path of the open document. */
export function createPdfPrefs(storage = defaultStorage()) {
  return {
    fraction: () => clampFraction(read(storage).fraction),
    setFraction(f) {
      write({ ...read(storage), fraction: clampFraction(f) }, storage);
    },
    /** The remembered document of a notebook, re-checked against the resource rule. */
    opened(slug) {
      const d = read(storage).docs?.[slug];
      const src = pdfSrc(d?.src, slug);
      if (!src) return null;
      return { src, title: '' };
    },
    /** Forget the remembered documents (sign-out); the divider position is no secret. */
    clear() {
      const s = read(storage);
      delete s.docs;
      write(s, storage);
    },
    setOpened(slug, doc) {
      const s = read(storage);
      const docs = { ...(s.docs && typeof s.docs === 'object' ? s.docs : {}) };
      if (doc) docs[slug] = { src: doc.src }; // a file name is note-private text: only the path is kept
      else delete docs[slug];
      write({ ...s, docs }, storage);
    },
  };
}
