/**
 * Near-duplicate report: API polling and the view it renders (#263).
 */
import { jest } from '@jest/globals';
import { listDuplicates } from '../../lib/notes-api.js';
import { similarityLabel, renderReport, renderStatus } from '../../lib/duplicates.js';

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

describe('listDuplicates', () => {
  test('GETs the report for the notebook', async () => {
    const f = mockFetch([{ status: 200, body: { distance: 10, groups: [] } }]);
    expect(await listDuplicates('my nb', f)).toEqual({ distance: 10, groups: [] });
    expect(f.calls[0].url).toBe('/n/my%20nb/duplicates');
    expect(f.calls[0].init.method).toBe('GET');
  });

  test('polls a 202 build answer and reports the progress', async () => {
    const f = mockFetch([
      { status: 202, body: { building: true, indexed: 5, total: 50 } },
      { status: 200, body: { distance: 10, groups: [{ size: 2, notes: [] }] } },
    ]);
    const seen = [];
    const out = await listDuplicates('nb', f, { onProgress: (p) => seen.push(p.indexed), sleep: async () => {} });
    expect(out.groups).toHaveLength(1);
    expect(seen).toEqual([5]);
  });

  test('stops polling when the caller no longer wants the answer', async () => {
    const f = mockFetch([{ status: 202, body: { building: true, indexed: 1, total: 9 } }]);
    const out = await listDuplicates('nb', f, { sleep: async () => {}, cancelled: () => true });
    expect(out).toBeNull();
    expect(f.calls).toHaveLength(1);
  });

  test('surfaces a failure', async () => {
    const f = mockFetch([{ status: 500, body: { error: 'index update failed' } }]);
    await expect(listDuplicates('nb', f)).rejects.toThrow('index update failed');
  });
});

describe('similarityLabel', () => {
  test('turns the Hamming distance of 64 bits into a percentage', () => {
    expect(similarityLabel(0)).toBe('identical text');
    expect(similarityLabel(4)).toBe('94% similar');
    expect(similarityLabel(10)).toBe('84% similar');
    expect(similarityLabel(64)).toBe('0% similar');
  });

  test('junk is not shown as a number', () => {
    expect(similarityLabel(undefined)).toBe('');
    expect(similarityLabel(-1)).toBe('');
    expect(similarityLabel('x')).toBe('');
  });
});

const data = {
  distance: 10,
  groups: [
    {
      size: 3,
      notes: [
        { path: 'a.md', title: 'Alpha', distance: 0 },
        { path: 'dir/b.md', title: 'Beta', distance: 4 },
      ],
    },
    { size: 2, notes: [{ path: 'x.md', title: '', distance: 0 }, { path: 'y.md', title: 'Why', distance: 9 }] },
  ],
};

describe('renderReport', () => {
  test('lists every group with its notes, paths and similarity', () => {
    const el = renderReport(data, { onOpen: () => {} });
    const groups = el.querySelectorAll('[role="group"]');
    expect(groups).toHaveLength(2);
    expect(groups[0].getAttribute('aria-label')).toBe('Group 1 of 2, 3 notes');
    const items = groups[0].querySelectorAll('button');
    expect(items).toHaveLength(2);
    expect(items[0].textContent).toContain('Alpha');
    expect(items[0].textContent).toContain('a.md');
    expect(items[1].textContent).toContain('94% similar');
    // A note without a title falls back to its path.
    expect(groups[1].querySelectorAll('button')[0].textContent).toContain('x.md');
  });

  test('says when a group is longer than the notes shown', () => {
    const el = renderReport(data, { onOpen: () => {} });
    expect(el.querySelector('[role="group"]').textContent).toContain('and 1 more');
  });

  test('opening a note hands its path to the caller', () => {
    const onOpen = jest.fn();
    const el = renderReport(data, { onOpen });
    el.querySelectorAll('[role="group"]')[0].querySelectorAll('button')[1].click();
    expect(onOpen).toHaveBeenCalledWith('dir/b.md');
  });

  test('states that notes are only reported, with no merge or delete action', () => {
    const el = renderReport(data, { onOpen: () => {} });
    expect(el.textContent).toMatch(/only reported/i);
    expect(el.textContent).toMatch(/nothing is merged or deleted/i);
    for (const b of el.querySelectorAll('button')) {
      expect(b.textContent).not.toMatch(/merge|delete|remove/i);
    }
  });

  test('an empty report explains itself', () => {
    const el = renderReport({ distance: 10, groups: [] }, { onOpen: () => {} });
    expect(el.textContent).toMatch(/No near-duplicate notes/);
    expect(el.querySelectorAll('button')).toHaveLength(0);
  });

  test('note text is inserted as text, never as markup', () => {
    const el = renderReport({
      groups: [{ size: 2, notes: [{ path: 'a.md', title: '<img src=x onerror=alert(1)>', distance: 0 }, { path: 'b.md', title: 'B', distance: 1 }] }],
    }, { onOpen: () => {} });
    expect(el.querySelector('img')).toBeNull();
    expect(el.textContent).toContain('<img src=x');
  });
});

describe('renderStatus', () => {
  test('loading and progress are announced politely', () => {
    const el = renderStatus({ kind: 'loading' });
    expect(el.getAttribute('role')).toBe('status');
    expect(el.textContent).toMatch(/Looking for near-duplicate notes/);
    expect(renderStatus({ kind: 'building', indexed: 3, total: 9 }).textContent).toMatch(/Indexing notes.+3 of 9/);
  });

  test('an error is an alert and carries no server detail beyond its message', () => {
    const el = renderStatus({ kind: 'error', message: 'index update failed' });
    expect(el.getAttribute('role')).toBe('alert');
    expect(el.textContent).toContain('index update failed');
  });
});
