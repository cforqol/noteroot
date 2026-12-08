/**
 * Saved-search collections (#260): the API client and the DOM the sidebar
 * section and the result view are built from.
 */
import { jest } from '@jest/globals';
import {
  listCollections, createCollection, updateCollection, deleteCollection, collectionNotes,
} from '../../lib/notes-api.js';
import {
  validateCollection, renderCollectionList, renderCollectionHits, renderHitButton,
} from '../../lib/collections.js';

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

describe('collections API client', () => {
  test('listCollections GETs the notebook list', async () => {
    const f = mockFetch([{ status: 200, body: { collections: [{ id: 'a', name: 'A', query: 'q' }] } }]);
    const out = await listCollections('my nb', f);
    expect(out).toEqual({ collections: [{ id: 'a', name: 'A', query: 'q' }] });
    expect(f.calls[0].url).toBe('/n/my%20nb/collections');
    expect(f.calls[0].init.method).toBe('GET');
  });

  test('createCollection POSTs JSON', async () => {
    const f = mockFetch([{ status: 201, body: { id: 'a', name: 'N', query: 'q' } }]);
    const out = await createCollection('nb', 'N', 'q', f);
    expect(out.id).toBe('a');
    expect(f.calls[0].url).toBe('/n/nb/collections');
    expect(f.calls[0].init.method).toBe('POST');
    expect(f.calls[0].init.headers['Content-Type']).toBe('application/json');
    expect(JSON.parse(f.calls[0].init.body)).toEqual({ name: 'N', query: 'q' });
  });

  test('updateCollection PATCHes only the given fields', async () => {
    const f = mockFetch([{ status: 200, body: {} }, { status: 200, body: {} }]);
    await updateCollection('nb', 'id/1', { name: 'New' }, f);
    expect(f.calls[0].url).toBe('/n/nb/collections/id%2F1');
    expect(f.calls[0].init.method).toBe('PATCH');
    expect(JSON.parse(f.calls[0].init.body)).toEqual({ name: 'New' });
    await updateCollection('nb', 'x', { query: 'z' }, f);
    expect(JSON.parse(f.calls[1].init.body)).toEqual({ query: 'z' });
  });

  test('deleteCollection DELETEs and accepts an empty answer', async () => {
    const f = mockFetch([{ status: 204, body: undefined }]);
    await expect(deleteCollection('nb', 'x', f)).resolves.toBeUndefined();
    expect(f.calls[0].url).toBe('/n/nb/collections/x');
    expect(f.calls[0].init.method).toBe('DELETE');
  });

  test('collectionNotes GETs the evaluation with a limit', async () => {
    const f = mockFetch([{ status: 200, body: { hits: [] } }]);
    await collectionNotes('nb', 'x', f);
    expect(f.calls[0].url).toBe('/n/nb/collections/x/notes?limit=50');
  });

  test('a conflict surfaces the status and the server message', async () => {
    const f = mockFetch([{ status: 409, body: { error: 'a collection with that name already exists' } }]);
    await expect(createCollection('nb', 'N', 'q', f)).rejects.toMatchObject({
      status: 409, message: 'a collection with that name already exists',
    });
  });
});

describe('validateCollection', () => {
  test('accepts a trimmed name and query', () => {
    expect(validateCollection({ name: ' A ', query: ' q ' })).toBeNull();
  });
  test('rejects empty and over-long values with a reason', () => {
    expect(validateCollection({ name: '  ', query: 'q' })).toMatch(/name/i);
    expect(validateCollection({ name: 'a'.repeat(81), query: 'q' })).toMatch(/80/);
    expect(validateCollection({ name: 'a', query: '' })).toMatch(/query/i);
    expect(validateCollection({ name: 'a', query: 'q'.repeat(501) })).toMatch(/500/);
  });
  test('missing fields count as empty', () => {
    expect(validateCollection({})).toMatch(/name/i);
    expect(validateCollection({ name: 'a' })).toMatch(/query/i);
    expect(validateCollection({ query: 'q' })).toMatch(/name/i);
  });
  test('counts characters, not UTF-16 units', () => {
    expect(validateCollection({ name: '\u{1F600}'.repeat(80), query: 'q' })).toBeNull();
    expect(validateCollection({ name: '\u{1F600}'.repeat(81), query: 'q' })).toMatch(/80/);
  });
  test('rejects control characters in either field', () => {
    expect(validateCollection({ name: 'a\u0007', query: 'q' })).toMatch(/control/i);
    expect(validateCollection({ name: 'a', query: 'q\u0085' })).toMatch(/control/i);
  });
});

describe('renderCollectionList', () => {
  const items = [{ id: 'a', name: 'Reading <b>', query: 'tag:read' }, { id: 'b', name: 'Work', query: 'x' }];
  const handlers = () => ({ onOpen: jest.fn(), onEdit: jest.fn(), onDelete: jest.fn(), onCreate: jest.fn() });

  test('lists each collection by name as text, with edit and delete', () => {
    const list = document.createElement('div');
    const h = handlers();
    renderCollectionList(list, items, h);
    const rows = list.querySelectorAll('[role="listitem"]');
    expect(rows).toHaveLength(2);
    const first = rows[0].querySelector('.collection-item');
    expect(first.textContent).toBe('Reading <b>');
    expect(rows[0].querySelector('b')).toBeNull();
    expect(first.dataset.id).toBe('a');
    first.click();
    expect(h.onOpen).toHaveBeenCalledWith(items[0]);
    rows[1].querySelector('.collection-edit').click();
    expect(h.onEdit).toHaveBeenCalledWith(items[1]);
    rows[1].querySelector('.collection-delete').click();
    expect(h.onDelete).toHaveBeenCalledWith(items[1]);
    expect(rows[1].querySelector('.collection-edit').getAttribute('aria-label')).toBe('Edit collection Work');
    expect(rows[1].querySelector('.collection-delete').getAttribute('aria-label')).toBe('Delete collection Work');
  });

  test('marks the open collection', () => {
    const list = document.createElement('div');
    renderCollectionList(list, items, { ...handlers(), activeId: 'b' });
    const active = list.querySelectorAll('.collection-item[aria-current="true"]');
    expect(active).toHaveLength(1);
    expect(active[0].dataset.id).toBe('b');
  });

  test('no collections shows an empty state with a create action', () => {
    const list = document.createElement('div');
    const h = handlers();
    renderCollectionList(list, [], h);
    expect(list.textContent).toMatch(/No collections yet/);
    list.querySelector('.collection-create-empty').click();
    expect(h.onCreate).toHaveBeenCalled();
    expect(list.querySelector('.collection-item')).toBeNull();
  });
});

describe('result view', () => {
  test('renderHitButton escapes the title and path and keeps only <b> in the snippet', () => {
    const open = jest.fn();
    const b = renderHitButton({ path: 'a/<i>.md', title: '<i>T</i>', snippet: 'x <b>hit</b>' }, open);
    expect(b.querySelector('.hit-title').textContent).toBe('<i>T</i>');
    expect(b.querySelector('.hit-title i')).toBeNull();
    expect(b.querySelector('.hit-snippet b').textContent).toBe('hit');
    b.click();
    expect(open).toHaveBeenCalledWith('a/<i>.md');
  });

  test('renderCollectionHits shows the count, the query and one button per note', () => {
    const open = jest.fn();
    const frag = renderCollectionHits(
      { collection: { id: 'c1', name: 'Quick' }, query: 'quick', hits: [{ path: 'a.md', title: 'A', snippet: '' }, { path: 'b.md', title: '', snippet: '' }] },
      open,
    );
    const root = document.createElement('div');
    root.append(frag);
    expect(root.querySelector('.collection-summary').textContent).toMatch(/2 notes in .Quick./);
    expect(root.querySelector('.collection-query').textContent).toContain('quick');
    expect(root.querySelector('.collection-summary').dataset.id).toBe('c1');
    const hits = root.querySelectorAll('.node.hit');
    expect(hits).toHaveLength(2);
    expect(hits[1].querySelector('.hit-title').textContent).toBe('b.md');
  });

  test('an answer with nothing in it renders an empty, safe view', () => {
    for (const data of [null, undefined, {}]) {
      const root = document.createElement('div');
      root.append(renderCollectionHits(data, () => {}));
      expect(root.querySelector('.collection-summary').textContent).toMatch(/0 notes in/);
      expect(root.querySelector('.collection-summary').dataset.id).toBe('');
      expect(root.querySelector('.collection-query').textContent).toBe('Query: ');
      expect(root.querySelectorAll('.node.hit')).toHaveLength(0);
    }
  });

  test('a hit with no snippet or title still renders', () => {
    const b = renderHitButton({ path: 'x.md' }, () => {});
    expect(b.querySelector('.hit-title').textContent).toBe('x.md');
    expect(b.querySelector('.hit-snippet').innerHTML).toBe('');
  });

  test('a single note reads in the singular', () => {
    const root = document.createElement('div');
    root.append(renderCollectionHits({ collection: { name: 'One' }, query: 'q', hits: [{ path: 'a.md', title: 'A', snippet: '' }] }, () => {}));
    expect(root.querySelector('.collection-summary').textContent).toMatch(/1 note in/);
  });
});
