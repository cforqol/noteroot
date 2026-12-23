/**
 * Highlights in the reader: the selection to ==text== mapping (#362).
 */
import { alignBlock, markPairs, blockOf, planHighlight, planRemove } from '../../lib/highlight.js';

const FM = '---\nid: 1\ntitle: T\n---\n';

describe('blockOf', () => {
  test('finds the lines of a block in the body, after the frontmatter', () => {
    const text = `${FM}# Head\n\nfirst para\nsecond line\n\nlast\n`;
    const b = blockOf(text, '2-3');
    expect(text.slice(b.from, b.to)).toBe('first para\nsecond line');
    expect(text.slice(...Object.values(blockOf(text, '0-0')))).toBe('# Head');
    expect(text.slice(...Object.values(blockOf(text, '5-5')))).toBe('last');
  });

  test('a note without frontmatter, a last line without newline, CRLF', () => {
    expect(blockOf('one\ntwo', '1-1')).toEqual({ from: 4, to: 7 });
    const crlf = 'one\r\ntwo\r\n';
    const b = blockOf(crlf, '0-0');
    expect(crlf.slice(b.from, b.to)).toBe('one');
  });

  test('refuses a bad or out of range tag', () => {
    expect(blockOf('a\n', 'x')).toBeNull();
    expect(blockOf('a\n', '3-4')).toBeNull();
    expect(blockOf('a\n', '1-0')).toBeNull();
    expect(blockOf('a\n', undefined)).toBeNull();
  });
});

describe('alignBlock', () => {
  const at = (src, rendered, i) => { const m = alignBlock(src, rendered); return m && src.slice(m.start[i], m.end[i]); };

  test('plain text maps one to one', () => {
    expect(alignBlock('hello', 'hello')).toEqual({ start: [0, 1, 2, 3, 4], end: [1, 2, 3, 4, 5] });
  });

  test('inline markup, links, images and list markers are skipped', () => {
    expect(at('a **bold** b', 'a bold b', 2)).toBe('b');
    expect(alignBlock('a **bold** b', 'a bold b').start[2]).toBe(4);
    expect(alignBlock('see [docs](http://x.io/a) now', 'see docs now').start[9]).toBe(26);
    expect(alignBlock('x ![alt](u.png) y', 'x  y').start[3]).toBe(16);
    expect(alignBlock('- item', 'item').start[0]).toBe(2);
    expect(alignBlock('1. [x] done', 'done').start[0]).toBe(7);
    expect(alignBlock('## Title', 'Title').start[0]).toBe(3);
    expect(alignBlock('> quoted\n> more', 'quoted\nmore').start.at(-1)).toBe(14);
    expect(alignBlock('`code` and _it_', 'code and it').end.at(-1)).toBe(14);
  });

  test('wikilinks show their label, or their target', () => {
    expect(alignBlock('[[Target|Label]] x', 'Label x').start[0]).toBe(9);
    expect(alignBlock('[[Target]] x', 'Target x').start[0]).toBe(2);
  });

  test('entities are one character', () => {
    expect(alignBlock('a &amp; b', 'a & b')).toEqual({ start: [0, 1, 2, 7, 8], end: [1, 2, 7, 8, 9] });
    expect(alignBlock('a &foo; b', 'a x b')).toBeNull(); // not what the rendering shows
    expect(alignBlock('a &foo; b', 'a &foo; b')).not.toBeNull(); // an unknown entity is shown as typed
  });

  test('whitespace matches whitespace of any kind, extra source whitespace is skipped', () => {
    expect(alignBlock('a  \nb', 'a\nb').start).toEqual([0, 1, 4]);
  });

  test('text that is not in the source cannot be placed', () => {
    expect(alignBlock('abc', 'abd')).toBeNull();
    expect(alignBlock('abc', 'abcd')).toBeNull();
    expect(alignBlock('a b c', 'ac')).toBeNull(); // 'b' is not syntax
  });

  test('an unclosed image or link target is not syntax', () => {
    expect(alignBlock('![alt](broken', 'x')).toBeNull();
  });
});

describe('markPairs', () => {
  test('pairs ==x== tokens in order and ignores code spans, escapes and longer runs', () => {
    expect(markPairs('a ==b== c ==d==')).toEqual([[2, 5], [10, 13]]);
    expect(markPairs('`==x==` and ==y==')).toEqual([[12, 15]]);
    expect(markPairs('a \\==b== ==c==')).toEqual([[9, 12]]); // the escaped run is skipped; "b==" can only close
    expect(markPairs('a == b == c')).toEqual([]); // spaces on both sides: neither opens nor closes
    expect(markPairs('==a ==b== c==')).toEqual([[0, 11], [4, 7]]); // nested, listed by opener
    expect(markPairs('==a==b==')).toEqual([[0, 3]]); // the last run closes nothing: no opener is left
    expect(markPairs('x === y ==z==')).toEqual([[8, 11]]); // a run of three is not a mark
    expect(markPairs('x ==unclosed')).toEqual([]);
    expect(markPairs('``a`b`` ==z==')).toHaveLength(1);
    expect(markPairs('`unclosed ==z==')).toHaveLength(1);
  });
});

describe('planHighlight', () => {
  const run = (text, sl, rendered, a, b, skip) => planHighlight(text, sl, rendered, a, b, skip);

  test('wraps the selected words, in the right block, leaving the frontmatter alone', () => {
    const text = `${FM}same words\n\nsame words again\n`;
    const r = run(text, '2-2', 'same words again', 5, 10);
    expect(r).toMatchObject({ ok: true, count: 1 });
    expect(r.text).toBe(`${FM}same words\n\nsame ==words== again\n`);
    const first = run(text, '0-0', 'same words', 0, 4);
    expect(first.text).toBe(`${FM}==same== words\n\nsame words again\n`);
  });

  test('a selection across bold text is wrapped piece by piece, never across the markup', () => {
    const r = run('a **bold** b\n', '0-0', 'a bold b', 0, 8);
    expect(r.text).toBe('==a== **==bold==** ==b==\n');
    expect(r.count).toBe(3);
  });

  test('across a link: inside the label, not around the target', () => {
    expect(run('see [docs](http://x.io) now\n', '0-0', 'see docs now', 4, 12).text).toBe('see [==docs==](http://x.io) ==now==\n');
  });

  test('leading and trailing spaces are left outside the marks', () => {
    expect(run('one two three\n', '0-0', 'one two three', 3, 8).text).toBe('one ==two== three\n');
  });

  test('characters marked as skipped (code, an existing highlight) are not wrapped', () => {
    const skip = [false, false, false, false, true, true, false, false]; // the code span "ab"
    expect(run('abc `ab` d\n', '0-0', 'abc ab d', 0, 8, skip).text).toBe('==abc== `ab` ==d==\n');
  });

  test('a selection of nothing but skipped text or spaces is refused', () => {
    expect(run('abc\n', '0-0', 'abc', 0, 3, [true, true, true])).toEqual({ ok: false, reason: 'nothing' });
    expect(run('a b\n', '0-0', 'a b', 1, 2)).toEqual({ ok: false, reason: 'nothing' });
  });

  test('text that does not line up with the source, or a bad tag, is refused', () => {
    expect(run('abc\n', '0-0', 'xyz', 0, 3)).toEqual({ ok: false, reason: 'place' });
    expect(run('abc\n', '9-9', 'abc', 0, 3)).toEqual({ ok: false, reason: 'place' });
  });

  test('a tight list item and a heading', () => {
    expect(run('- one two\n- three\n', '1-1', 'three', 0, 5).text).toBe('- one two\n- ==three==\n');
    expect(run('## Big title\n', '0-0', 'Big title', 4, 9).text).toBe('## Big ==title==\n');
  });
});

describe('planRemove', () => {
  test('removes the ==s of the chosen highlights only', () => {
    const text = 'a ==b== c ==d== e\n';
    expect(planRemove(text, '0-0', 2, [0]).text).toBe('a b c ==d== e\n');
    expect(planRemove(text, '0-0', 2, [1]).text).toBe('a ==b== c d e\n');
    expect(planRemove(text, '0-0', 2, [0, 1]).text).toBe('a b c d e\n');
  });

  test('a highlight over bold text goes as a whole', () => {
    expect(planRemove('x ==a **b** c== y\n', '0-0', 1, [0]).text).toBe('x a **b** c y\n');
  });

  test('refused when the count of marks differs from the pairs in the source, or an index is bad', () => {
    expect(planRemove('a ==b==\n', '0-0', 2, [0])).toEqual({ ok: false, reason: 'place' });
    expect(planRemove('a ==b==\n', '0-0', 1, [3])).toEqual({ ok: false, reason: 'place' });
    expect(planRemove('a ==b==\n', 'bad', 1, [0])).toEqual({ ok: false, reason: 'place' });
  });
});

describe('what is left of the block must be syntax too (#362 review)', () => {
  test('a block longer than the rendered text does not line up', () => {
    expect(alignBlock('abc def', 'abc')).toBeNull();
    expect(alignBlock('abc **', 'abc')).not.toBeNull();
    expect(alignBlock('abc [x](http://u.org)', 'abc x')).not.toBeNull();
    expect(planHighlight('same words\n\nsame words more\n', '0-0', 'same words', 0, 4)).toMatchObject({ ok: true });
    // drift: the tag points at a longer paragraph that starts like the rendered one
    expect(planHighlight('same words and more\n', '0-0', 'same words', 0, 4)).toEqual({ ok: false, reason: 'place' });
  });

  test('a block that is too long is refused', () => {
    const long = `${'word '.repeat(5000)}\n`;
    expect(planHighlight(long, '0-0', long.trim(), 0, 4)).toEqual({ ok: false, reason: 'place' });
  });

  test('hostile image and link syntax stays cheap', () => {
    const src = '![a'.repeat(5000);
    const t0 = Date.now();
    expect(alignBlock(src, 'x')).toBeNull();
    expect(Date.now() - t0).toBeLessThan(2000);
  });
});

describe('a mark must be able to open and close (#362 review)', () => {
  test('punctuation at the ends of the selection is left outside when the mark could not open or close there', () => {
    expect(planHighlight('x,foo, y\n', '0-0', 'x,foo, y', 1, 6).text).toBe('x,==foo,== y\n');
  });

  test('a selection of nothing but punctuation next to letters is refused with its own reason', () => {
    expect(planHighlight('x,y\n', '0-0', 'x,y', 1, 2)).toEqual({ ok: false, reason: 'syntax' });
  });

  test('punctuation inside is fine, and a mark after a space or bold marks keeps its edges', () => {
    expect(planHighlight('say "hi there" now\n', '0-0', 'say "hi there" now', 4, 14).text).toBe('say =="hi there"== now\n');
    expect(planHighlight('a **b** c\n', '0-0', 'a b c', 2, 3).text).toBe('a **==b==** c\n');
  });
});
