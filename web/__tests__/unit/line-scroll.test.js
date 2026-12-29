import { jest } from '@jest/globals';
import { frontmatterLines, blocksForLines, scrollToLines, lineRange, focusTextareaLines, revealBlock, nearestBlock, sourceLinesHtml } from '../../lib/line-scroll.js';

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
    // past the end: the closest block (the last one) is used
    expect(scrollToLines(c, 'a\n\nb\n', 99, 99, { win })).toBe(1);
    expect(c.querySelector('.cite-hit').textContent).toBe('b');
    expect(scrollToLines(c, 'a\n\nb\n', 0, 1, { win })).toBe(0);
    expect(c.querySelector('.cite-hit')).toBeNull();
    expect(scrollToLines(null, '', 1, 1, { win })).toBe(0);
  });
});

describe('lineRange and focusTextareaLines', () => {
  test('lineRange maps lines to offsets and clamps', () => {
    const t = 'ab\ncd\nef';
    expect(lineRange(t, 1, 1)).toEqual({ start: 0, end: 2 });
    expect(lineRange(t, 2, 3)).toEqual({ start: 3, end: 8 });
    expect(lineRange(t, 3, 9)).toEqual({ start: 6, end: 8 });
    expect(lineRange(t, 4, 4)).toBeNull();
    expect(lineRange(t, 0, 1)).toBeNull();
    expect(lineRange(t, 2, 1)).toBeNull();
    expect(lineRange(t, 1.5, 2)).toBeNull();
  });

  test('selects and scrolls the textarea', () => {
    const ta = document.createElement('textarea');
    ta.value = 'ab\ncd\nef\n';
    ta.focus = jest.fn();
    expect(focusTextareaLines(ta, 2, 2)).toBe(true);
    expect(ta.focus).toHaveBeenCalled();
    expect([ta.selectionStart, ta.selectionEnd]).toEqual([3, 5]);
    expect(focusTextareaLines(ta, 50, 50)).toBe(false);
    expect(focusTextareaLines(null, 1, 1)).toBe(false);
  });
});

describe('sourceLinesHtml (#383)', () => {
  const esc = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;');
  test('tags body lines with their 0-based body line and keeps the text', () => {
    const text = `${FM}# T\n\n<b>&\n`;
    const html = sourceLinesHtml(text, esc);
    const d = document.createElement('pre');
    d.innerHTML = html;
    expect(d.textContent).toBe(text);
    const tagged = [...d.querySelectorAll('[data-sl]')].map((e) => e.getAttribute('data-sl'));
    expect(tagged).toEqual(['0-0', '1-1', '2-2', '3-3']);
  });
  test('a cited file line scrolls to its source line in the draft view', () => {
    const text = `${FM}# T\n\nbody\n`;
    const c = document.createElement('div');
    c.innerHTML = `<pre>${sourceLinesHtml(text, esc)}</pre>`;
    c.querySelectorAll('[data-sl]').forEach((e) => { e.scrollIntoView = jest.fn(); });
    expect(scrollToLines(c, text, 7, 7, { win: {} })).toBe(1);
    expect(c.querySelector('.cite-hit').textContent).toBe('body');
  });
  test('no frontmatter: every line is tagged; empty text is empty', () => {
    expect(sourceLinesHtml('a\nb', esc)).toBe('<span data-sl="0-0">a</span>\n<span data-sl="1-1">b</span>');
    expect(sourceLinesHtml('', esc)).toBe('<span data-sl="0-0"></span>');
  });
});

describe('unsafe numbers (#380)', () => {
  test('1e21, NaN and Infinity never map to lines', () => {
    for (const n of [1e21, NaN, Infinity]) {
      expect(lineRange('a\nb', n, n)).toBeNull();
      expect(nearestBlock(document.createElement('div'), '', n, n)).toBeNull();
    }
  });
  test('revealBlock stops when a click does not unhide', () => {
    const c = document.createElement('div');
    c.innerHTML = '<h2 class="folded"><button class="fold-caret">x</button>T</h2><p class="fold-hidden">a</p>';
    const click = jest.spyOn(c.querySelector('.fold-caret'), 'click');
    revealBlock(c.querySelector('p'));
    expect(click.mock.calls.length).toBeLessThanOrEqual(2);
  });
});

describe('folds and nearest block', () => {
  test('a hit inside a folded section unfolds it', () => {
    const c = document.createElement('div');
    c.innerHTML = '<h2 class="folded" data-sl="0-0"><button class="fold-caret">x</button>T</h2><p class="fold-hidden" data-sl="2-2">a</p>';
    const caret = c.querySelector('.fold-caret');
    caret.addEventListener('click', () => c.querySelector('p').classList.remove('fold-hidden'));
    c.querySelectorAll('[data-sl]').forEach((e) => { e.scrollIntoView = jest.fn(); });
    expect(scrollToLines(c, '# T\n\na\n', 3, 3, { win: {} })).toBe(1);
    expect(c.querySelector('p').classList.contains('fold-hidden')).toBe(false);
  });

  test('revealBlock gives up without a caret', () => {
    const c = document.createElement('div');
    c.innerHTML = '<p class="fold-hidden">a</p>';
    revealBlock(c.firstChild);
    expect(c.firstChild.classList.contains('fold-hidden')).toBe(true);
  });

  test('a citation into untagged code picks the nearest tagged block', () => {
    const c = html('<p data-sl="0-0">a</p><p data-sl="9-9">z</p><p data-sl="x">q</p>');
    expect(nearestBlock(c, '', 5, 5).textContent).toBe('a');
    expect(nearestBlock(c, '', 10, 10).textContent).toBe('z');
    expect(nearestBlock(c, '', 8, 9).textContent).toBe('z');
    expect(nearestBlock(null, '', 1, 1)).toBeNull();
    expect(nearestBlock(c, '', 0, 1)).toBeNull();
  });
});
