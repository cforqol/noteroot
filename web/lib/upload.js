/**
 * Resource upload utilities (stage 5).
 *
 * Pure functions extracted from app.js so they can be unit-tested.
 * Network and DOM concerns stay in app.js; this module only builds
 * URLs and markdown snippets.
 */

/**
 * Maximum single-file upload size the server will accept (mirrors
 * resources.DefaultMaxSize in internal/resources/policy.go). Checking
 * this client-side before a transfer starts lets the UI warn
 * immediately instead of the user waiting through a large upload that
 * the server will reject with 413 anyway (#114).
 */
export const MAX_UPLOAD_SIZE = 50 * 1024 * 1024;

/**
 * Build the upload URL for a notebook and filename.
 */
export function uploadURL(slug, filename) {
  return `/n/${encodeURIComponent(slug)}/resources?filename=${encodeURIComponent(filename)}`;
}

/**
 * Build the serve URL for a stored blob.
 */
export function resourceURL(slug, sha) {
  return `/n/${encodeURIComponent(slug)}/resources/${sha}`;
}

/**
 * Return the markdown embed snippet for an uploaded resource.
 * Images become ![alt](url); everything else becomes [name](url).
 * Brackets, backslashes, and parens in the name are backslash-escaped
 * so a hostile or merely odd filename cannot break out of the embed.
 */
export function markdownFor(slug, res) {
  const url = resourceURL(slug, res.sha);
  const label = String(res.filename).replace(/([\\[\]()])/g, '\\$1');
  if (res.mime && res.mime.startsWith("image/")) {
    return `![${label}](${url})`;
  }
  return `[${label}](${url})`;
}

/**
 * Determine whether a file should be embedded as an image based on
 * its MIME type or file extension.
 */
export function isImage(mime, filename) {
  if (mime && mime.startsWith("image/")) return true;
  if (!filename) return false;
  return /\.(png|jpe?g|gif|webp|svg|avif|bmp|ico)$/i.test(filename);
}

/**
 * Build the thumbnail URL for an image blob.
 * @param {string} slug notebook slug
 * @param {string} sha blob sha
 * @param {number} [w] max width (default 400)
 * @param {number} [h] max height (default 400)
 */
export function thumbURL(slug, sha, w = 400, h = 400) {
  const base = resourceURL(slug, sha);
  return `${base}/thumb?w=${w}&h=${h}`;
}

/**
 * Build the poster URL for a video blob.
 */
export function posterURL(slug, sha) {
  return `${resourceURL(slug, sha)}/poster`;
}

/**
 * Rewrite resource <img> tags in rendered HTML to use thumbnails.
 * Only images whose src points at /n/{slug}/resources/{sha} (without a
 * transform suffix) are rewritten. Images already pointing at /thumb or
 * /poster are left alone.
 *
 * @param {string} html rendered note HTML
 * @param {string} slug notebook slug
 * @param {object} [opts]
 * @param {number} [opts.maxWidth] thumbnail max width
 * @param {number} [opts.maxHeight] thumbnail max height
 */
export function rewriteImageThumbs(html, slug, opts = {}) {
  const { maxWidth = 800, maxHeight = 800 } = opts;
  const escapedSlug = slug.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const re = new RegExp(
    `(<img\\b[^>]*\\bsrc=")(/n/${escapedSlug}/resources/([a-f0-9]{64}))(")`,
    "gi",
  );
  return html.replace(re, (_m, pre, _orig, sha, post) => {
    return `${pre}${thumbURL(slug, sha, maxWidth, maxHeight)}${post}`;
  });
}

/**
 * Given rendered HTML, find video resource links and return their sha
 * list so the caller can fetch poster frames if desired.
 */
export function findVideoResources(html, slug) {
  const escapedSlug = slug.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const re = new RegExp(`/n/${escapedSlug}/resources/([a-f0-9]{64})`, "gi");
  const shas = new Set();
  let m;
  while ((m = re.exec(html)) !== null) {
    shas.add(m[1]);
  }
  return [...shas];
}

/**
 * Rewrite every markdown embed of `oldSha` in this notebook to point at
 * `newSha` instead (#120's vault-wide Replace…), flipping the `![…]`
 * image marker on or off to match `newMime` — the two attachments can
 * be different types (e.g. an image replaced by an audio file), and
 * only the image marker (not sha-for-sha substitution) controls how
 * goldmark renders the embed; audio/video get their player treatment
 * from the actual blob's sniffed MIME at render time regardless of
 * marker, so only the image case needs to match here. The label text
 * is left untouched, escaped brackets/parens and all. Occurrences
 * pointing at a different sha, a different notebook slug, or that
 * aren't inside a markdown link (a bare sha mention) are left alone.
 */
export function rewriteResourceLinks(text, slug, oldSha, newSha, newMime) {
  const escapedSlug = slug.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const re = new RegExp(
    `!?\\[((?:\\\\.|[^\\]\\\\])*)\\]\\((/n/${escapedSlug}/resources/)${oldSha}\\)`,
    "g",
  );
  const bang = newMime && newMime.toLowerCase().startsWith("image/") ? "!" : "";
  return text.replace(re, (_m, label, prefix) => `${bang}[${label}](${prefix}${newSha})`);
}

// --- Recovering the original filename for pasted/dragged images (#111) ---

/**
 * True for the browser-assigned placeholder name ("image" or
 * "image.<ext>", case-insensitive) that Chrome/Firefox give clipboard
 * or drag image data with no accompanying file — as opposed to a real
 * filename.
 */
export function isGenericImageName(name) {
  return /^image(\.[a-z0-9]+)?$/i.test(String(name || "").trim());
}

/**
 * Pull a filename out of the first `<img src="...">` in a paste/drop
 * HTML payload — browsers include this alongside raw pixel data when
 * copying or dragging an `<img>` from a web page, even though the
 * image bytes themselves carry no filename. Returns null when there's
 * no HTML, no `<img>`, or the src has no usable path (data: URIs, no
 * path segment).
 */
export function filenameFromHtmlImage(html) {
  if (!html) return null;
  const m = /<img\b[^>]*\bsrc=["']([^"']+)["']/i.exec(html);
  if (!m) return null;
  const src = m[1];
  if (/^data:/i.test(src)) return null;
  let path;
  try {
    path = new URL(src, "http://x").pathname;
  } catch (_) {
    path = src;
  }
  const last = decodeURIComponent(path.split("/").pop() || "");
  return last || null;
}

/**
 * Resolve the filename an attachment should be uploaded under: when
 * the browser handed over a generic placeholder, prefer the real
 * filename recovered from the paste/drop HTML's `<img src>`, falling
 * back to the placeholder when none is found.
 */
export function resolveAttachmentFilename(name, html) {
  if (!isGenericImageName(name)) return name;
  return filenameFromHtmlImage(html) || name;
}

/**
 * An upload failure that keeps what the sync engine classifies by (#157):
 * the HTTP `status` (absent for a network failure) and the `Retry-After` header.
 */
function httpError(message, status, retryAfter) {
  const e = new Error(message);
  e.status = status;
  if (retryAfter) e.retryAfter = retryAfter;
  return e;
}

// --- Presigned direct-to-S3 flow (stage 7) ---

/** Presign request URL for a notebook. */
export function presignURL(slug) {
  return `/n/${encodeURIComponent(slug)}/resources/presign`;
}

/** Confirm request URL for a notebook. */
export function confirmURL(slug) {
  return `/n/${encodeURIComponent(slug)}/resources/confirm`;
}

/** Presigned read URL endpoint for a blob. */
export function presignReadURL(slug, sha) {
  return `${resourceURL(slug, sha)}/presign-read`;
}

/**
 * Compute the hex sha256 of an ArrayBuffer/TypedArray/File using
 * WebCrypto. Duck-types .arrayBuffer() (File/Blob) and TypedArrays;
 * jsdom's cross-realm ArrayBuffers are passed through as-is.
 * Throws if WebCrypto is unavailable — callers treat that as "no
 * presign support".
 */
export async function sha256Hex(data) {
  let buf;
  if (typeof data?.arrayBuffer === "function") {
    buf = await data.arrayBuffer();
  } else if (ArrayBuffer.isView(data)) {
    buf = data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength);
  } else {
    buf = data; // ArrayBuffer (possibly cross-realm)
  }
  const digest = await crypto.subtle.digest("SHA-256", buf);
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/**
 * Try the presigned upload path for a file.
 *
 * Returns one of:
 *   {mode:"exists",  sha}                    blob already in store
 *   {mode:"s3",      sha, result}            uploaded direct to S3 + confirmed
 *   {mode:"direct"}                          no S3; caller should use normal upload
 *   {mode:"error",   error}                  presign request failed (policy etc.)
 *
 * Throws only on unexpected S3 PUT or confirm failure after a presign
 * was issued (caller may report the error; retrying is safe because the
 * blob is content-addressed).
 *
 * @param {string} slug
 * @param {File} file
 * @param {object} [deps] injectables for tests: {fetchFn, putFn}
 */
export async function presignUpload(slug, file, deps = {}) {
  if (typeof crypto === "undefined" || !crypto.subtle) return { mode: "direct" };

  const fetchFn = deps.fetchFn || ((...a) => fetch(...a));
  const putFn = deps.putFn || ((url, init) => fetch(url, init));

  let sha;
  try {
    sha = await sha256Hex(file);
  } catch (_) {
    return { mode: "direct" };
  }

  const presignRes = await fetchFn(presignURL(slug), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      sha,
      size: file.size,
      filename: file.name,
      mime: file.type || "application/octet-stream",
    }),
  });
  if (!presignRes.ok) {
    let msg = `presign failed (${presignRes.status})`;
    try {
      const j = await presignRes.json();
      if (j.error) msg = j.error;
    } catch (_) { /* non-JSON */ }
    return { mode: "error", error: msg, status: presignRes.status };
  }

  const body = await presignRes.json();

  if (body.exists) return { mode: "exists", sha: body.sha };
  // Carry the sha we already computed along even though S3 isn't
  // configured: the caller forwards it to the direct upload fallback
  // as a checksum so a transfer mangled in flight is caught (#114).
  if (body.direct) return { mode: "direct", sha };

  // Direct-to-S3 PUT with the presigned URL.
  const putRes = await putFn(body.uploadURL, {
    method: "PUT",
    headers: { "Content-Type": file.type || "application/octet-stream" },
    body: file,
  });
  if (!putRes.ok) {
    throw httpError(`S3 upload failed (${putRes.status})`, putRes.status);
  }

  // Confirm the journal entry.
  const confRes = await fetchFn(confirmURL(slug), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ entryID: body.entryID, sha: body.sha }),
  });
  if (!confRes.ok) {
    let msg = `confirm failed (${confRes.status})`;
    try {
      const j = await confRes.json();
      if (j.error) msg = j.error;
    } catch (_) { /* non-JSON */ }
    throw httpError(msg, confRes.status);
  }

  return {
    mode: "s3",
    sha: body.sha,
    result: {
      sha: body.sha,
      filename: file.name,
      mime: file.type || "application/octet-stream",
      created: true,
    },
  };
}

/**
 * Bytes sent per request of a chunked upload (#117). Small enough that
 * a dropped connection costs little and each request stays well inside
 * the server's per-request limits (it accepts up to 16 MiB a chunk).
 */
export const UPLOAD_CHUNK_SIZE = 4 * 1024 * 1024;

/** URL that begins a chunked upload in a notebook. */
export function uploadsURL(slug) {
  return `/n/${encodeURIComponent(slug)}/uploads`;
}

/** URL of one chunked upload: PATCH appends, GET reports, DELETE cancels. */
export function uploadJobURL(slug, id) {
  return `${uploadsURL(slug)}/${encodeURIComponent(id)}`;
}

/** Save-state text for an upload in flight: "Uploading a.mp4… 42%". */
export function uploadProgressText(name, sent, total) {
  const pct = total > 0 ? Math.min(100, Math.floor((sent / total) * 100)) : 0;
  return `Uploading ${name}… ${pct}%`;
}

// Longest pause between two retries of a chunked upload.
const UPLOAD_RETRY_MAX_DELAY = 8000;

/**
 * Where a chunked upload's id is kept between page loads, keyed by
 * notebook and file hash, so picking the same file again continues the
 * upload instead of starting over. Inert without a key (hash unknown)
 * or a store, and never lets a storage failure reach the upload.
 */
function uploadMemory(storage, key) {
  const guard = (fn) => {
    try {
      return fn();
    } catch (_) {
      return null;
    }
  };
  const store = storage === undefined ? guard(() => globalThis.localStorage) : storage;
  const on = !!(store && key);
  return {
    on,
    get: () => (on && guard(() => store.getItem(key))) || "",
    set: (id) => { if (on) guard(() => store.setItem(key, id)); },
    clear: () => { if (on) guard(() => store.removeItem(key)); },
  };
}

/**
 * Upload a file in chunks, surviving a flaky connection (#117).
 *
 * The file goes up as sequential PATCH requests, each fenced by the
 * offset it starts at, and the server commits it to the store on a
 * final "complete" that checks the whole file's sha256. A failed
 * request is never blindly repeated: the server is asked how many
 * bytes it holds and sending carries on from there, so a chunk that
 * landed but whose answer was lost is not sent twice.
 *
 * Network errors and 5xx answers are retried with a growing pause, up
 * to `maxRetries` in a row (any chunk getting through starts the count
 * again); while the app knows it is offline it waits for the
 * connection instead. A refusal (too large, type not allowed, out of
 * quota, checksum mismatch, not signed in) ends the upload at once
 * with the server's message.
 *
 * When `sha` is known the upload id is remembered in localStorage until
 * the file is stored, so an upload cut short by a closed tab or an
 * exhausted retry budget continues when the same file is picked again.
 * Without a sha there is nothing to recognise the file by, and an
 * abandoned upload is cancelled on the server to free its quota.
 *
 * Resolves to the server's resource record: {id, sha, filename, size,
 * mime, created}.
 *
 * @param {string} slug
 * @param {File} file
 * A failure carries `status` (and `retryAfter`, the Retry-After header) when the
 * server answered, so callers can tell a refusal from a lost connection.
 * `signal` (an AbortSignal) ends the upload with an AbortError.
 *
 * @param {object} [opts] {sha, chunkSize, maxRetries, onProgress(sent, total), signal}
 * @param {object} [deps] injectables: {fetchFn, sleep, storage, isOnline, whenOnline}
 */
export async function uploadChunked(slug, file, opts = {}, deps = {}) {
  const { sha = "", maxRetries = 5, onProgress = () => {}, signal } = opts;
  let chunkSize = opts.chunkSize || UPLOAD_CHUNK_SIZE;
  const fetchFn = deps.fetchFn || ((...a) => fetch(...a));
  const sleep = deps.sleep || ((ms) => new Promise((resolve) => setTimeout(resolve, ms)));
  // Passed together or not at all; without them offline is just a failure.
  const { isOnline, whenOnline } = deps;
  const memory = uploadMemory(deps.storage, sha && `noteroot_upload_${slug}_${sha}`);

  // One request, never throwing: a network failure reads as status 0.
  const send = async (url, init) => {
    let res;
    try {
      res = await fetchFn(url, signal ? { ...init, signal } : init);
    } catch (e) {
      return { status: 0, body: { error: e.message } };
    }
    let body;
    try {
      body = await res.json();
    } catch (_) { /* non-JSON body */ }
    return { status: res.status, body: body || {}, retryAfter: res.headers?.get?.("Retry-After") || undefined };
  };

  let id = memory.get();
  let offset = -1; // bytes the server holds; -1 = not known, ask it
  let failures = 0;

  for (;;) {
    if (signal?.aborted) throw new DOMException("upload aborted", "AbortError");
    const asking = id !== "" && offset < 0;
    let r;
    if (!id) {
      r = await send(uploadsURL(slug), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          filename: file.name,
          size: file.size,
          mime: file.type || "application/octet-stream",
        }),
      });
      if (r.status === 201) {
        id = r.body.id;
        offset = r.body.offset;
        chunkSize = Math.min(chunkSize, r.body.maxChunkSize || chunkSize);
        memory.set(id);
        onProgress(offset, file.size);
        continue;
      }
    } else if (asking) {
      r = await send(uploadJobURL(slug, id));
      if (r.status === 200) {
        offset = r.body.offset;
        onProgress(offset, file.size);
        continue;
      }
    } else if (offset < file.size) {
      r = await send(uploadJobURL(slug, id), {
        method: "PATCH",
        headers: { "Content-Type": "application/octet-stream", "X-Noteroot-Offset": String(offset) },
        body: file.slice(offset, offset + chunkSize),
      });
      if (r.status === 200) {
        offset = r.body.offset;
        failures = 0;
        onProgress(offset, file.size);
        continue;
      }
    } else {
      r = await send(`${uploadJobURL(slug, id)}/complete`, {
        method: "POST",
        headers: sha ? { "X-Content-SHA256": sha } : {},
      });
      if (r.status === 200 || r.status === 201) {
        memory.clear();
        return r.body;
      }
      // A checksum mismatch: the server has thrown the bytes away.
      if (r.status === 422) memory.clear();
    }

    const message = r.body.error || `upload failed (${r.status})`;
    const flaky = r.status === 0 || r.status === 408 || r.status === 429
      || (r.status >= 500 && r.status !== 507);
    if (r.status === 409 && Number.isInteger(r.body.offset)) {
      // The server holds a different amount than we assumed; it says how much.
      offset = r.body.offset;
    } else if (r.status === 404 && id) {
      // Expired or cancelled: nothing to resume, start a new upload.
      memory.clear();
      id = "";
      offset = -1;
      // "No" to a remembered id is an answer, not a failure.
      if (asking) continue;
    } else if (!flaky) {
      throw httpError(message, r.status, r.retryAfter);
    } else if (id && offset < file.size) {
      // A chunk may or may not have landed: ask before sending more.
      // (A failed complete is simply asked again; it is retry-safe.)
      offset = -1;
    }

    if (flaky && whenOnline && !isOnline()) {
      await whenOnline();
      continue;
    }
    failures++;
    if (failures > maxRetries) {
      if (id && !memory.on) await send(uploadJobURL(slug, id), { method: "DELETE" });
      // A dead connection is a TypeError, as fetch itself reports one, so callers can tell it from a refusal.
      if (r.status === 0) throw new TypeError(`upload interrupted: ${message}`);
      throw httpError(`upload interrupted: ${message}`, r.status, r.retryAfter);
    }
    if (flaky) await sleep(Math.min(500 * 2 ** (failures - 1), UPLOAD_RETRY_MAX_DELAY));
  }
}

/**
 * Send a queued image to its notebook (#157): `file` holds the bytes whose
 * sha256 is `sha`. The server's own answer for that sha is what counts: it
 * already having the bytes ends the call with nothing sent (a duplicate is not
 * stored twice); a reply for any other sha fails with status 422. A cut chunked
 * upload resumes at the server's offset through `deps.storage` (which keeps
 * the upload id) and gives up after one retry, so the sync engine, not this
 * call, decides when to try again.
 *
 * Resolves to the server's record (`{sha, ...}`); failures carry `status` and
 * `retryAfter` as in {@link uploadChunked}.
 *
 * @param {string} slug
 * @param {File} file
 * @param {object} opts {sha, onProgress(sent, total), signal}
 * @param {object} [deps] injectables: {fetchFn, putFn, sleep, storage}
 */
export async function uploadBlob(slug, file, opts, deps = {}) {
  const { sha, onProgress, signal } = opts;
  const fetchFn = deps.fetchFn || ((...a) => fetch(...a));
  const withSignal = (init) => (signal ? { ...init, signal } : init);
  const send = (url, init) => fetchFn(url, withSignal(init));
  const putFn = deps.putFn || ((url, init) => fetch(url, init));
  const pre = await presignUpload(slug, file, { fetchFn: send, putFn: (url, init) => putFn(url, withSignal(init)) });
  let res;
  if (pre.mode === "exists") {
    res = { sha: pre.sha, filename: file.name, mime: file.type, created: false };
  } else if (pre.mode === "s3") {
    res = pre.result;
  } else if (pre.mode === "error") {
    throw httpError(pre.error, pre.status);
  } else if (file.size > UPLOAD_CHUNK_SIZE) {
    res = await uploadChunked(
      slug, file, { sha, onProgress, maxRetries: 1, signal },
      { fetchFn, sleep: deps.sleep, storage: deps.storage },
    );
  } else {
    const r = await send(uploadURL(slug, file.name), {
      method: "POST",
      headers: { "Content-Type": file.type || "application/octet-stream", "X-Content-SHA256": sha },
      body: file,
    });
    if (!r.ok) {
      let msg = `upload failed (${r.status})`;
      try {
        const j = await r.json();
        if (j.error) msg = j.error;
      } catch (_) { /* non-JSON error body */ }
      throw httpError(msg, r.status, r.headers?.get?.("Retry-After"));
    }
    res = await r.json();
  }
  if (res.sha !== sha) throw httpError("the stored image does not match the queued one (checksum mismatch)", 422);
  return res;
}
