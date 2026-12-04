/**
 * Import/export helpers: file-type checks, file names, import plan
 * summaries, collision-free paths and the browser download trigger.
 */
import { localDate } from './frontmatter.js';
import { baseName, parentDir, joinPath } from './tree.js';

export function isArchive(name) {
  return /\.(tar\.gz|tgz)$/i.test(String(name ?? ''));
}

/** Archives from other apps (#140): zip, tar. (.tar.gz is also tried; see isArchive.) */
export function isForeignArchive(name) {
  return /\.(zip|tar)$/i.test(String(name ?? ''));
}

/**
 * True when a notebook-import dry run recognised at least one note or
 * attachment, i.e. the .tar.gz really is a noteroot export. A .tar.gz
 * from another app yields only errors and is retried as a foreign archive.
 */
export function looksLikeNoterootExport(entries = []) {
  return entries.some((e) => e && e.status !== 'error');
}

export function isMarkdown(name) {
  return /\.(md|markdown)$/i.test(String(name ?? ''));
}

export function isTextFile(name) {
  return /\.txt$/i.test(String(name ?? ''));
}

/** The `accept` list of every import file picker (sidebar and settings). */
export const IMPORT_ACCEPT = '.zip,.tar,.gz,.tgz,.md,.markdown,.txt,'
  + 'application/zip,application/x-zip-compressed,application/x-tar,application/gzip,'
  + 'application/x-gzip,text/markdown,text/plain';

/**
 * Decide how a picked/dropped selection is imported: a zip/tar from
 * another app, a noteroot .tar.gz export, notes (.md/.txt, other files
 * being attachment companions), or unsupported.
 */
export function classifyImport(files) {
  const list = files ? [...files] : [];
  const foreign = list.find((f) => isForeignArchive(f.name));
  if (foreign) return { kind: 'foreign-archive', file: foreign };
  const archive = list.find((f) => isArchive(f.name));
  if (archive) return { kind: 'archive', file: archive };
  if (list.some((f) => isMarkdown(f.name) || isTextFile(f.name))) return { kind: 'markdown', files: list };
  return { kind: 'unsupported', files: list };
}

/** Name, size and type of each file, for diagnostics; never the content. */
export function describeImportFiles(files) {
  return (files ? [...files] : []).map((f) => ({ name: f.name, size: f.size, type: f.type }));
}

/** "notes-2026-10-17.tar.gz" */
export function exportFileName(slug, date = new Date()) {
  return `${slug}-${localDate(date)}.tar.gz`;
}

/**
 * File name for a sidebar multi-selection download. A single item uses
 * its own name (matching the single-note "Download .md" naming); more
 * than one falls back to the notebook slug and date, same shape as
 * exportFileName.
 */
export function selectionFileName(slug, paths, date = new Date()) {
  if (paths.length === 1) {
    return `${baseName(paths[0].replace(/\/$/, '')).replace(/\.md$/, '')}.zip`;
  }
  return `${slug}-selection-${localDate(date)}.zip`;
}

/**
 * Counts per import status: {created, updated, skipped, error, files,
 * total}. Attachments (kind "resource") are counted apart as `files`
 * (new ones) so the note counts stay about notes; their failures still
 * count as errors.
 */
export function summarizeImport(entries = []) {
  const s = { created: 0, updated: 0, skipped: 0, error: 0, files: 0, total: entries.length };
  for (const e of entries) {
    if (e.kind === 'resource') {
      if (e.status === 'created') s.files += 1;
      else if (e.status === 'error') s.error += 1;
    } else if (e.status in s) {
      s[e.status] += 1;
    }
  }
  return s;
}

/**
 * Plan entries (the shape summarizeImport/planNode understand) for the
 * response of POST /n/{slug}/import/archive. A note's attachment and
 * skipped-link counts ride along as its message.
 */
export function archiveEntries(resp = {}) {
  return (resp.notes || []).map((n) => {
    const bits = [];
    if (n.attachments) bits.push(`${n.attachments} attachment${n.attachments === 1 ? '' : 's'}`);
    if (n.skippedRefs?.length) bits.push(`${n.skippedRefs.length} link${n.skippedRefs.length === 1 ? '' : 's'} skipped`);
    return { path: n.path, status: n.status, message: n.message || bits.join(', ') };
  });
}

/** "2 new notes, 3 attachments, 1 link skipped, 1 failed" (dry run: future tense). */
export function describeArchiveImport(summary = {}, { dryRun = false } = {}) {
  const parts = [];
  if (summary.notes) parts.push(plural(summary.notes, 'new note'));
  if (summary.attachments) parts.push(`${plural(summary.attachments, 'attachment')}${dryRun ? ' to add' : ' added'}`);
  if (summary.skippedRefs) parts.push(`${plural(summary.skippedRefs, 'link')} skipped`);
  if (summary.errors) parts.push(`${summary.errors} ${dryRun ? 'cannot be imported' : 'failed'}`);
  return parts.length ? parts.join(', ') : 'Nothing to import in this archive';
}

const plural = (n, one, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

/** "2 new notes, 1 overwritten, 3 unchanged, 1 failed" (dry run: future tense). */
export function describeImport(s, { dryRun = false } = {}) {
  const parts = [];
  if (s.created) parts.push(`${plural(s.created, 'new note')}`);
  if (s.updated) parts.push(`${s.updated} ${dryRun ? 'will be overwritten' : 'overwritten'}`);
  if (s.files) parts.push(`${plural(s.files, 'attachment')}${dryRun ? ' to add' : ' added'}`);
  if (s.skipped) parts.push(`${s.skipped} unchanged`);
  if (s.error) parts.push(`${s.error} ${dryRun ? 'cannot be imported' : 'failed'}`);
  return parts.length ? parts.join(', ') : 'Nothing to import in this archive';
}

/**
 * First free path for a note: path itself, else "name-2.md", "name-3.md"…
 * `taken(path)` reports whether a path is already used.
 */
export function uniquePath(path, taken) {
  if (!taken(path)) return path;
  const dir = parentDir(path);
  const stem = baseName(path).replace(/\.md$/i, '');
  for (let i = 2; ; i += 1) {
    const candidate = joinPath(dir, `${stem}-${i}.md`);
    if (!taken(candidate)) return candidate;
  }
}

/** Save a Blob as a file through a temporary link. */
export function downloadBlob(blob, filename, doc = document) {
  const url = URL.createObjectURL(blob);
  const a = doc.createElement('a');
  a.href = url;
  a.download = filename;
  a.hidden = true;
  doc.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

/**
 * Trigger the browser's native download of a server URL through a
 * temporary link, same as downloadBlob but for a URL rather than a
 * Blob already in memory. Used for finished export jobs: a multi-GB
 * archive streams straight to disk through the browser's own download
 * manager (which resumes over Range on its own) instead of ever living
 * in a JS Blob.
 */
export function downloadUrl(url, filename, doc = document) {
  const a = doc.createElement('a');
  a.href = url;
  a.download = filename;
  a.hidden = true;
  doc.body.append(a);
  a.click();
  a.remove();
}
