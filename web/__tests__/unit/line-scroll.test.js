import { jest } from '@jest/globals';
import { frontmatterLines, blocksForLines, scrollToLines } from '../../lib/line-scroll.js';

const FM = '---\nid: A\ntags: [x]\n---\n';
const html = (items) => {
  const d = document.createElement('div');
  d.innerHTML = items;
  d.querySelectorAll('[data-sl]').forEach((e) => { e.scrollIntoView = jest.fn(); });
  return d;
};

describe('frontmatterLines', () => {
  test('counts delimiters and block, 0 without one', () => {
    expect(frontmatterLines(`${FM}# T\n`)).toBe(4);
    expect(frontmatterLines('# T\n')).toBe(0);
    expect(frontmatterLines('---\r\nid: A\r\n---\r\nx')).toBe(3);
    expect(frontmatterLines('---\nunterminated\n')).toBe(0);
  });
});

describe('blocksForLines', () => {
  // body lines (0-based): 0 heading, 2 paragraph, 4-5 paragraph
  const c = html('<h1 data-sl="0-0">T</h1><p data-sl="2-2">a</p><p data-sl="4-5">b</p>');
  const text = `${FM}# T\n\na\n\nb\nb2\n`;

  test('maps 1-based file lines past the frontmatter', () => {
    // file line 7 = body line 2
    expect(blocksForLines(c, text, 7, 7).map((e) => e.textContent)).toEqual(['a']);
    expect(blocksForLines(c, text, 9, 10).map((e) => e.textContent)).toEqual(['b']);
    expect(blocksForLines(c, text, 5, 7).map((e) => e.textContent)).toEqual(['T', 'a']);
  });

  test('no frontmatter, no offset', () => {
    expect(blocksForLines(c, '# T\n\na\n', 1, 1).map((e) => e.textContent)).toEqual(['T']);
  });

  test('invalid or missed ranges match nothing', () => {
    expect(blocksForLines(c, text, 0, 3)).toEqual([]);
    expect(blocksForLines(c, text, 5, 2)).toEqual([]);
    expect(blocksForLines(c, text, 1.5, 3)).toEqual([]);
    expect(blocksForLines(c, text, 1, 3)).toEqual([]);
    expect(blocksForLines(null, text, 1, 3)).toEqual([]);
  });

  test('ignores a malformed data-sl and drops outer blocks holding an inner hit', () => {
    const n = html('<ul data-sl="0-4"><li data-sl="1-1">x</li></ul><p data-sl="zz">q</p>');
    expect(blocksForLines(n, '', 2, 2).map((e) => e.textContent)).toEqual(['x']);
  });
});

describe('scrollToLines', () => {
  test('highlights, scrolls to the first block and clears later', () => {
    const c = html('<p data-sl="0-0">a</p><p data-sl="2-2">b</p>');
    const win = { setTimeout: jest.fn() };
    expect(scrollToLines(c, 'a\n\nb\n', 1, 3, { win })).toBe(2);
    const ps = c.querySelectorAll('p');
    expect(ps[0].classList.contains('cite-hit')).toBe(true);
    expect(ps[0].scrollIntoView).toHaveBeenCalledWith({ block: 'center' });
    expect(ps[1].scrollIntoView).not.toHaveBeenCalled();
    win.setTimeout.mock.calls[0][0]();
    expect(c.querySelector('.cite-hit')).toBeNull();
  });

  test('works without scrollIntoView, a timer, or an empty data-sl', () => {
    const d = document.createElement('div');
    d.innerHTML = '<p data-sl="">x</p><p data-sl="0-0">a</p>';
    expect(scrollToLines(d, 'a\n', 1, 1, { win: {} })).toBe(1);
    expect(d.querySelector('.cite-hit').textContent).toBe('a');
    expect(scrollToLines({}, 'a\n', 1, 1, { win: {} })).toBe(0);
  });

  test('a new call clears the old highlight; no match changes nothing else', () => {
    const c = html('<p data-sl="0-0">a</p><p data-sl="2-2">b</p>');
    const win = { setTimeout: jest.fn() };
    scrollToLines(c, 'a\n\nb\n', 1, 1, { win });
    expect(scrollToLines(c, 'a\n\nb\n', 99, 99, { win })).toBe(0);
    expect(c.querySelector('.cite-hit')).toBeNull();
    expect(scrollToLines(null, '', 1, 1, { win })).toBe(0);
  });
});
