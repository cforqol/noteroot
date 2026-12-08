/**
 * Near-duplicate report view (#263): turns the server's groups into DOM.
 * The report only reports; it offers no merge or delete (docs/architecture.md
 * section 7). All text goes in as text, never as markup.
 */

const FINGERPRINT_BITS = 64;

/** The Hamming distance of two 64 bit fingerprints as words a person can read. */
export function similarityLabel(distance) {
  const d = Number(distance);
  if (!Number.isFinite(d) || d < 0 || d > FINGERPRINT_BITS) return '';
  if (d === 0) return 'identical text';
  return `${Math.round((1 - d / FINGERPRINT_BITS) * 100)}% similar`;
}

function el(tag, className, text) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}

/**
 * A status line for the view: {kind: 'loading'}, {kind: 'building',
 * indexed, total} or {kind: 'error', message}.
 */
export function renderStatus(state) {
  if (state.kind === 'error') {
    const p = el('p', 'muted small', `Could not load the report: ${state.message || 'unknown error'}`);
    p.setAttribute('role', 'alert');
    return p;
  }
  const text = state.kind === 'building'
    ? `Indexing notes\u2026 ${state.indexed} of ${state.total}`
    : 'Looking for near-duplicate notes\u2026';
  const p = el('p', 'muted small', text);
  p.setAttribute('role', 'status');
  return p;
}

/**
 * The report: one labelled group per set of near-duplicates, each note a
 * button that calls `onOpen(path)`.
 */
export function renderReport(data, { onOpen }) {
  const root = el('div', 'dup-report');
  root.append(el('p', 'muted small', 'These notes are only reported. Nothing is merged or deleted; open them to compare.'));
  const groups = data?.groups ?? [];
  if (!groups.length) {
    root.append(el('p', 'muted small', 'No near-duplicate notes were found.'));
    return root;
  }
  const list = el('div', 'dup-groups');
  list.setAttribute('role', 'list');
  groups.forEach((g, i) => {
    const notes = g.notes ?? [];
    const box = el('div', 'dup-group');
    box.setAttribute('role', 'group');
    box.setAttribute('aria-label', `Group ${i + 1} of ${groups.length}, ${g.size} notes`);
    for (const n of notes) {
      const b = el('button', 'attach-note-item dup-note');
      b.type = 'button';
      b.append(el('span', 'dup-title', n.title || n.path));
      b.append(el('span', 'muted small dup-path', n.path));
      const sim = similarityLabel(n.distance);
      if (sim) b.append(el('span', 'muted small dup-sim', sim));
      b.addEventListener('click', () => onOpen(n.path));
      box.append(b);
    }
    if (g.size > notes.length) box.append(el('p', 'muted small', `and ${g.size - notes.length} more`));
    list.append(box);
  });
  root.append(list);
  return root;
}
