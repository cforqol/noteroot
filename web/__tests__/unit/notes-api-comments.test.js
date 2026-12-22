/**
 * The comments list call (#363).
 */
import { jest } from '@jest/globals';
import { listComments } from '../../lib/notes-api.js';

function mockFetch(responses) {
  const calls = [];
  const f = jest.fn(async (url, init) => {
    calls.push({ url, init });
    const next = responses.shift();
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

test('listComments GETs the notebook comments and returns the list', async () => {
  const list = [{ path: '_comments/A.md', id: 'A', title: 'Comment: x', linkedFrom: [], orphan: true }];
  const f = mockFetch([{ status: 200, body: { comments: list } }]);
  expect(await listComments('my nb', f)).toEqual(list);
  expect(f.calls[0].url).toBe('/n/my%20nb/comments');
});

test('a missing list is empty, and a build answer is polled until the list arrives', async () => {
  const f = mockFetch([
    { status: 202, body: { building: true } },
    { status: 200, body: {} },
  ]);
  const sleep = jest.fn(async () => {});
  expect(await listComments('nb', f, { sleep })).toEqual([]);
  expect(sleep).toHaveBeenCalledTimes(1);
  expect(f.calls).toHaveLength(2);
});
