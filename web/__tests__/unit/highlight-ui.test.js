/**
 * The reader's highlight control (#362).
 */
import { jest } from '@jest/globals';
import { ownTextNodes, ownMarks, describeSelection, createHighlighter } from '../../lib/highlight-ui.js';

const html = `
<article id="note">
  <p data-sl="0-0">a <strong>bold</strong> and <mark>marked</mark> and <code>code</code> end</p>
  <h2 data-sl="9-9"><button type="button" class="fold-caret">▾</button>Heading</h2>
  <ul><li data-sl="2-2">outer text<ul><li data-sl="3-3">inner text</li></ul></li></ul>
  <p>no source tag</p>
</article>`;

// jsdom has no layout: give a range a box so the popover can be placed.
Range.prototype.getBoundingClientRect = () => ({ top: 40, bottom: 56, left: 12 });

let root;
beforeEach(() => {
  document.body.innerHTML = html;
  root = document.getElementById('note');
});

const rangeOver = (startNode, so, endNode, eo) => {
  const r = document.createRange();
  r.setStart(startNode, so);
  r.setEnd(endNode, eo);
  return r;
};

test('own text excludes the text of nested blocks, and own marks are the block\'s only', () => {
  const li = root.querySelector('li');
  expect(ownTextNodes(li).map((n) => n.data)).toEqual(['outer text']);
  expect(ownMarks(root.querySelector('p')).length).toBe(1);
  expect(ownTextNodes(root.querySelector('h2')).map((n) => n.data)).toEqual(['Heading']); // not the fold caret
  expect(ownMarks(li)).toEqual([]);
});

test('a selection inside one block is described with its rendered text, skips and offsets', () => {
  const p = root.querySelector('p');
  const first = p.firstChild; // "a "
  const strong = p.querySelector('strong').firstChild; // "bold"
  const info = describeSelection(rangeOver(first, 0, strong, 4), root);
  expect(info.sl).toBe('0-0');
  expect(info.rendered).toBe('a bold and marked and code end');
  expect([info.selStart, info.selEnd]).toEqual([0, 6]);
  expect(info.marks).toEqual([]);
  // "marked" is a highlight and "code" is code: neither may be wrapped
  expect(info.skip.slice(11, 17).every(Boolean)).toBe(true);
  expect(info.skip.slice(22, 26).every(Boolean)).toBe(true);
  expect(info.skip[0]).toBe(false);
});

test('a selection touching a highlight lists it, a click on it selects its contents', () => {
  const p = root.querySelector('p');
  const mark = p.querySelector('mark');
  const info = describeSelection(rangeOver(p.querySelector('strong').firstChild, 0, mark.firstChild, 3), root);
  expect(info.marks).toEqual([0]);
  expect(info.markCount).toBe(1);
  const range = document.createRange();
  range.selectNodeContents(mark);
  expect(describeSelection(range, root, { mark }).marks).toEqual([0]);
});

test('a selection across blocks, in an untagged block or outside the reader is not described', () => {
  const p = root.querySelector('p');
  const li = root.querySelector('li');
  expect(describeSelection(rangeOver(p.firstChild, 0, li.firstChild, 3), root)).toBeNull();
  const nested = root.querySelector('li li');
  expect(describeSelection(rangeOver(li.firstChild, 0, nested.firstChild, 3), root)).toBeNull();
  const untagged = root.querySelectorAll('p')[1];
  expect(describeSelection(rangeOver(untagged.firstChild, 0, untagged.firstChild, 3), root)).toBeNull();
  expect(describeSelection(rangeOver(document.body.firstChild, 0, document.body.firstChild, 1), root)).toBeNull();
});

describe('the popover', () => {
  const setup = ({ source = 'a **bold** and ==marked== and `code` end\n', saved = {}, ctx = { slug: 's', path: 'n.md' } } = {}) => {
    const readSource = jest.fn(async () => ({ text: source, sha: 'sha1' }));
    const saveSource = jest.fn(async () => saved);
    const refresh = jest.fn(async () => {});
    const toast = jest.fn();
    const h = createHighlighter({ root, context: () => ctx, readSource, saveSource, refresh, toast });
    return { h, readSource, saveSource, refresh, toast };
  };
  const select = (a, so, b, eo) => {
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(rangeOver(a, so, b, eo));
  };
  const buttons = (h) => [...h.element.querySelectorAll('button')];

  test('selecting plain text offers Highlight; pressing it saves the marked source with the base sha and redraws', async () => {
    const { h, saveSource, refresh } = setup();
    select(root.querySelector('strong').firstChild, 0, root.querySelector('strong').firstChild, 4);
    h.inspect();
    expect(h.element.hidden).toBe(false);
    const [add, del] = buttons(h);
    expect([add.hidden, del.hidden]).toEqual([false, true]);
    add.click();
    await new Promise((r) => setTimeout(r, 0));
    expect(saveSource).toHaveBeenCalledWith('s', 'n.md', 'a **==bold==** and ==marked== and `code` end\n', { baseSha: 'sha1' });
    expect(refresh).toHaveBeenCalled();
    expect(h.element.hidden).toBe(true);
  });

  test('a selection over a highlight also offers Remove, which takes the == out', async () => {
    const { h, saveSource } = setup();
    const mark = root.querySelector('mark');
    select(mark.firstChild, 0, mark.firstChild, 6);
    h.inspect();
    const [add, del] = buttons(h);
    expect([add.hidden, del.hidden]).toEqual([true, false]); // all of it is already highlighted
    del.click();
    await new Promise((r) => setTimeout(r, 0));
    expect(saveSource.mock.calls[0][2]).toBe('a **bold** and marked and `code` end\n');
  });

  test('a click on a highlight offers Remove alone', () => {
    const { h } = setup();
    window.getSelection().removeAllRanges();
    root.querySelector('mark').dispatchEvent(new MouseEvent('click', { bubbles: true }));
    const [add, del] = buttons(h);
    expect(h.element.hidden).toBe(false);
    expect([add.hidden, del.hidden]).toEqual([true, false]);
  });

  test('a selection of code only offers nothing', () => {
    const { h } = setup();
    const code = root.querySelector('code').firstChild;
    select(code, 0, code, 4);
    h.inspect();
    expect(h.element.hidden).toBe(true);
  });

  test('text that does not match the source is refused with a message and nothing is saved', async () => {
    const { h, saveSource, toast } = setup({ source: 'completely different\n' });
    select(root.querySelector('strong').firstChild, 0, root.querySelector('strong').firstChild, 4);
    h.inspect();
    buttons(h)[0].click();
    await new Promise((r) => setTimeout(r, 0));
    expect(saveSource).not.toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('Could not place'), true);
  });

  test('a save made offline is only announced, a failing save reports an error', async () => {
    const queued = setup({ saved: { queued: true } });
    select(root.querySelector('strong').firstChild, 0, root.querySelector('strong').firstChild, 4);
    queued.h.inspect();
    buttons(queued.h)[0].click();
    await new Promise((r) => setTimeout(r, 0));
    expect(queued.refresh).not.toHaveBeenCalled();
    expect(queued.toast).toHaveBeenCalledWith(expect.stringContaining('Saved on this device'));

    const failing = setup();
    failing.saveSource.mockRejectedValue(new Error('412'));
    const errors = jest.spyOn(console, 'error').mockImplementation(() => {});
    select(root.querySelector('strong').firstChild, 0, root.querySelector('strong').firstChild, 4);
    failing.h.inspect();
    buttons(failing.h)[0].click();
    await new Promise((r) => setTimeout(r, 0));
    expect(failing.toast).toHaveBeenCalledWith('Could not save the highlight.', true);
    errors.mockRestore();
  });

  test('nothing is offered where the note cannot be edited, and a collapsed selection hides the popover', () => {
    const { h } = setup({ ctx: null });
    select(root.querySelector('strong').firstChild, 0, root.querySelector('strong').firstChild, 4);
    h.inspect();
    expect(h.element.hidden).toBe(true);
    const open = setup();
    select(root.querySelector('strong').firstChild, 0, root.querySelector('strong').firstChild, 4);
    open.h.inspect();
    expect(open.h.element.hidden).toBe(false);
    window.getSelection().removeAllRanges();
    open.h.inspect();
    expect(open.h.element.hidden).toBe(true);
  });

  test('a selection outside the reader or pressing elsewhere hides it', () => {
    const { h } = setup();
    select(root.querySelector('strong').firstChild, 0, root.querySelector('strong').firstChild, 4);
    h.inspect();
    expect(h.element.hidden).toBe(false);
    document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
    expect(h.element.hidden).toBe(true);
    const outside = document.createElement('p');
    outside.textContent = 'outside text';
    document.body.append(outside);
    select(outside.firstChild, 0, outside.firstChild, 5);
    h.inspect();
    expect(h.element.hidden).toBe(true);
  });
});

describe('events', () => {
  test('a selection change shows the popover after a short delay, and the buttons keep the selection when pressed', () => {
    jest.useFakeTimers();
    try {
      const h = createHighlighter({
        root, context: () => ({ slug: 's', path: 'n.md' }), toast: jest.fn(), refresh: jest.fn(),
        readSource: jest.fn(), saveSource: jest.fn(),
      });
      const strong = root.querySelector('strong').firstChild;
      const sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(rangeOver(strong, 0, strong, 4));
      document.dispatchEvent(new Event('selectionchange'));
      document.dispatchEvent(new Event('selectionchange')); // a burst runs once
      expect(h.element.hidden).toBe(true);
      jest.advanceTimersByTime(130);
      expect(h.element.hidden).toBe(false);
      const down = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
      h.element.querySelector('button').dispatchEvent(down);
      expect(down.defaultPrevented).toBe(true);
    } finally {
      jest.useRealTimers();
    }
  });
});

describe('selections that end at a block edge, and stale views (#362 review)', () => {
  test('a triple click (ends at the start of the next block) belongs to the first block', () => {
    const first = root.querySelector('p');
    const nextBlock = root.querySelector('h2');
    const info = describeSelection(rangeOver(first.firstChild, 0, nextBlock, 0), root);
    expect(info).not.toBeNull();
    expect(info.sl).toBe('0-0');
    expect(info.selStart).toBe(0);
    expect(info.selEnd).toBe(info.rendered.length);
  });

  test('a drag that starts at the end of the previous block belongs to the second', () => {
    const h2 = root.querySelector('h2');
    const prev = root.querySelector('p');
    const info = describeSelection(rangeOver(prev.lastChild, prev.lastChild.data.length, h2.lastChild, 7), root);
    expect(info?.sl).toBe('9-9');
  });

  test('text from two blocks is still refused', () => {
    const first = root.querySelector('p');
    const h2 = root.querySelector('h2');
    expect(describeSelection(rangeOver(first.firstChild, 2, h2.lastChild, 3), root)).toBeNull();
  });

  const run = async ({ src, ctx }) => {
    const saveSource = jest.fn(async () => ({}));
    const toast = jest.fn();
    const h = createHighlighter({
      root, context: () => ctx, readSource: jest.fn(async () => src), saveSource, refresh: jest.fn(), toast,
    });
    const strong = root.querySelector('strong').firstChild;
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(rangeOver(strong, 0, strong, 4));
    h.inspect();
    h.element.querySelector('button').click();
    await new Promise((r) => setTimeout(r, 0));
    return { saveSource, toast };
  };
  const body = 'a **bold** and ==marked== and `code` end\n';

  test('another version than the one drawn is refused', async () => {
    const r = await run({ src: { text: body, sha: 'new' }, ctx: { slug: 's', path: 'n.md', sha: 'old' } });
    expect(r.saveSource).not.toHaveBeenCalled();
    expect(r.toast).toHaveBeenCalledWith(expect.stringContaining('changed since this page was drawn'), true);
  });

  test('an unsynced local text is refused, the same version is accepted', async () => {
    const local = await run({ src: { text: body, sha: 'v1', local: true }, ctx: { slug: 's', path: 'n.md', sha: 'v1' } });
    expect(local.saveSource).not.toHaveBeenCalled();
    const same = await run({ src: { text: body, sha: 'v1' }, ctx: { slug: 's', path: 'n.md', sha: 'v1' } });
    expect(same.saveSource).toHaveBeenCalledTimes(1);
  });
});
