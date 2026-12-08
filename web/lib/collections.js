/**
 * Saved-search collections (#260): the sidebar list, the form check and
 * the result view. A collection is a named query the server evaluates with
 * the ordinary search (docs/api.md, Collections). All text goes in as text;
 * only the server-sanitized snippet carries markup (<b> highlights).
 */

export const MAX_NAME = 80;
export const MAX_QUERY = 500;

function el(tag, className, text) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}

const runes = (s) => [...s].length;

/** The reason a name and query are not acceptable, or null. Mirrors the server. */
export function validateCollection({ name, query }) {
  const n = String(name ?? '').trim();
  const q = String(query ?? '').trim();
  if (!n) return 'Give the collection a name.';
  if (runes(n) > MAX_NAME) return `The name can be at most ${MAX_NAME} characters.`;
  if (!q) return 'Enter the search query the collection should run.';
  if (runes(q) > MAX_QUERY) return `The query can be at most ${MAX_QUERY} characters.`;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(n + q)) return 'Names and queries cannot contain control characters.';
  return null;
}

/**
 * Fill `listEl` with one row per collection: a button that opens it, and
 * edit and delete buttons. With none, an empty state with a create action.
 * `activeId` marks the open collection.
 */
export function renderCollectionList(listEl, items, { onOpen, onEdit, onDelete, onCreate, activeId = null }) {
  listEl.replaceChildren();
  if (!items.length) {
    listEl.append(el('p', 'muted small', 'No collections yet. A collection keeps a search you run often.'));
    const b = el('button', 'btn small ghost collection-create-empty', 'Create a collection');
    b.type = 'button';
    b.addEventListener('click', () => onCreate());
    listEl.append(b);
    return;
  }
  for (const c of items) {
    const row = el('div', 'collection-row');
    row.setAttribute('role', 'listitem');
    const open = el('button', 'collection-item', c.name);
    open.type = 'button';
    open.dataset.id = c.id;
    open.title = c.query;
    if (c.id === activeId) open.setAttribute('aria-current', 'true');
    open.addEventListener('click', () => onOpen(c));
    const edit = el('button', 'btn small icon-btn ghost collection-edit', '\u270e');
    edit.type = 'button';
    edit.setAttribute('aria-label', `Edit collection ${c.name}`);
    edit.title = 'Rename or change the query';
    edit.addEventListener('click', () => onEdit(c));
    const del = el('button', 'btn small icon-btn ghost-danger collection-delete', '\u{1F5D1}');
    del.type = 'button';
    del.setAttribute('aria-label', `Delete collection ${c.name}`);
    del.title = 'Delete this collection (the notes stay)';
    del.addEventListener('click', () => onDelete(c));
    row.append(open, edit, del);
    listEl.append(row);
  }
}

/** One result: title, snippet (server-sanitized), path. Shared with search. */
export function renderHitButton(hit, onOpen) {
  const b = el('button', 'node hit');
  const title = el('div', 'hit-title', hit.title || hit.path);
  const snippet = el('div', 'hit-snippet');
  snippet.innerHTML = hit.snippet || ''; // server-sanitized; only <b> survives
  const path = el('div', 'muted', hit.path);
  b.append(title, snippet, path);
  b.addEventListener('click', () => onOpen(hit.path));
  return b;
}

/** The result view of one collection: a summary, its query, then the notes. */
export function renderCollectionHits(data, onOpen) {
  const hits = data?.hits ?? [];
  const frag = document.createDocumentFragment();
  const summary = el('p', 'muted collection-summary',
    `${hits.length} note${hits.length === 1 ? '' : 's'} in \u201c${data?.collection?.name ?? ''}\u201d`);
  summary.dataset.id = data?.collection?.id ?? '';
  const query = el('p', 'muted small collection-query', `Query: ${data?.query ?? ''}`);
  frag.append(summary, query);
  for (const h of hits) frag.append(renderHitButton(h, onOpen));
  return frag;
}
