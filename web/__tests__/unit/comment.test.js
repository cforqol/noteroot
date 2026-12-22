/**
 * Comments on selected text: the selection to [[id|text]] mapping (#363).
 */
import { alignBlock, blockOf } from '../../lib/highlight.js';
import { mintId, isValidId, splitFrontmatter } from '../../lib/frontmatter.js';
import {
  QUOTE_MAX,
  commentPathFor,
  isCommentPath,
  commentIdOf,
  newCommentText,
  planComment,
  planUnlink,
} from '../../lib/comment.js';

const ID = mintId({ now: 1700000000000, random: () => new Uint8Array(10).fill(7) });
const ID2 = mintId({ now: 1700000000001, random: () => new Uint8Array(10).fill(9) });
/** A frontmatter value as the server's yaml reads it: plain text, or a JSON string. */
function readFrontmatter(src) {
  const out = {};
  for (const line of splitFrontmatter(src).block.split('\n')) {
    const i = line.indexOf(': ');
    if (i < 0) continue;
    const v = line.slice(i + 2);
    out[line.slice(0, i)] = v.startsWith('"') ? JSON.parse(v) : v;
  }
  return out;
}

const FM = '---\nid: 1\ntitle: T\n---\n';

/** Select `sel` in a block whose rendered text is `rendered`. */
function select(text, sl, rendered, sel, skip, id = ID, from = 0) {
  const at = rendered.indexOf(sel, from);
  return planComment(text, sl, rendered, at, at + sel.length, id, skip);
}

describe('commentPathFor', () => {
  test('puts the comment in a _comments folder next to the note', () => {
    expect(commentPathFor('a/b/note.md', ID)).toBe(`a/b/_comments/${ID}.md`);
    expect(commentPathFor('note.md', ID)).toBe(`_comments/${ID}.md`);
  });

  test('refuses a bad id or an empty path', () => {
    expect(commentPathFor('a/note.md', 'nope')).toBeNull();
    expect(commentPathFor('', ID)).toBeNull();
    expect(commentPathFor(undefined, ID)).toBeNull();
  });
});

describe('isCommentPath and commentIdOf', () => {
  test('recognise a comment note path', () => {
    expect(isCommentPath(`_comments/${ID}.md`)).toBe(true);
    expect(isCommentPath(`x/y/_comments/${ID}.md`)).toBe(true);
    expect(commentIdOf(`x/_comments/${ID}.md`)).toBe(ID);
  });

  test('anything else is not one', () => {
    expect(isCommentPath(`x/_comments/sub/${ID}.md`)).toBe(false);
    expect(isCommentPath(`x/_comments/${ID}.txt`)).toBe(false);
    expect(isCommentPath('x/_comments/abc.md')).toBe(false);
    expect(isCommentPath(`x_comments/${ID}.md`)).toBe(false);
    expect(isCommentPath(null)).toBe(false);
    expect(commentIdOf('x/note.md')).toBeNull();
  });
});

describe('newCommentText', () => {
  const now = '2026-01-02T03:04:05';

  test('has the id, a title from the quote, type comment, the quote and the dates', () => {
    const t = newCommentText({ id: ID, quote: 'the quick brown fox', body: 'nice one', now });
    const fm = readFrontmatter(t);
    expect(fm.id).toBe(ID);
    expect(fm.title).toBe('Comment: the quick brown fox');
    expect(fm.type).toBe('comment');
    expect(fm.quote).toBe('the quick brown fox');
    expect(fm.created).toBe(now);
    expect(fm.updated).toBe(now);
    expect(splitFrontmatter(t).body).toBe('\nnice one\n');
  });

  test('the title takes 40 characters, the quote is capped and collapsed', () => {
    const long = `${'word '.repeat(80)}`;
    const t = newCommentText({ id: ID, quote: long, body: '', now });
    const fm = readFrontmatter(t);
    expect(fm.title).toBe(`Comment: ${'word '.repeat(8).trim()}`);
    expect(fm.quote.length).toBeLessThanOrEqual(QUOTE_MAX);
    expect(fm.quote.startsWith('word word')).toBe(true);
    expect(newCommentText({ id: ID, quote: 'a\n\n b\tc', now }).includes('quote: a b c')).toBe(true);
  });

  test('quotes and colons are escaped through yaml', () => {
    const t = newCommentText({ id: ID, quote: 'say "hi": #1', body: 'x', now });
    const fm = readFrontmatter(t);
    expect(fm.quote).toBe('say "hi": #1');
    expect(fm.title).toBe('Comment: say "hi": #1');
    expect(fm.id).toBe(ID);
  });

  test('does not cut a surrogate pair in half', () => {
    const q = `${'a'.repeat(QUOTE_MAX - 1)}😀tail`;
    const fm = readFrontmatter(newCommentText({ id: ID, quote: q, now }));
    expect(fm.quote).toBe(`${'a'.repeat(QUOTE_MAX - 1)}😀`);
  });

  test('a missing quote gives an empty one', () => {
    expect(readFrontmatter(newCommentText({ id: ID, now })).title).toBe('Comment:');
  });

  test('an empty body gives a header only; the date defaults to now', () => {
    const t = newCommentText({ id: ID, quote: 'q' });
    expect(splitFrontmatter(t).body).toBe('');
    expect(readFrontmatter(t).created).toMatch(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d$/);
  });

  test('a body that lacks the final newline gets one; a bad id is refused', () => {
    expect(newCommentText({ id: ID, quote: 'q', body: 'a\nb\n', now }).endsWith('\na\nb\n')).toBe(true);
    expect(newCommentText({ id: 'bad', quote: 'q', now })).toBeNull();
  });
});

describe('planComment', () => {
  test('wraps a plain selection in [[id|text]]', () => {
    const text = `${FM}\nthe quick brown fox\n`;
    const r = select(text, '1-1', 'the quick brown fox', 'quick brown');
    expect(r).toEqual({ ok: true, text: `${FM}\nthe [[${ID}|quick brown]] fox\n`, id: ID, quote: 'quick brown' });
  });

  test('works for a heading, a list item and a quote line', () => {
    const t1 = '## Title here\n';
    expect(select(t1, '0-0', 'Title here', 'here').text).toBe(`## Title [[${ID}|here]]\n`);
    const t2 = '- item one\n- item two\n';
    expect(select(t2, '1-1', 'item two', 'two').text).toBe(`- item one\n- item [[${ID}|two]]\n`);
    const t3 = '> quoted words\n';
    expect(select(t3, '0-0', 'quoted words', 'words').text).toBe(`> quoted [[${ID}|words]]\n`);
  });

  test('a selection after inline markup lines up with the source', () => {
    const r = select('a **bold** tail\n', '0-0', 'a bold tail', 'tail');
    expect(r.text).toBe(`a **bold** [[${ID}|tail]]\n`);
  });

  test('a selection that has whitespace around it is trimmed', () => {
    const r = select('one two three\n', '0-0', 'one two three', ' two ');
    expect(r.text).toBe(`one [[${ID}|two]] three\n`);
    expect(r.quote).toBe('two');
  });

  test('only the block of the selection changes when the text repeats', () => {
    const text = 'foo bar\n\nfoo bar\n';
    expect(select(text, '2-2', 'foo bar', 'foo').text).toBe(`foo bar\n\n[[${ID}|foo]] bar\n`);
  });

  test('CRLF notes keep their line ends', () => {
    const text = '---\r\nid: 1\r\n---\r\none two\r\nthree\r\n';
    const r = select(text, '0-1', 'one two three', 'two');
    expect(r.text).toBe(`---\r\nid: 1\r\n---\r\none [[${ID}|two]]\r\nthree\r\n`);
  });

  test('a selection that spans a line break is refused', () => {
    const r = select('one two\nthree four\n', '0-1', 'one two three four', 'two three');
    expect(r).toEqual({ ok: false, reason: 'markup' });
    const crlf = select('one two\r\nthree four\r\n', '0-1', 'one two three four', 'two three');
    expect(crlf).toEqual({ ok: false, reason: 'markup' });
  });

  test('whitespace runs in the source still match the rendered text', () => {
    const r = select('a  b   c d\n', '0-0', 'a b c d', 'b c');
    expect(r.text).toBe(`a  [[${ID}|b   c]] d\n`);
    expect(r.quote).toBe('b c');
  });

  test('a selection across bold, italics, code or a link is refused', () => {
    const rendered = 'x bold y';
    expect(select('x **bold** y\n', '0-0', rendered, 'x bold')).toEqual({ ok: false, reason: 'markup' });
    expect(select('x _bold_ y\n', '0-0', rendered, 'bold y')).toEqual({ ok: false, reason: 'markup' });
    expect(select('x `bold` y\n', '0-0', rendered, 'x bold y')).toEqual({ ok: false, reason: 'markup' });
    expect(select('x [bold](http://e.x) y\n', '0-0', rendered, 'x bold')).toEqual({ ok: false, reason: 'markup' });
    expect(select('x ==bold== y\n', '0-0', rendered, 'bold y')).toEqual({ ok: false, reason: 'markup' });
  });

  test('a selection inside a bold run keeps the bold around the link', () => {
    // the source slice is the plain word, so this one is allowed and sits inside the bold
    expect(select('x **bold** y\n', '0-0', 'x bold y', 'bold').text).toBe(`x **[[${ID}|bold]]** y\n`);
  });

  test('characters the label cannot hold are refused', () => {
    expect(select('a [x] b\n', '0-0', 'a [x] b', '[x]')).toEqual({ ok: false, reason: 'markup' });
    expect(select('a | b\n', '0-0', 'a | b', 'a | b')).toEqual({ ok: false, reason: 'markup' });
    expect(select('a ] b\n', '0-0', 'a ] b', 'a ]')).toEqual({ ok: false, reason: 'markup' });
  });

  test('an entity in the source is refused (the label would show it raw)', () => {
    expect(select('fish &amp; chips\n', '0-0', 'fish & chips', 'fish & chips')).toEqual({ ok: false, reason: 'markup' });
    expect(select('fish &amp; chips\n', '0-0', 'fish & chips', 'chips').text).toBe(`fish &amp; [[${ID}|chips]]\n`);
  });

  test('a selection inside an existing link is refused through skip', () => {
    const skip = [false, false, false, false, true, true, true, true];
    expect(select('see [link](http://e.x)\n', '0-0', 'see link', 'link', skip).reason).toBe('markup');
    const wiki = `see [[${ID2}|link]]\n`;
    expect(select(wiki, '0-0', 'see link', 'link', skip)).toEqual({
      ok: false,
      reason: 'markup',
    });
  });

  test('a selection inside an existing wikilink label is refused even without skip', () => {
    const wiki = `see [[${ID2}|link]] more\n`;
    expect(select(wiki, '0-0', 'see link more', 'link').ok).toBe(false);
  });

  test('a selection inside a markdown link text or a code span is refused without skip', () => {
    expect(select('see [link](http://e.x)\n', '0-0', 'see link', 'link').reason).toBe('markup');
    expect(select('see `code` here\n', '0-0', 'see code here', 'code').reason).toBe('markup');
    expect(select('see ``a`b`` here\n', '0-0', 'see a`b here', 'here').text).toBe(`see \`\`a\`b\`\` [[${ID}|here]]\n`);
  });

  test('text after a closed bracket pair is fine, a stray closing bracket too', () => {
    expect(select('a [x] b\n', '0-0', 'a [x] b', 'b').text).toBe(`a [x] [[${ID}|b]]\n`);
    expect(select('a ] b\n', '0-0', 'a ] b', 'b').text).toBe(`a ] [[${ID}|b]]\n`);
  });

  test('an empty or blank selection is refused', () => {
    expect(planComment('abc\n', '0-0', 'abc', 1, 1, ID)).toEqual({ ok: false, reason: 'nothing' });
    expect(select('a   b\n', '0-0', 'a b', ' ')).toEqual({ ok: false, reason: 'nothing' });
  });

  test('a bad tag, a failed alignment, a long block or a bad id is refused as place', () => {
    expect(planComment('abc\n', 'x', 'abc', 0, 1, ID)).toEqual({ ok: false, reason: 'place' });
    expect(planComment('abc\n', '0-0', 'zzz', 0, 1, ID)).toEqual({ ok: false, reason: 'place' });
    expect(planComment('abc\n', '0-0', 'abc', 0, 1, 'short')).toEqual({ ok: false, reason: 'place' });
    const big = `${'a '.repeat(10001)}\n`;
    expect(planComment(big, '0-0', 'a', 0, 1, ID)).toEqual({ ok: false, reason: 'place' });
  });

  test('a selection past the rendered text is refused as nothing', () => {
    expect(planComment('abc\n', '0-0', 'abc', 2, 9, ID)).toEqual({ ok: false, reason: 'nothing' });
  });

  test('the quote is capped', () => {
    const word = 'x'.repeat(300);
    const r = select(`${word}\n`, '0-0', word, word);
    expect(r.ok).toBe(true);
    expect(r.quote.length).toBe(QUOTE_MAX);
    expect(r.text).toBe(`[[${ID}|${word}]]\n`);
  });

  test('round trip: the new block still aligns, with the label as the rendered text', () => {
    const text = `${FM}\nthe quick **brown** fox jumps\n`;
    const r = select(text, '1-1', 'the quick brown fox jumps', 'jumps');
    const block = blockOf(r.text, '1-1');
    const src = r.text.slice(block.from, block.to);
    const map = alignBlock(src, 'the quick brown fox jumps');
    expect(map).not.toBeNull();
    expect(src.slice(map.start[map.start.length - 5], map.end[map.end.length - 1])).toBe('jumps');
    // and a second comment in the same block lines up and goes into the right place
    const r2 = planComment(r.text, '1-1', 'the quick brown fox jumps', 4, 9, ID2);
    expect(r2.text).toBe(`${FM}\nthe [[${ID2}|quick]] **brown** fox [[${ID}|jumps]]\n`);
  });
});

describe('planUnlink', () => {
  const linked = `${FM}\nthe [[${ID}|quick]] fox and [[${ID}|quick]] again [[${ID2}|other]]\n`;

  test('replaces the nth link of the id by its label', () => {
    expect(planUnlink(linked, '1-1', ID, 0).text).toBe(`${FM}\nthe quick fox and [[${ID}|quick]] again [[${ID2}|other]]\n`);
    expect(planUnlink(linked, '1-1', ID, 1).text).toBe(`${FM}\nthe [[${ID}|quick]] fox and quick again [[${ID2}|other]]\n`);
    expect(planUnlink(linked, '1-1', ID2, 0).text).toBe(`${FM}\nthe [[${ID}|quick]] fox and [[${ID}|quick]] again other\n`);
  });

  test('unlink undoes planComment', () => {
    const text = `${FM}\none two three\n`;
    const r = select(text, '1-1', 'one two three', 'two');
    expect(planUnlink(r.text, '1-1', ID, 0)).toEqual({ ok: true, text, count: 1, label: 'two' });
  });

  test('checks the expected count of links when it is given', () => {
    expect(planUnlink(linked, '1-1', ID, 0, 2).ok).toBe(true);
    expect(planUnlink(linked, '1-1', ID, 0, 3)).toEqual({ ok: false, reason: 'place' });
  });

  test('refuses an index out of range, a missing id, a bad tag or a bad id', () => {
    expect(planUnlink(linked, '1-1', ID, 2)).toEqual({ ok: false, reason: 'place' });
    expect(planUnlink(linked, '1-1', ID, -1)).toEqual({ ok: false, reason: 'place' });
    expect(planUnlink(`${FM}\nnothing\n`, '1-1', ID, 0)).toEqual({ ok: false, reason: 'place' });
    expect(planUnlink(linked, 'zz', ID, 0)).toEqual({ ok: false, reason: 'place' });
    expect(planUnlink(linked, '1-1', 'bad', 0)).toEqual({ ok: false, reason: 'place' });
  });

  test('a link inside a code span is not counted', () => {
    const text = `\`[[${ID}|code]]\` and [[${ID}|real]]\n`;
    expect(planUnlink(text, '0-0', ID, 0).text).toBe(`\`[[${ID}|code]]\` and real\n`);
    expect(planUnlink(text, '0-0', ID, 1).ok).toBe(false);
  });

  test('an unclosed backtick does not hide the links after it', () => {
    const text = `a \` [[${ID}|x]]\n`;
    expect(planUnlink(text, '0-0', ID, 0).text).toBe('a ` x\n');
  });

  test('only links with a label are taken, and only in the block', () => {
    const text = `[[${ID}]] and [[${ID}|a]]\n\n[[${ID}|b]]\n`;
    expect(planUnlink(text, '0-0', ID, 0).text).toBe(`[[${ID}]] and a\n\n[[${ID}|b]]\n`);
    expect(planUnlink(text, '2-2', ID, 0).text).toBe(`[[${ID}]] and [[${ID}|a]]\n\nb\n`);
  });

  test('CRLF is kept', () => {
    const text = `x\r\n[[${ID}|y]]\r\nz\r\n`;
    expect(planUnlink(text, '0-2', ID, 0).text).toBe('x\r\ny\r\nz\r\n');
  });

  test('ids are valid ulids', () => {
    expect(isValidId(ID)).toBe(true);
    expect(isValidId(ID2)).toBe(true);
  });
});
