/**
 * Search over the cached note copies without the server (#156).
 */
import { jest } from '@jest/globals';
import { IDBFactory } from 'fake-indexeddb';
import { openOfflineStore } from '../../lib/offline-store.js';
import { resetExclusions } from '../../lib/offline-policy.js';
import { configureOfflineWrites } from '../../lib/offline-writes.js';
import {
  LOCAL_SEARCH_LABEL, queryTerms, snippetAround, searchNotes, searchLocal, renderLocalHit, renderLocalResults,
} from '../../lib/local-search.js';

const note = (path, content) => ({ path, content });

describe('queryTerms', () => {
  test('splits on whitespace, lower-cases and drops empties', () => {
    expect(queryTerms('  Foo   BAR ')).toEqual(['foo', 'bar']);
    expect(queryTerms('')).toEqual([]);
    expect(queryTerms(undefined)).toEqual([]);
  });
});

describe('snippetAround', () => {
  test('cuts around the first match and marks what was cut', () => {
    const text = `${'a '.repeat(60)}needle${' b'.repeat(60)}`;
    const s = snippetAround(text, 'needle');
    expect(s.match).toBe('needle');
    expect(s.before.startsWith('…')).toBe(true);
    expect(s.after.endsWith('…')).toBe(true);
  });

  test('a match at the start and end of a short text has no ellipsis; newlines become spaces', () => {
    expect(snippetAround('Hello\nworld', 'hello')).toEqual({ before: '', match: 'Hello', after: ' world' });
    expect(snippetAround('x needle', 'needle')).toEqual({ before: 'x ', match: 'needle', after: '' });
  });

  test('a text without the term gives its start and no match', () => {
    expect(snippetAround('plain text', 'zzz')).toEqual({ before: '', match: '', after: 'plain text' });
  });
});

describe('searchNotes', () => {
  const notes = [
    note('b.md', '---\ntitle: Garden plan\n---\n\nplant tomatoes'),
    note('a.md', '# Tomato soup\n\nrecipe with garden herbs'),
    note('dir/c.md', 'nothing relevant'),
    note('Cooking/tomatoes.md', 'text only'),
  ];

  test('a blank query matches nothing', () => {
    expect(searchNotes(notes, '  ')).toEqual([]);
  });

  test('every word must occur in title, path or text, case-insensitively', () => {
    expect(searchNotes(notes, 'GARDEN tomato').map((h) => h.path)).toEqual(['a.md', 'b.md']);
    expect(searchNotes(notes, 'tomato zebra')).toEqual([]);
  });

  test('title matches come first, then by path; the title comes from frontmatter or the heading', () => {
    const hits = searchNotes(notes, 'garden');
    expect(hits.map((h) => [h.path, h.title])).toEqual([['b.md', 'Garden plan'], ['a.md', 'Tomato soup']]);
  });

  test('a path-only match still has a snippet (the start of the text) and the limit applies', () => {
    const hits = searchNotes(notes, 'cooking');
    expect(hits).toHaveLength(1);
    expect(hits[0].snippet.match).toBe('');
    expect(searchNotes(notes, 'o', { limit: 2 })).toHaveLength(2);
  });

  test('the snippet is taken around the first word found in the text', () => {
    const [hit] = searchNotes([note('t.md', '# Alpha\n\nbeta gamma')], 'gamma alpha');
    expect(hit.snippet.match).toBe('gamma');
  });
});

describe('searchLocal', () => {
  let store;
  beforeEach(async () => {
    resetExclusions();
    store = await openOfflineStore({ indexedDB: new IDBFactory(), storage: null, log: { debug() {}, warn() {} } });
    configureOfflineWrites({ getStore: async () => store, storage: null, fetchEncryptionStatus: async () => ({ enabled: false }), log: { debug() {}, warn() {} } });
  });
  afterEach(() => {
    configureOfflineWrites(null);
    store.close();
  });

  test('searches the copies kept for a notebook, and only that notebook', async () => {
    await store.putNote('nb', 'a.md', { content: '# Alpha\n\nfind me' });
    await store.putNote('other', 'b.md', { content: 'find me too' });
    expect((await searchLocal('nb', 'find')).map((h) => h.path)).toEqual(['a.md']);
    expect(await searchLocal('nb', 'absent')).toEqual([]);
  });
});

describe('rendering', () => {
  beforeEach(() => { document.body.replaceChildren(); });

  test('a hit is a button with title, snippet and path, all as text', () => {
    const onOpen = jest.fn();
    const b = renderLocalHit({ path: 'x.md', title: '<img src=x onerror=alert(1)>', snippet: { before: 'a <b>', match: '<i>m</i>', after: ' z' } }, onOpen);
    document.body.append(b);
    expect(b.querySelector('img')).toBeNull();
    expect(b.querySelector('i')).toBeNull();
    expect(b.querySelector('.hit-title').textContent).toBe('<img src=x onerror=alert(1)>');
    expect(b.querySelector('.hit-snippet b').textContent).toBe('<i>m</i>');
    expect(b.querySelector('.hit-snippet').textContent).toBe('a <b><i>m</i> z');
    b.click();
    expect(onOpen).toHaveBeenCalledWith('x.md');
  });

  test('a hit without a match has no bold part', () => {
    const b = renderLocalHit({ path: 'x.md', title: 't', snippet: { before: '', match: '', after: 'start' } }, () => {});
    expect(b.querySelector('b')).toBeNull();
  });

  test('results carry the offline label and a count; no hits says so; null clears', () => {
    const box = document.createElement('div');
    const hit = { path: 'x.md', title: 't', snippet: { before: '', match: 'q', after: '' } };
    renderLocalResults(box, [hit], 'q', () => {});
    expect(box.querySelector('.local-search-label').textContent).toBe(LOCAL_SEARCH_LABEL);
    expect(box.textContent).toContain('1 result for “q”.');
    renderLocalResults(box, [hit, hit], '<q>', () => {});
    expect(box.textContent).toContain('2 results for “<q>”.');
    renderLocalResults(box, [], 'zz', () => {});
    expect(box.textContent).toContain('No matches for “zz”.');
    expect(box.querySelector('.local-search-label')).not.toBeNull();
    renderLocalResults(box, null, '', () => {});
    expect(box.childNodes).toHaveLength(0);
  });
});
