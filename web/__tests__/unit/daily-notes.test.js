import { jest } from '@jest/globals';
import { renderDailyNotes, dailyNoteLabel } from '../../lib/daily-notes.js';

let el;
beforeEach(() => {
  document.body.innerHTML = '<div id="d"></div>';
  el = document.getElementById('d');
});

const note = (day, extra = {}) => ({ name: `${day}.md`, path: `daily/${day}.md`, modTime: 1000, ...extra });

describe('dailyNoteLabel', () => {
  test('drops the folder prefix and the .md suffix', () => {
    expect(dailyNoteLabel('daily/2026-12-03.md', 'daily')).toBe('2026-12-03');
    expect(dailyNoteLabel('journal/a/b.md', 'journal')).toBe('a/b');
  });
});

describe('renderDailyNotes', () => {
  const base = { folder: 'daily' };

  test('renders one item per note with a link and the label', () => {
    renderDailyNotes(el, [note('2026-12-03'), note('2026-12-02')], base);
    const items = [...el.querySelectorAll('.daily-note-item')];
    expect(items.map((i) => i.querySelector('.daily-note-link').textContent)).toEqual(['2026-12-03', '2026-12-02']);
    expect(items[0].querySelector('.daily-note-link').title).toBe('daily/2026-12-03.md');
    expect(items[0].dataset.path).toBe('daily/2026-12-03.md');
  });

  test('shows the hint when there are no notes', () => {
    renderDailyNotes(el, [], base);
    expect(el.querySelector('.daily-note-item')).toBeNull();
    expect(el.textContent).toMatch(/No daily notes yet/);
  });

  test('marks the open note active', () => {
    renderDailyNotes(el, [note('a'), note('b')], { ...base, current: 'daily/b.md' });
    expect([...el.querySelectorAll('.daily-note-item')].map((i) => i.classList.contains('active'))).toEqual([false, true]);
  });

  test('clicking the link opens the note and cancels navigation', () => {
    const onOpen = jest.fn();
    renderDailyNotes(el, [note('a')], { ...base, onOpen });
    const ev = new MouseEvent('click', { bubbles: true, cancelable: true });
    el.querySelector('.daily-note-link').dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ path: 'daily/a.md' }));
  });

  test('works without any callbacks', () => {
    renderDailyNotes(el, [note('a')], base);
    el.querySelector('.daily-note-link').click();
    el.querySelector('.daily-note-item').dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
    el.querySelector('.row-menu').click();
  });

  describe('offline cache dot (same states as the tree, #143)', () => {
    const ts = (m) => new Map(Object.entries(m));
    test('omitted when no cache data is given', () => {
      renderDailyNotes(el, [note('a')], base);
      expect(el.querySelector('.cache-dot')).toBeNull();
    });

    test('uncached, fresh and stale, placed before the label', () => {
      renderDailyNotes(el, [note('a'), note('b'), note('c')], {
        ...base,
        cacheTimestamps: ts({ 'daily/b.md': 2_000_000, 'daily/c.md': 500 }),
      });
      const classes = [...el.querySelectorAll('.daily-note-item')].map((i) => i.querySelector('.cache-dot').className);
      expect(classes).toEqual(['cache-dot cache-uncached', 'cache-dot cache-fresh', 'cache-dot cache-stale']);
      const first = el.querySelector('.daily-note-item');
      expect(first.querySelector('.cache-dot').nextElementSibling.className).toBe('daily-note-link');
      expect(first.querySelector('.cache-dot').title).toBe('Not available offline');
      expect(first.querySelector('.cache-dot').getAttribute('aria-hidden')).toBe('true');
    });
  });

  describe('actions menu (#143)', () => {
    test('the ⋯ button opens the node menu at the button, without opening the note', () => {
      const onMenu = jest.fn();
      const onOpen = jest.fn();
      renderDailyNotes(el, [note('a')], { ...base, onMenu, onOpen });
      const btn = el.querySelector('.row-menu');
      expect(btn.getAttribute('aria-label')).toBe('Actions for a');
      btn.getBoundingClientRect = () => ({ left: 10, bottom: 20 });
      btn.click();
      expect(onMenu).toHaveBeenCalledWith(expect.objectContaining({ path: 'daily/a.md', isDir: false }), 10, 20);
      expect(onOpen).not.toHaveBeenCalled();
    });

    test('right-click opens the same menu at the pointer', () => {
      const onMenu = jest.fn();
      renderDailyNotes(el, [note('a')], { ...base, onMenu });
      const ev = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 5, clientY: 6 });
      el.querySelector('.daily-note-item').dispatchEvent(ev);
      expect(ev.defaultPrevented).toBe(true);
      expect(onMenu).toHaveBeenCalledWith(expect.objectContaining({ path: 'daily/a.md' }), 5, 6);
    });
  });

  test('a note without a name uses its label for the menu', () => {
    const onMenu = jest.fn();
    renderDailyNotes(el, [{ path: 'daily/x.md' }], { ...base, onMenu });
    el.querySelector('.daily-note-item').dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
    expect(onMenu).toHaveBeenCalledWith(expect.objectContaining({ name: 'x', path: 'daily/x.md', isDir: false }), 0, 0);
  });

  test('re-rendering replaces the previous content', () => {
    renderDailyNotes(el, [note('a'), note('b')], base);
    renderDailyNotes(el, [note('c')], base);
    expect(el.querySelectorAll('.daily-note-item')).toHaveLength(1);
  });
});
