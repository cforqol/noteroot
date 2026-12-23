/**
 * The extra actions of the highlight popover (#363): the hook the comment buttons use.
 */
import { jest } from '@jest/globals';
import { describeSelection, createHighlighter } from '../../lib/highlight-ui.js';

const html = `
<article id="note">
  <p data-sl="0-0">a <strong>bold</strong> and <mark>marked</mark> and <code>code</code> end</p>
  <p data-sl="2-2">see <a href="#t">the link</a> now</p>
</article>`;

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
const tick = () => new Promise((r) => setTimeout(r, 0));

test('characters inside a link are flagged so a comment never nests in one', () => {
  const p = root.querySelectorAll('p')[1];
  const info = describeSelection(rangeOver(p.firstChild, 0, p.lastChild, 4), root);
  expect(info.link.slice(0, 4).some(Boolean)).toBe(false);
  expect(info.link.slice(4, 12).every(Boolean)).toBe(true);
  expect(info.link.slice(12).some(Boolean)).toBe(false);
});

describe('extra actions', () => {
  const source = 'a **bold** and ==marked== and `code` end\n\nsee [the link](#t) now\n';
  const make = (over = {}) => {
    const readSource = jest.fn(async () => ({ text: source, sha: 'v1' }));
    const saveSource = jest.fn(async () => ({}));
    const refresh = jest.fn(async () => {});
    const toast = jest.fn();
    const h = createHighlighter({ root, context: () => ({ slug: 's', path: 'n.md', sha: 'v1' }), readSource, saveSource, refresh, toast });
    const spec = {
      label: 'Extra',
      canShow: (info) => info.selStart >= 0,
      plan: (text) => ({ ok: true, text: `${text}more\n` }),
      ...over,
    };
    h.addAction(spec);
    return { h, spec, readSource, saveSource, refresh, toast };
  };
  const pick = () => {
    const strong = root.querySelector('strong').firstChild;
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(rangeOver(strong, 0, strong, 4));
  };
  const extra = (h) => [...h.element.querySelectorAll('button')].find((b) => b.textContent === 'Extra');

  test('the button shows with a selection, is hidden by canShow and does not take the selection', () => {
    const { h } = make();
    pick();
    h.inspect();
    expect(extra(h).hidden).toBe(false);
    const down = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
    extra(h).dispatchEvent(down);
    expect(down.defaultPrevented).toBe(true);
    window.getSelection().removeAllRanges();
    root.querySelector('mark').dispatchEvent(new MouseEvent('click', { bubbles: true })); // no selection
    expect(extra(h).hidden).toBe(true);
    expect(h.element.hidden).toBe(false); // Remove is still offered
  });

  test('when nothing at all is offered the popover stays hidden', () => {
    const { h } = make({ canShow: () => false });
    const code = root.querySelector('code').firstChild;
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(rangeOver(code, 0, code, 4));
    h.inspect();
    expect(h.element.hidden).toBe(true);
  });

  test('an action alone keeps the popover open where Highlight is not offered', () => {
    const { h } = make({ canShow: () => true });
    const code = root.querySelector('code').firstChild;
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(rangeOver(code, 0, code, 4));
    h.inspect();
    expect(h.element.hidden).toBe(false);
  });

  test('pressing it plans from the source, saves with the base sha and redraws', async () => {
    const { h, saveSource, refresh } = make();
    pick();
    h.inspect();
    extra(h).click();
    await tick();
    expect(saveSource).toHaveBeenCalledWith('s', 'n.md', `${source}more\n`, { baseSha: 'v1' });
    expect(refresh).toHaveBeenCalled();
  });

  test('prepare gathers input first; null (cancel) stops before anything is read or saved', async () => {
    const prepare = jest.fn(async () => null);
    const { h, readSource, saveSource } = make({ prepare });
    pick();
    h.inspect();
    extra(h).click();
    await tick();
    expect(prepare).toHaveBeenCalledWith(expect.objectContaining({ sl: '0-0' }), { slug: 's', path: 'n.md', sha: 'v1' });
    expect(readSource).not.toHaveBeenCalled();
    expect(saveSource).not.toHaveBeenCalled();
  });

  test('prepared input reaches plan, and beforeSave runs after the plan and before the save', async () => {
    const order = [];
    const prepare = jest.fn(async () => ({ id: 'X' }));
    const plan = jest.fn((text, info, got) => { order.push('plan'); return { ok: true, text: `${text}${got.id}\n`, quote: 'q' }; });
    const beforeSave = jest.fn(async () => { order.push('before'); });
    const { h, saveSource } = make({ prepare, plan, beforeSave });
    saveSource.mockImplementation(async () => { order.push('save'); return {}; });
    pick();
    h.inspect();
    extra(h).click();
    await tick();
    expect(order).toEqual(['plan', 'before', 'save']);
    expect(beforeSave).toHaveBeenCalledWith({ id: 'X' }, expect.objectContaining({ quote: 'q' }), { slug: 's', path: 'n.md', sha: 'v1' });
  });

  test('canShow is given the open note, and an error marked toasted stops without a second message', async () => {
    const canShow = jest.fn(() => true);
    const beforeSave = jest.fn(async () => { throw Object.assign(new Error('told'), { toasted: true }); });
    const { h, spec, saveSource, toast } = make({ canShow, beforeSave });
    pick();
    h.inspect();
    expect(spec.canShow).toBe(canShow);
    expect(canShow).toHaveBeenCalledWith(expect.objectContaining({ selStart: expect.any(Number) }), { slug: 's', path: 'n.md', sha: 'v1' });
    extra(h).click();
    await tick();
    expect(saveSource).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
  });

  test('a refused plan creates nothing; a stale page is refused before beforeSave', async () => {
    const beforeSave = jest.fn();
    const refused = make({ plan: () => ({ ok: false, reason: 'markup' }), beforeSave });
    pick();
    refused.h.inspect();
    extra(refused.h).click();
    await tick();
    expect(beforeSave).not.toHaveBeenCalled();
    expect(refused.saveSource).not.toHaveBeenCalled();
    expect(refused.toast).toHaveBeenCalledWith(expect.stringContaining('Could not place'), true);

    const stale = make({ beforeSave });
    stale.readSource.mockResolvedValue({ text: source, sha: 'v2' });
    pick();
    stale.h.inspect();
    extra(stale.h).click();
    await tick();
    expect(beforeSave).not.toHaveBeenCalled();
    expect(stale.toast).toHaveBeenCalledWith(expect.stringContaining('changed since this page was drawn'), true);
  });

  test('a failing step reports the action\'s own message, or the default one', async () => {
    const errors = jest.spyOn(console, 'error').mockImplementation(() => {});
    const own = make({ beforeSave: async () => { throw new Error('boom'); }, failure: 'Could not add the comment.' });
    pick();
    own.h.inspect();
    extra(own.h).click();
    await tick();
    expect(own.toast).toHaveBeenCalledWith('Could not add the comment.', true);
    expect(own.saveSource).not.toHaveBeenCalled();
    document.body.innerHTML = html;
    root = document.getElementById('note');
    const dflt = make({ beforeSave: async () => { throw new Error('boom'); } });
    pick();
    dflt.h.inspect();
    extra(dflt.h).click();
    await tick();
    expect(dflt.toast).toHaveBeenCalledWith('Could not save the highlight.', true);
    errors.mockRestore();
  });

  test('a queued save is announced and does not redraw', async () => {
    const { h, saveSource, refresh, toast } = make();
    saveSource.mockResolvedValue({ queued: true });
    pick();
    h.inspect();
    extra(h).click();
    await tick();
    expect(refresh).not.toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('Saved on this device'));
  });
});
