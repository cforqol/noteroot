/**
 * The sidebar Comments list, the note panel split and the tree filter (#363).
 */
import { jest } from '@jest/globals';
import { mintId } from '../../lib/frontmatter.js';
import { withoutCommentFolders } from '../../lib/comment.js';
import { renderCommentsList, summarizeComments, splitCommentLinks } from '../../lib/comments-view.js';

const ID = mintId({ now: 1700000000000, random: () => new Uint8Array(10).fill(7) });
const ID2 = mintId({ now: 1700000000001, random: () => new Uint8Array(10).fill(9) });

const list = [
  { path: `a/_comments/${ID}.md`, id: ID, title: 'Comment: some quote', linkedFrom: ['a/note.md', 'b.md'], orphan: false },
  { path: `_comments/${ID2}.md`, id: ID2, title: 'Comment: lonely', linkedFrom: [], orphan: true },
  { path: '_comments/x.md', id: 'x', title: '', linkedFrom: [], orphan: true },
];

describe('renderCommentsList', () => {
  let box;
  beforeEach(() => { box = document.createElement('div'); });

  test('one row per comment with its quote, the note it hangs on and a badge for an orphan', () => {
    renderCommentsList(box, list, { onOpen: jest.fn() });
    const rows = [...box.querySelectorAll('.comment-item')];
    expect(rows).toHaveLength(3);
    expect(rows[0].querySelector('.comment-item-link').textContent).toBe('some quote');
    expect(rows[0].querySelector('.comment-item-note').textContent).toBe('a/note.md');
    expect(rows[0].querySelector('.badge-orphan')).toBeNull();
    expect(rows[1].querySelector('.badge-orphan').textContent).toBe('not linked');
    expect(rows[1].querySelector('.comment-item-note')).toBeNull();
    expect(rows[2].querySelector('.comment-item-link').textContent).toBe('x'); // no title: its id
    expect(rows[0].dataset.path).toBe(list[0].path);
  });

  test('clicking the title opens the comment note, clicking the note name opens that note', () => {
    const onOpen = jest.fn();
    renderCommentsList(box, list, { onOpen });
    const e = new MouseEvent('click', { bubbles: true, cancelable: true });
    box.querySelector('.comment-item-link').dispatchEvent(e);
    expect(e.defaultPrevented).toBe(true);
    expect(onOpen).toHaveBeenLastCalledWith(list[0].path);
    box.querySelector('.comment-item-note').dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
    expect(onOpen).toHaveBeenLastCalledWith('a/note.md');
  });

  test('the open note is marked', () => {
    renderCommentsList(box, list, { current: list[1].path, onOpen: jest.fn() });
    expect(box.querySelectorAll('.comment-item.active')).toHaveLength(1);
    expect(box.querySelector('.comment-item.active').dataset.path).toBe(list[1].path);
  });

  test('no comments is a hint, and drawing again replaces the rows', () => {
    renderCommentsList(box, list, { onOpen: jest.fn() });
    renderCommentsList(box, [], { onOpen: jest.fn() });
    expect(box.querySelector('.comment-item')).toBeNull();
    expect(box.textContent).toContain('No comments yet');
  });

  test('text is shown as text, never as markup', () => {
    renderCommentsList(box, [{ path: '_comments/x.md', id: 'x', title: 'Comment: <img src=x onerror=alert(1)>', linkedFrom: ['<b>n</b>.md'], orphan: false }], { onOpen: jest.fn() });
    expect(box.querySelector('img')).toBeNull();
    expect(box.querySelector('b')).toBeNull();
  });
});

test('summarizeComments counts the comments and the orphans', () => {
  expect(summarizeComments(list)).toEqual({ total: 3, orphans: 2 });
  expect(summarizeComments([])).toEqual({ total: 0, orphans: 0 });
});

test('splitCommentLinks separates comment links from the others and keeps order', () => {
  const out = [
    { path: 'a.md', label: 'A' },
    { path: `_comments/${ID}.md`, label: 'q' },
    { target: 'dead' },
    { path: `d/_comments/${ID2}.md`, label: 'r' },
  ];
  const { comments, rest } = splitCommentLinks(out);
  expect(comments.map((l) => l.label)).toEqual(['q', 'r']);
  expect(rest.map((l) => l.path ?? l.target)).toEqual(['a.md', 'dead']);
  expect(splitCommentLinks(undefined)).toEqual({ comments: [], rest: [] });
});

describe('withoutCommentFolders', () => {
  const tree = {
    isDir: true,
    path: '',
    children: [
      { isDir: true, path: '_comments', children: [{ path: `_comments/${ID}.md` }] },
      { isDir: true, path: 'a', children: [
        { path: 'a/n.md' },
        { isDir: true, path: 'a/_comments', children: [{ path: `a/_comments/${ID}.md` }] },
        { isDir: true, path: 'a/b', children: [{ isDir: true, path: 'a/b/_comments', children: [] }] },
      ] },
      { path: '_comments.md' },
      { isDir: true, path: 'my_comments', children: [] },
    ],
  };

  test('drops every _comments folder at any depth and keeps everything else', () => {
    const out = withoutCommentFolders(tree);
    expect(out.children.map((c) => c.path)).toEqual(['a', '_comments.md', 'my_comments']);
    expect(out.children[0].children.map((c) => c.path)).toEqual(['a/n.md', 'a/b']);
    expect(out.children[0].children[1].children).toEqual([]);
  });

  test('does not change its input and tolerates a node without children', () => {
    withoutCommentFolders(tree);
    expect(tree.children).toHaveLength(4);
    expect(withoutCommentFolders({ path: 'x.md' })).toEqual({ path: 'x.md' });
  });
});
