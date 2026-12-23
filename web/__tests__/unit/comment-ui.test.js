/**
 * The comment popup and the Comment / Attach comment actions (#363).
 */
import { jest } from '@jest/globals';
import { mintId } from '../../lib/frontmatter.js';
import { decorateComments, createCommentUi, registerCommentActions } from '../../lib/comment-ui.js';

const ID = mintId({ now: 1700000000000, random: () => new Uint8Array(10).fill(7) });
const ID2 = mintId({ now: 1700000000001, random: () => new Uint8Array(10).fill(9) });
const PATH = `a/_comments/${ID}.md`;
const FM = `---\nid: ${ID}\ntitle: "Comment: hello"\ntype: comment\nquote: "hello"\ncreated: 2026-01-01T00:00\nupdated: 2026-01-01T00:00\n---\n`;
const SOURCE = `${FM}\nfirst version\n`;

const link = (id, label, path = `a/_comments/${id}.md`) => `<a class="wikilink" href="#" data-path="${path}">${label}</a>`;
const PAGE = `
<article id="note">
  <p data-sl="0-0">say ${link(ID, 'hello')} and ${link(ID, 'again')} then ${link(ID2, 'other')} plus <a class="wikilink" href="#" data-path="b.md">plain</a></p>
  <ul><li data-sl="2-2">item ${link(ID, 'nested')}<ul><li data-sl="3-3">inner</li></ul></li></ul>
</article>
<aside id="readpane"><a class="wikilink" href="#" data-path="${PATH}">in panel</a></aside>`;

let reader;
let ui;
let api;
let ctx;
let toast;
let confirm;
let refresh;
let onChange;
let openNote;

const flush = () => jest.advanceTimersByTimeAsync(0);
const anchors = () => [...reader.querySelectorAll('a.comment')];
const pop = () => document.querySelector('.cm-pop');
const btn = (label) => [...pop().querySelectorAll('button')].find((b) => b.textContent === label);

function build(over = {}) {
  document.body.innerHTML = PAGE;
  reader = document.getElementById('note');
  decorateComments(document.body);
  ctx = { slug: 's', path: 'n.md', sha: 'v1' };
  api = {
    getNote: jest.fn(async () => ({ html: '<p data-sl="0-0">first <strong>version</strong></p>', sha: 's1' })),
    getSource: jest.fn(async (slug, path) => (path === 'n.md'
      ? { text: `say [[${ID}|hello]] and [[${ID}|again]] then [[${ID2}|other]] plus [plain](b.md)\n\n- item [[${ID}|nested]]\n  - inner\n`, sha: 'v1' }
      : { text: SOURCE, sha: 's1' })),
    saveNote: jest.fn(async () => ({ sha: 's2' })),
    deleteNote: jest.fn(async () => ({ trashed: ['x'] })),
  };
  toast = jest.fn();
  confirm = jest.fn(async () => true);
  refresh = jest.fn(async () => {});
  onChange = jest.fn();
  openNote = jest.fn();
  ui = createCommentUi({
    roots: [reader, document.getElementById('readpane')],
    reader,
    getSlug: () => 's',
    context: () => ctx,
    api,
    refresh,
    onChange,
    openNote,
    toast,
    confirm,
    ...over,
  });
}

beforeEach(() => {
  jest.useFakeTimers();
  build();
});
afterEach(() => {
  ui.destroy();
  jest.useRealTimers();
});

describe('decorateComments', () => {
  test('marks wikilinks to a comment note and leaves other links alone', () => {
    expect(anchors()).toHaveLength(4);
    const first = anchors()[0];
    expect(first.dataset.comment).toBe(ID);
    expect(first.getAttribute('aria-haspopup')).toBe('dialog');
    const plain = reader.querySelector('[data-path="b.md"]');
    expect(plain.classList.contains('comment')).toBe(false);
    expect(plain.dataset.comment).toBeUndefined();
  });

  test('ignores anchors without a path, and a container without anchors', () => {
    const c = document.createElement('div');
    c.innerHTML = '<a class="wikilink" href="#">x</a><span class="wikilink dead">y</span>';
    expect(() => decorateComments(c)).not.toThrow();
    expect(c.querySelector('.comment')).toBeNull();
  });
});

describe('opening', () => {
  test('hovering opens it after 150 ms with the rendered body, no frontmatter', async () => {
    anchors()[0].dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(149);
    expect(pop()?.hidden ?? true).toBe(true);
    await jest.advanceTimersByTimeAsync(1);
    expect(pop().hidden).toBe(false);
    expect(pop().getAttribute('role')).toBe('dialog');
    expect(pop().getAttribute('aria-label')).toBe('Comment');
    expect(api.getNote).toHaveBeenCalledWith('s', PATH);
    expect(pop().querySelector('.cm-body').innerHTML).toContain('<strong>version</strong>');
    expect(pop().textContent).not.toContain('type: comment');
  });

  test('moving away before the delay opens nothing; leaving later closes after a delay unless the pointer enters it', async () => {
    const a = anchors()[0];
    a.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(100);
    a.dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: document.body }));
    await jest.advanceTimersByTimeAsync(300);
    expect(api.getNote).not.toHaveBeenCalled();

    a.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(200);
    expect(pop().hidden).toBe(false);
    a.dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: document.body }));
    pop().dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(400);
    expect(pop().hidden).toBe(false); // the pointer is in the popup
    pop().dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: document.body }));
    await jest.advanceTimersByTimeAsync(200);
    expect(pop().hidden).toBe(true);
  });

  test('moving between the anchor and its own text nodes does not close it', async () => {
    const a = anchors()[0];
    a.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(200);
    a.dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: a }));
    pop().dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: pop() }));
    await jest.advanceTimersByTimeAsync(400);
    expect(pop().hidden).toBe(false);
  });

  test('hovering another comment replaces the first; hovering a non-comment does nothing', async () => {
    anchors()[0].dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(200);
    reader.querySelector('[data-path="b.md"]').dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    reader.querySelector('[data-path="b.md"]').dispatchEvent(new MouseEvent('mouseout', { bubbles: true }));
    anchors()[2].dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(200);
    expect(api.getNote).toHaveBeenLastCalledWith('s', `a/_comments/${ID2}.md`);
    // the same anchor again is not fetched again
    anchors()[2].dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(200);
    expect(api.getNote).toHaveBeenCalledTimes(2);
  });

  test('keyboard focus opens it without taking focus; leaving the anchor closes it', async () => {
    const a = anchors()[0];
    a.focus();
    await flush();
    expect(pop().hidden).toBe(false);
    expect(document.activeElement).toBe(a);
    a.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: document.body }));
    await jest.advanceTimersByTimeAsync(200);
    expect(pop().hidden).toBe(true);
  });

  test('focus moving from the anchor into the popup keeps it open', async () => {
    const a = anchors()[0];
    a.focus();
    await flush();
    a.dispatchEvent(new FocusEvent('focusout', { bubbles: true, relatedTarget: btn('Open') }));
    await jest.advanceTimersByTimeAsync(300);
    expect(pop().hidden).toBe(false);
  });

  test('a click opens it pinned and focuses it instead of navigating; a second click closes it', async () => {
    const a = anchors()[0];
    const click = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 });
    a.dispatchEvent(click);
    await flush();
    expect(click.defaultPrevented).toBe(true);
    expect(pop().hidden).toBe(false);
    expect(pop().contains(document.activeElement)).toBe(true);
    a.dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: document.body }));
    await jest.advanceTimersByTimeAsync(400);
    expect(pop().hidden).toBe(false); // pinned: the pointer leaving does not close it
    a.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    expect(pop().hidden).toBe(true);
  });

  test('a click after a hover pins the open popup', async () => {
    const a = anchors()[0];
    a.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(200);
    a.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    expect(pop().hidden).toBe(false);
    a.dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: document.body }));
    await jest.advanceTimersByTimeAsync(400);
    expect(pop().hidden).toBe(false);
  });

  test('a click with a modifier key, another button or on another link is left to the browser', async () => {
    const a = anchors()[0];
    for (const init of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
      const e = new MouseEvent('click', { bubbles: true, cancelable: true, ...init });
      a.dispatchEvent(e);
      expect(e.defaultPrevented).toBe(false);
    }
    const plain = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 });
    reader.querySelector('[data-path="b.md"]').dispatchEvent(plain);
    expect(plain.defaultPrevented).toBe(false);
    await flush();
    expect(api.getNote).not.toHaveBeenCalled();
  });

  test('a comment link in the note panel opens it too', async () => {
    document.querySelector('#readpane a').dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    expect(api.getNote).toHaveBeenCalledWith('s', PATH);
  });

  test('nothing opens without a notebook', async () => {
    ui.destroy();
    build({ getSlug: () => null });
    anchors()[0].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    expect(api.getNote).not.toHaveBeenCalled();
  });

  test('open(anchor) with an undecorated anchor does nothing', async () => {
    await ui.open(reader.querySelector('[data-path="b.md"]'));
    expect(api.getNote).not.toHaveBeenCalled();
  });
});

describe('closing', () => {
  const openPinned = async () => {
    anchors()[0].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
  };

  test('Escape closes it and gives focus back to the anchor', async () => {
    await openPinned();
    pop().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await flush();
    expect(pop().hidden).toBe(true);
    expect(document.activeElement).toBe(anchors()[0]);
  });

  test('Escape does not reach the rest of the page while the popup is open', async () => {
    const seen = jest.fn();
    document.addEventListener('keydown', seen);
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    expect(seen).toHaveBeenCalledTimes(1); // nothing open: the page gets it
    await openPinned();
    pop().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await flush();
    expect(seen).toHaveBeenCalledTimes(1);
    expect(pop().hidden).toBe(true);
    document.removeEventListener('keydown', seen);
  });

  test('Escape with nothing open does nothing; other keys do nothing', async () => {
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await openPinned();
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true }));
    expect(pop().hidden).toBe(false);
  });

  test('pressing outside closes it, pressing inside it or inside a dialog does not', async () => {
    await openPinned();
    pop().dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
    anchors()[0].dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
    const dialog = document.createElement('div');
    dialog.className = 'modal dialog';
    dialog.innerHTML = '<button>ok</button>';
    document.body.append(dialog);
    dialog.querySelector('button').dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
    await flush();
    expect(pop().hidden).toBe(false);
    document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
    await flush();
    expect(pop().hidden).toBe(true);
  });

  test('Tab stays inside the popup', async () => {
    await openPinned();
    const stops = [...pop().querySelectorAll('button')].filter((b) => !b.hidden);
    stops.at(-1).focus();
    const fwd = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true });
    stops.at(-1).dispatchEvent(fwd);
    expect(fwd.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(stops[0]);
    const back = new KeyboardEvent('keydown', { key: 'Tab', shiftKey: true, bubbles: true, cancelable: true });
    stops[0].dispatchEvent(back);
    expect(back.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(stops.at(-1));
    stops[1].focus();
    const mid = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true });
    stops[1].dispatchEvent(mid);
    expect(mid.defaultPrevented).toBe(false); // the browser moves inside
    pop().focus();
    const fromPop = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true });
    pop().dispatchEvent(fromPop);
    expect(fromPop.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(stops[0]);
  });

  test('Open closes it and opens the comment note', async () => {
    await openPinned();
    btn('Open').click();
    await flush();
    expect(openNote).toHaveBeenCalledWith(PATH);
    expect(pop().hidden).toBe(true);
  });

  test('a link inside the comment body navigates through openNote', async () => {
    api.getNote.mockResolvedValue({ html: '<p><a class="wikilink" href="#" data-path="b.md">to b</a> <a href="#ext">ext</a></p>' });
    await openPinned();
    const wl = pop().querySelector('a.wikilink');
    const e = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 });
    wl.dispatchEvent(e);
    expect(e.defaultPrevented).toBe(true);
    await flush();
    expect(openNote).toHaveBeenCalledWith('b.md');
    await openPinned();
    const ext = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 });
    pop().querySelector('a:not(.wikilink)').dispatchEvent(ext);
    expect(ext.defaultPrevented).toBe(false);
  });

  test('a body that arrives after the popup moved on is dropped', async () => {
    let release;
    api.getNote.mockImplementationOnce(() => new Promise((r) => { release = r; }));
    anchors()[0].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    anchors()[2].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    release({ html: '<p>late</p>' });
    await flush();
    expect(pop().querySelector('.cm-body').textContent).not.toContain('late');
  });
});

describe('when the note cannot be fetched', () => {
  test('the source body is shown as text; with neither, a message', async () => {
    api.getNote.mockRejectedValue(new Error('offline'));
    anchors()[0].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    expect(pop().querySelector('.cm-body').textContent).toContain('first version');
    expect(pop().querySelector('.cm-body').textContent).not.toContain('type: comment');
    api.getSource.mockRejectedValue(new Error('offline'));
    await ui.close();
    anchors()[2].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    expect(pop().querySelector('.cm-body').textContent).toContain('could not be loaded');
  });

  test('a fallback body is not drawn into another comment\'s popup', async () => {
    let release;
    api.getNote.mockRejectedValue(new Error('offline'));
    api.getSource.mockImplementationOnce(() => new Promise((r) => { release = r; }));
    anchors()[0].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    api.getSource.mockResolvedValue({ text: '---\nid: x\n---\nother body\n', sha: 'z' });
    anchors()[2].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    release({ text: '---\n---\nstale body\n', sha: 'q' });
    await flush();
    expect(pop().querySelector('.cm-body').textContent).not.toContain('stale');
  });
});

describe('Edit', () => {
  const openEdit = async () => {
    anchors()[0].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    btn('Edit').click();
    await flush();
  };

  test('the textarea holds the body only; saving writes the original frontmatter plus the new body with the base sha', async () => {
    await openEdit();
    const ta = pop().querySelector('textarea');
    expect(ta.value).toBe('first version\n');
    expect(ta.value).not.toContain('---');
    ta.value = 'second **version**';
    btn('Save').click();
    await flush();
    expect(api.saveNote).toHaveBeenCalledWith('s', PATH, `${FM}\nsecond **version**\n`, { baseSha: 's1' });
    expect(onChange).toHaveBeenCalled();
    expect(pop().querySelector('textarea')).toBeNull(); // back to the view
    expect(api.getNote).toHaveBeenCalledTimes(2); // redrawn from the server
  });

  test('a comment without frontmatter keeps its text as is', async () => {
    api.getSource.mockResolvedValue({ text: 'bare\n', sha: 'b1' });
    await openEdit();
    pop().querySelector('textarea').value = 'changed\n';
    btn('Save').click();
    await flush();
    expect(api.saveNote).toHaveBeenCalledWith('s', PATH, 'changed\n', { baseSha: 'b1' });
  });

  test('an emptied body keeps the frontmatter', async () => {
    await openEdit();
    pop().querySelector('textarea').value = '';
    btn('Save').click();
    await flush();
    expect(api.saveNote.mock.calls[0][2]).toBe(`${FM}\n`);
  });

  test('a conflict is announced and the popup reloads the server version; nothing is overwritten', async () => {
    await openEdit();
    pop().querySelector('textarea').value = 'mine';
    api.saveNote.mockRejectedValue(Object.assign(new Error('changed'), { status: 409 }));
    btn('Save').click();
    await flush();
    expect(api.saveNote).toHaveBeenCalledTimes(1);
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('changed since'), true);
    expect(pop().querySelector('textarea')).toBeNull();
    expect(api.getNote).toHaveBeenCalledTimes(2);
  });

  test('a 412 counts as a conflict, any other failure keeps the edit open', async () => {
    const errors = jest.spyOn(console, 'error').mockImplementation(() => {});
    await openEdit();
    pop().querySelector('textarea').value = 'mine';
    api.saveNote.mockRejectedValueOnce(Object.assign(new Error('x'), { status: 412 }));
    btn('Save').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('changed since'), true);
    btn('Edit').click();
    await flush();
    pop().querySelector('textarea').value = 'again';
    api.saveNote.mockRejectedValueOnce(new Error('network'));
    btn('Save').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith('Could not save the comment.', true);
    expect(pop().querySelector('textarea').value).toBe('again');
    errors.mockRestore();
  });

  test('a save made offline is announced', async () => {
    await openEdit();
    pop().querySelector('textarea').value = 'offline text';
    api.saveNote.mockResolvedValue({ queued: true });
    btn('Save').click();
    await flush();
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('Saved on this device'));
  });

  test('Cancel returns to the view; unsaved changes ask first and stay when declined', async () => {
    await openEdit();
    btn('Cancel').click();
    await flush();
    expect(pop().querySelector('textarea')).toBeNull();
    expect(confirm).not.toHaveBeenCalled();

    btn('Edit').click();
    await flush();
    pop().querySelector('textarea').value = 'dirty';
    confirm.mockResolvedValueOnce(false);
    btn('Cancel').click();
    await flush();
    expect(confirm).toHaveBeenCalled();
    expect(pop().querySelector('textarea').value).toBe('dirty');
    confirm.mockResolvedValueOnce(true);
    btn('Cancel').click();
    await flush();
    expect(pop().querySelector('textarea')).toBeNull();
  });

  test('Escape and an outside press ask before dropping unsaved text, and hovering elsewhere does not replace the editor', async () => {
    await openEdit();
    const ta = pop().querySelector('textarea');
    ta.value = 'dirty';
    anchors()[2].dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(300);
    expect(pop().querySelector('textarea')).toBe(ta);
    confirm.mockResolvedValueOnce(false);
    pop().dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    await flush();
    expect(pop().hidden).toBe(false);
    document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
    await flush();
    expect(confirm).toHaveBeenCalledTimes(2);
    expect(pop().hidden).toBe(true); // the default answer of the mock is yes
  });

  test('the source cannot be read: a message and the view stays', async () => {
    const errors = jest.spyOn(console, 'error').mockImplementation(() => {});
    anchors()[0].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    api.getSource.mockRejectedValue(new Error('offline'));
    btn('Edit').click();
    await flush();
    expect(toast).toHaveBeenCalledWith('Could not open the comment for editing.', true);
    expect(pop().querySelector('textarea')).toBeNull();
    errors.mockRestore();
  });

  test('leaving the editor while the source loads does not draw it into another popup', async () => {
    anchors()[0].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    let release;
    api.getSource.mockImplementationOnce(() => new Promise((r) => { release = r; }));
    btn('Edit').click();
    await flush();
    await ui.close();
    release({ text: SOURCE, sha: 's1' });
    await flush();
    expect(pop().querySelector('textarea')).toBeNull();
  });
});

describe('Remove link', () => {
  const openFor = async (i) => {
    anchors()[i].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
  };

  test('replaces the right link of that comment with its text, keeps the comment note, and redraws', async () => {
    await openFor(1); // "again", the second link of this comment in the paragraph
    btn('Remove link').click();
    await flush();
    expect(api.saveNote).toHaveBeenCalledTimes(1);
    expect(api.saveNote.mock.calls[0][0]).toBe('s');
    expect(api.saveNote.mock.calls[0][1]).toBe('n.md');
    expect(api.saveNote.mock.calls[0][2]).toContain(`say [[${ID}|hello]] and again then [[${ID2}|other]]`);
    expect(api.saveNote.mock.calls[0][3]).toEqual({ baseSha: 'v1' });
    expect(api.deleteNote).not.toHaveBeenCalled();
    expect(refresh).toHaveBeenCalled();
    expect(onChange).toHaveBeenCalled();
    expect(pop().hidden).toBe(true);
  });

  test('a link in a list item counts only its own block\'s links', async () => {
    await openFor(3); // "nested"
    btn('Remove link').click();
    await flush();
    expect(api.saveNote.mock.calls[0][2]).toContain('- item nested\n');
  });

  test('is not offered where the note cannot be edited, outside the reader or for a block without a source tag', async () => {
    ctx = null;
    await openFor(0);
    expect(btn('Remove link').hidden).toBe(true);
    await ui.close();
    ctx = { slug: 's', path: 'n.md', sha: 'v1' };
    document.querySelector('#readpane a').dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
    expect(btn('Remove link').hidden).toBe(true);
    await ui.close();
    reader.querySelector('p').removeAttribute('data-sl');
    await openFor(0);
    expect(btn('Remove link').hidden).toBe(true);
  });

  test('a changed page is refused: stale version, unsynced text, a text that no longer matches', async () => {
    await openFor(0);
    api.getSource.mockResolvedValue({ text: 'x', sha: 'v2' });
    btn('Remove link').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('changed since this page was drawn'), true);
    api.getSource.mockResolvedValue({ text: 'x', sha: 'v1', local: true });
    btn('Remove link').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('changed since this page was drawn'), true);
    api.getSource.mockResolvedValue({ text: `only [[${ID}|hello]] here\n`, sha: 'v1' });
    btn('Remove link').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('Could not remove'), true);
    expect(api.saveNote).not.toHaveBeenCalled();
  });

  test('a failing save reports an error; a queued one is only announced', async () => {
    const errors = jest.spyOn(console, 'error').mockImplementation(() => {});
    await openFor(0);
    api.saveNote.mockRejectedValueOnce(new Error('boom'));
    btn('Remove link').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith('Could not remove the link.', true);
    api.saveNote.mockResolvedValueOnce({ queued: true });
    btn('Remove link').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('Saved on this device'));
    expect(refresh).not.toHaveBeenCalled();
    errors.mockRestore();
  });
});

describe('Delete comment', () => {
  const openFor = async (i = 0) => {
    anchors()[i].dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await flush();
  };

  test('asks (naming how many links it has here), then moves it to the trash and redraws', async () => {
    await openFor();
    btn('Delete comment').click();
    await flush();
    const asked = confirm.mock.calls[0][0];
    expect(asked.danger).toBe(true);
    expect(asked.message).toContain('3 links');
    expect(api.deleteNote).toHaveBeenCalledWith('s', PATH);
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('trash'));
    expect(refresh).toHaveBeenCalled();
    expect(onChange).toHaveBeenCalled();
    expect(pop().hidden).toBe(true);
  });

  test('one link is named in the singular, none by its own text', async () => {
    await openFor(2);
    btn('Delete comment').click();
    await flush();
    expect(confirm.mock.calls[0][0].message).toContain('1 link ');
  });

  test('declining deletes nothing; a failure reports an error; a queued delete is announced', async () => {
    const errors = jest.spyOn(console, 'error').mockImplementation(() => {});
    await openFor();
    confirm.mockResolvedValueOnce(false);
    btn('Delete comment').click();
    await flush();
    expect(api.deleteNote).not.toHaveBeenCalled();
    api.deleteNote.mockRejectedValueOnce(new Error('boom'));
    btn('Delete comment').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith('Could not delete the comment.', true);
    api.deleteNote.mockResolvedValueOnce({ queued: true });
    btn('Delete comment').click();
    await flush();
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('Saved on this device'));
    errors.mockRestore();
  });
});

describe('Comment and Attach comment actions', () => {
  const SRC = 'a **bold** and plain words here\n';
  let hl;
  let actions;
  let deps;
  let order;

  const info = (over = {}) => ({
    sl: '0-0',
    rendered: 'a bold and plain words here',
    skip: Array(27).fill(false),
    link: Array(27).fill(false),
    selStart: 11,
    selEnd: 16,
    ...over,
  });
  const ctx2 = { slug: 's', path: 'dir/note.md', sha: 'v1' };

  beforeEach(() => {
    order = [];
    hl = { addAction: jest.fn((spec) => { order.push(spec); }) };
    deps = {
      api: {
        createNote: jest.fn(async () => ({ sha: 'n1' })),
        lockStatus: jest.fn(async () => ({ locked: false })),
        listComments: jest.fn(async () => [
          { path: 'x/_comments/L.md', id: ID2, title: 'Comment: linked', linkedFrom: ['q.md'], orphan: false },
          { path: `x/_comments/${ID}.md`, id: ID, title: 'Comment: lonely', linkedFrom: [], orphan: true },
        ]),
      },
      toast,
      dialog: jest.fn(),
      mint: () => ID,
    };
    registerCommentActions(hl, deps);
    actions = Object.fromEntries(order.map((s) => [s.label, s]));
  });

  test('both buttons are added to the highlight popover', () => {
    expect(Object.keys(actions)).toEqual(['Comment', 'Attach comment']);
  });

  test('canShow: selected plain text outside code, marks and links, on a note that is not locked', async () => {
    expect(actions.Comment.canShow(info(), ctx2)).toBe(false); // the lock status is not known yet
    await flush();
    expect(deps.api.lockStatus).toHaveBeenCalledWith('s', 'dir/note.md');
    for (const a of Object.values(actions)) {
      expect(a.canShow(info(), ctx2)).toBe(true);
      expect(a.canShow(info({ selStart: -1 }), ctx2)).toBe(false);
      expect(a.canShow(info({ skip: Array(27).fill(true) }), ctx2)).toBe(false);
      expect(a.canShow(info({ link: Array(27).fill(true) }), ctx2)).toBe(false);
      expect(a.canShow(info({ selStart: 1, selEnd: 2 }), ctx2)).toBe(false); // only a space
      expect(a.canShow(info(), null)).toBe(false); // a note that cannot be edited here
    }
    expect(deps.api.lockStatus).toHaveBeenCalledTimes(1);
  });

  describe('a note under a content lock gets no comments (#363)', () => {
    const LOCKED = 'Comments are not available on locked notes.';
    const lockedDeps = () => {
      deps.api.lockStatus.mockResolvedValue({ locked: true, unlocked: true }); // opened by this session: still locked
    };

    test('the buttons stay hidden, whether or not the session has opened the lock', async () => {
      lockedDeps();
      const hl2 = { addAction: jest.fn(), inspect: jest.fn() };
      registerCommentActions(hl2, deps);
      const specs = hl2.addAction.mock.calls.map((c) => c[0]);
      for (const a of specs) expect(a.canShow(info(), ctx2)).toBe(false);
      await flush();
      for (const a of specs) expect(a.canShow(info(), ctx2)).toBe(false);
      expect(hl2.inspect).not.toHaveBeenCalled();
    });

    test('the popover is drawn again when the status turns out to allow comments', async () => {
      const hl2 = { addAction: jest.fn(), inspect: jest.fn() };
      registerCommentActions(hl2, deps);
      const spec = hl2.addAction.mock.calls[0][0];
      expect(spec.canShow(info(), ctx2)).toBe(false);
      await flush();
      expect(hl2.inspect).toHaveBeenCalledTimes(1);
    });

    test('the status is asked again once it is old, so a lock set meanwhile is noticed', async () => {
      let t = 1000;
      const hl2 = { addAction: jest.fn() };
      registerCommentActions(hl2, { ...deps, now: () => t });
      const spec = hl2.addAction.mock.calls[0][0];
      spec.canShow(info(), ctx2);
      await flush();
      expect(spec.canShow(info(), ctx2)).toBe(true);
      deps.api.lockStatus.mockResolvedValue({ locked: true });
      t += 10_001;
      expect(spec.canShow(info(), ctx2)).toBe(false); // old: not shown until the new answer is in
      await flush();
      expect(spec.canShow(info(), ctx2)).toBe(false);
      expect(deps.api.lockStatus).toHaveBeenCalledTimes(2);
    });

    test('Comment and Attach comment refuse at the moment of use, with a message and no dialog', async () => {
      lockedDeps();
      expect(await actions.Comment.prepare(info(), ctx2)).toBeNull();
      expect(toast).toHaveBeenLastCalledWith(LOCKED, true);
      expect(await actions['Attach comment'].prepare(info(), ctx2)).toBeNull();
      expect(deps.dialog).not.toHaveBeenCalled();
      expect(deps.api.listComments).not.toHaveBeenCalled();
    });

    test('a lock set while the dialog was open stops the save: nothing is created, the user is told once', async () => {
      lockedDeps();
      const given = { id: ID, body: 'secret words' };
      const r = actions.Comment.plan(SRC, info(), given);
      await expect(actions.Comment.beforeSave(given, r, ctx2)).rejects.toMatchObject({ toasted: true });
      expect(deps.api.createNote).not.toHaveBeenCalled();
      expect(toast).toHaveBeenCalledWith(LOCKED, true);
      await expect(actions['Attach comment'].beforeSave({ id: ID2 }, r, ctx2)).rejects.toMatchObject({ toasted: true });
    });

    test('a status that cannot be read counts as locked while online and as open while offline', async () => {
      const errors = jest.spyOn(console, 'error').mockImplementation(() => {});
      deps.api.lockStatus.mockRejectedValue(new Error('down'));
      expect(await actions.Comment.prepare(info(), ctx2)).toBeNull();
      expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('Could not check whether this note is locked'), true);
      expect(deps.api.createNote).not.toHaveBeenCalled();

      const hl2 = { addAction: jest.fn() };
      registerCommentActions(hl2, { ...deps, online: () => false, dialog: jest.fn(async () => ({ body: 'x' })) });
      const offline = hl2.addAction.mock.calls[0][0];
      expect(await offline.prepare(info(), ctx2)).toMatchObject({ body: 'x' });
      errors.mockRestore();
    });
  });

  test('Comment: the dialog asks for the text; cancelling creates nothing', async () => {
    deps.dialog.mockResolvedValue(null);
    expect(await actions.Comment.prepare(info(), ctx2)).toBeNull();
    const o = deps.dialog.mock.calls[0][0];
    expect(o.title).toBe('Comment');
    expect(o.message).toContain('plain');
    expect(o.fields[0]).toMatchObject({ name: 'body', type: 'textarea' });
    expect(o.validate({ body: '  ' })).toMatch(/Write a comment/);
    expect(o.validate({ body: 'x' })).toBeNull();
    expect(deps.api.createNote).not.toHaveBeenCalled();
  });

  test('Comment: a long quote is shortened in the dialog message', async () => {
    deps.dialog.mockResolvedValue(null);
    const long = 'w'.repeat(300);
    await actions.Comment.prepare(info({ rendered: long, selStart: 0, selEnd: 300 }), ctx2);
    expect(deps.dialog.mock.calls[0][0].message.length).toBeLessThan(120);
  });

  test('Comment: the given text and a fresh id are handed on', async () => {
    deps.dialog.mockResolvedValue({ body: 'my note' });
    expect(await actions.Comment.prepare(info(), ctx2)).toEqual({ id: ID, body: 'my note' });
  });

  test('Comment: plans the link and creates the comment note next to the note, before the link is written', async () => {
    const given = { id: ID, body: 'my note' };
    const r = actions.Comment.plan(SRC, info(), given);
    expect(r.ok).toBe(true);
    expect(r.text).toBe(`a **bold** and [[${ID}|plain]] words here\n`);
    await actions.Comment.beforeSave(given, r, ctx2);
    const [slug, path, text] = deps.api.createNote.mock.calls[0];
    expect([slug, path]).toEqual(['s', `dir/_comments/${ID}.md`]);
    expect(text).toContain(`id: ${ID}`);
    expect(text).toContain('type: comment');
    expect(text).toContain('quote: plain');
    expect(text.endsWith('\nmy note\n')).toBe(true);
    expect(actions.Comment.failure).toBe('Could not add the comment.');
  });

  test('Comment: a selection that cannot be linked is refused by the plan', () => {
    const r = actions.Comment.plan('a **bold** and plain words here\n', info({ selStart: 0, selEnd: 8 }), { id: ID, body: 'x' });
    expect(r.ok).toBe(false);
    const inLink = actions.Comment.plan(SRC, info({ link: Array(27).fill(true) }), { id: ID, body: 'x' });
    expect(inLink.ok).toBe(false);
  });

  test('Attach: lists orphans first and hands the chosen id on', async () => {
    deps.dialog.mockResolvedValue({ id: ID });
    expect(await actions['Attach comment'].prepare(info(), ctx2)).toEqual({ id: ID });
    const field = deps.dialog.mock.calls[0][0].fields[0];
    expect(field).toMatchObject({ name: 'id', type: 'select' });
    expect(field.options.map((o) => o.value)).toEqual([ID, ID2]);
    expect(field.options[0].label).toContain('lonely');
    expect(field.options[0].label).toContain('not linked');
    expect(field.options[1].label).not.toContain('not linked');
  });

  test('Attach: ties of the same kind are in path order; cancel gives null', async () => {
    deps.api.listComments.mockResolvedValue([
      { path: 'b/_comments/2.md', id: 'B', title: 'Comment: b', linkedFrom: [], orphan: true },
      { path: 'a/_comments/1.md', id: 'A', title: 'Comment: a', linkedFrom: [], orphan: true },
    ]);
    deps.dialog.mockResolvedValue(null);
    expect(await actions['Attach comment'].prepare(info(), ctx2)).toBeNull();
    expect(deps.dialog.mock.calls[0][0].fields[0].options.map((o) => o.value)).toEqual(['A', 'B']);
  });

  test('Attach: no comments or a failing list is a message, not a dialog', async () => {
    const errors = jest.spyOn(console, 'error').mockImplementation(() => {});
    deps.api.listComments.mockResolvedValue([]);
    expect(await actions['Attach comment'].prepare(info(), ctx2)).toBeNull();
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('no comments'));
    deps.api.listComments.mockRejectedValue(new Error('offline'));
    expect(await actions['Attach comment'].prepare(info(), ctx2)).toBeNull();
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining('Could not load'), true);
    expect(deps.dialog).not.toHaveBeenCalled();
    errors.mockRestore();
  });

  test('Attach: only the link is written; no note is created', async () => {
    const r = actions['Attach comment'].plan(SRC, info(), { id: ID2 });
    expect(r.ok).toBe(true);
    expect(r.text).toContain(`[[${ID2}|plain]]`);
    await actions['Attach comment'].beforeSave({ id: ID2 }, r, ctx2); // only the lock check
    expect(deps.api.createNote).not.toHaveBeenCalled();
    expect(actions['Attach comment'].failure).toBe('Could not attach the comment.');
  });

  test('the default dialog is the shared form dialog', async () => {
    const hl2 = { addAction: jest.fn() };
    registerCommentActions(hl2, { api: deps.api, toast });
    expect(hl2.addAction).toHaveBeenCalledTimes(2);
    const spec = hl2.addAction.mock.calls[0][0];
    const pending = spec.prepare(info(), ctx2);
    await flush();
    const dlg = document.querySelector('.dialog');
    expect(dlg).not.toBeNull();
    dlg.querySelector('textarea').value = 'typed';
    dlg.querySelector('form').dispatchEvent(new Event('submit', { cancelable: true }));
    const got = await pending;
    expect(got.body).toBe('typed');
    expect(typeof got.id).toBe('string');
    expect(got.id).toHaveLength(28); // minted with the default id generator
  });
});

describe('edges', () => {
  const click = (a) => a.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));

  test('works with only the required options (defaults for the rest)', async () => {
    ui.destroy();
    build({ confirm: undefined, win: undefined, doc: undefined, onChange: undefined, reader: undefined });
    click(anchors()[0]);
    await flush();
    btn('Delete comment').click();
    await flush();
    expect(document.querySelector('.dialog')).not.toBeNull(); // the shared confirm dialog
    expect(document.querySelector('.dialog').textContent).toContain('3 links');
    document.querySelector('.dialog button[type="button"]').click(); // Cancel
    await flush();
    expect(api.deleteNote).not.toHaveBeenCalled();
    btn('Edit').click();
    await flush();
    btn('Save').click(); // the default onChange is a no-op
    await flush();
    expect(api.saveNote).toHaveBeenCalledTimes(1);
  });

  test('a comment without html is an empty body', async () => {
    api.getNote.mockResolvedValue({});
    click(anchors()[0]);
    await flush();
    expect(pop().querySelector('.cm-body').textContent).toBe('');
  });

  test('a failed fallback after the popup moved on is ignored', async () => {
    let fail;
    api.getNote.mockRejectedValue(new Error('offline'));
    api.getSource.mockImplementationOnce(() => new Promise((_, rej) => { fail = rej; }));
    click(anchors()[0]);
    await flush();
    api.getSource.mockResolvedValue({ text: 'second\n', sha: 'x' });
    click(anchors()[2]);
    await flush();
    fail(new Error('late'));
    await flush();
    expect(pop().querySelector('.cm-body').textContent).toBe('second');
  });

  test('a save that finishes after the popup was closed does not redraw it', async () => {
    click(anchors()[0]);
    await flush();
    btn('Edit').click();
    await flush();
    pop().querySelector('textarea').value = 'x';
    let done;
    api.saveNote.mockImplementationOnce(() => new Promise((r) => { done = r; }));
    btn('Save').click();
    await flush();
    await ui.close();
    const before = api.getNote.mock.calls.length;
    done({ sha: 'z' });
    await flush();
    expect(api.getNote.mock.calls.length).toBe(before);
  });

  test('Remove link does nothing once the note is no longer editable', async () => {
    click(anchors()[0]);
    await flush();
    ctx = null;
    btn('Remove link').click();
    await flush();
    expect(api.getSource).not.toHaveBeenCalledWith('s', 'n.md');
    expect(toast).not.toHaveBeenCalled();
  });

  test('focusing the anchor that is already open keeps it as it is', async () => {
    const a = anchors()[0];
    a.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }));
    await jest.advanceTimersByTimeAsync(200);
    a.focus();
    await flush();
    expect(api.getNote).toHaveBeenCalledTimes(1);
    expect(pop().hidden).toBe(false);
  });

  test('a click on another comment while an edit has unsaved text asks and stays when declined', async () => {
    click(anchors()[0]);
    await flush();
    btn('Edit').click();
    await flush();
    pop().querySelector('textarea').value = 'dirty';
    confirm.mockResolvedValueOnce(false);
    click(anchors()[2]);
    await flush();
    expect(pop().querySelector('textarea').value).toBe('dirty');
    expect(api.getNote).toHaveBeenCalledTimes(1);
  });

  test('a comment keeps CRLF line ends and a title-less comment is listed by its id', async () => {
    api.getSource.mockResolvedValue({ text: '---\r\nid: x\r\n---\r\n\r\nline\r\n', sha: 'c1' });
    click(anchors()[0]);
    await flush();
    btn('Edit').click();
    await flush();
    pop().querySelector('textarea').value = 'one\ntwo';
    btn('Save').click();
    await flush();
    expect(api.saveNote.mock.calls[0][2]).toBe('---\r\nid: x\r\n---\r\n\r\none\r\ntwo\r\n');

    const added = [];
    registerCommentActions({ addAction: (s) => added.push(s) }, {
      api: { listComments: async () => [{ path: 'p.md', id: ID, orphan: false }], lockStatus: async () => ({ locked: false }) },
      toast,
      dialog: jest.fn(async () => null),
    });
    await added[1].prepare({}, { slug: 's' });
    expect(added).toHaveLength(2);
  });
});
