// Review queue helpers: notes the assistant saved carry the `ai-unreviewed`
// tag until a person marks them reviewed. Pure text edits plus one guarded save.
import { splitFrontmatter, localDate } from './frontmatter.js';
import { safeNotePath } from './ai-chat.js';

export const UNREVIEWED = 'ai-unreviewed';
export const CONFLICT_MESSAGE = 'This note changed since you opened it. Reload the queue and try again.';

const unquote = (s) => {
  const t = s.trim();
  const q = t[0];
  return (q === '"' || q === "'") && t.length >= 2 && t.endsWith(q) ? t.slice(1, -1) : t;
};
const isTag = (s) => unquote(s) === UNREVIEWED;

// Splits an inline list body on commas outside quotes.
function splitInline(inner) {
  const out = [];
  let cur = '';
  let quote = '';
  for (const ch of inner) {
    if (quote) {
      cur += ch;
      if (ch === quote) quote = '';
    } else if (ch === '"' || ch === "'") {
      quote = ch;
      cur += ch;
    } else if (ch === ',') {
      out.push(cur);
      cur = '';
    } else {
      cur += ch;
    }
  }
  out.push(cur);
  return out.map((s) => s.trim()).filter((s) => s !== '');
}

// The block lines without the tag, or null when no `tags` entry holds it.
function dropTag(lines) {
  const i = lines.findIndex((l) => /^tags[ \t]*:/.test(l));
  if (i < 0) return null;
  const cr = lines[i].endsWith('\r') ? '\r' : '';
  const rest = lines[i].replace(/\r$/, '').replace(/^tags[ \t]*:/, '').trim();
  const out = lines.slice();
  if (rest.startsWith('[')) {
    const m = /^\[(.*)\]\s*(#.*)?$/.exec(rest);
    if (!m) return null;
    const items = splitInline(m[1]);
    if (!items.some(isTag)) return null;
    out[i] = `tags: [${items.filter((s) => !isTag(s)).join(', ')}]${cr}`;
    return out;
  }
  if (rest !== '' && !rest.startsWith('#')) {
    if (!isTag(rest)) return null;
    out[i] = `tags: []${cr}`;
    return out;
  }
  const idx = [];
  const items = [];
  for (let j = i + 1; j < lines.length; j += 1) {
    const m = /^[ \t]*-[ \t]+(.*)$/.exec(lines[j].replace(/\r$/, ''));
    if (!m) break;
    idx.push(j);
    items.push(m[1]);
  }
  const hit = idx.filter((_, k) => isTag(items[k]));
  if (!hit.length) return null;
  if (hit.length === idx.length) {
    out.splice(i, idx.length + 1, `tags: []${cr}`);
  } else {
    for (const h of hit.reverse()) out.splice(h, 1);
  }
  return out;
}

/**
 * The note text with `ai-unreviewed` taken out of its frontmatter tags and
 * `reviewed: <local date>` set; null when there is no frontmatter or the tag
 * is not there (already reviewed).
 */
export function markReviewedText(src, now = new Date()) {
  const sp = splitFrontmatter(src);
  if (!sp.ok) return null;
  const lines = sp.block.split('\n');
  lines.pop();
  const next = dropTag(lines);
  if (!next) return null;
  const cr = sp.eol === '\r\n' ? '\r' : '';
  const line = `reviewed: ${localDate(now)}${cr}`;
  // Promotion into the index (design 6.1): the source marker goes with the tag.
  const s = next.findIndex((l) => /^source[ \t]*:[ \t]*(["']?)ai\1[ \t]*(#.*)?$/i.test(l.replace(/\r$/, '')));
  // A continuation line makes the value something else ("ai more"): leave it,
  // the note then stays unindexed (fails closed).
  if (s >= 0 && !/^[ \t]+\S/.test(next[s + 1] ?? '')) next.splice(s, 1);
  const r = next.findIndex((l) => /^reviewed[ \t]*:/.test(l));
  if (r >= 0) {
    // an old value may continue on indented lines: drop them with it
    let end = r + 1;
    while (end < next.length && /^[ \t]+\S/.test(next[end])) end += 1;
    next.splice(r, end - r, line);
  } else {
    let k = next.length;
    while (k > 0 && next[k - 1].trim() === '') k -= 1;
    next.splice(k, 0, line);
  }
  return `${sp.head}${next.join('\n')}\n${sp.close}${sp.body}`;
}

/**
 * Mark one queued note reviewed with a base-sha-guarded save.
 * @param {{getSource: Function, saveNote: Function}} api
 * @returns {Promise<{ok:true}|{ok:false, conflict?:true, error:string}>}
 */
export async function markReviewed(slug, path, api, now = new Date()) {
  if (!safeNotePath(path)) return { ok: false, error: 'That note path is not allowed.' };
  try {
    // An unsynced local edit would be settled away by the save below.
    if (api.mayHaveLocalDraft?.(slug, path)) {
      return { ok: false, error: 'This note has unsynced changes on this device. Open it and let it sync first.' };
    }
    const { text, sha } = await api.getSource(slug, path);
    const next = markReviewedText(text, now);
    if (next === null) return { ok: false, error: 'This note is already reviewed or has no tags to update.' };
    if (!sha) return { ok: false, error: 'The note version is unknown. Reload the queue and try again.' };
    await api.saveNote(slug, path, next, { baseSha: sha, queueOffline: false });
    return { ok: true };
  } catch (e) {
    if (e?.status === 412) return { ok: false, conflict: true, error: CONFLICT_MESSAGE };
    return { ok: false, error: typeof e?.message === 'string' && e.message ? e.message : 'Could not mark the note reviewed.' };
  }
}
