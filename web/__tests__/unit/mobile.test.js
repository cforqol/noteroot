import { jest } from '@jest/globals';
import { debounce, noteActionItems, renderSearchResults } from '../../lib/mobile.js';

describe('noteActionItems', () => {
  test('lists copy, history and edit, each calling its handler', () => {
    const h = { copy: jest.fn(), history: jest.fn(), edit: jest.fn() };
    const items = noteActionItems(h);
    expect(items.map((i) => i.label)).toEqual(['Copy', 'History', 'Edit']);
    expect(items.map((i) => i.icon)).toEqual(['copy', 'clock-rotate-left', 'pen']);
    items.forEach((i) => i.onSelect());
    expect(h.copy).toHaveBeenCalledTimes(1);
    expect(h.history).toHaveBeenCalledTimes(1);
    expect(h.edit).toHaveBeenCalledTimes(1);
  });

  test('Copy and Edit are left out when the caller shows them as buttons (#403)', () => {
    const items = noteActionItems({ history() {}, autoscroll: { running: false, toggle() {} } });
    expect(items.map((i) => i.label)).toEqual(['History', 'Scroll']);
  });

  test('offers Scroll or Stop scrolling between History and Edit when auto-scroll is wired (#299)', () => {
    const toggle = jest.fn();
    const idle = noteActionItems({ copy() {}, history() {}, edit() {}, autoscroll: { running: false, toggle } });
    expect(idle.map((i) => i.label)).toEqual(['Copy', 'History', 'Scroll', 'Edit']);
    expect(idle[2].icon).toBe('play');
    idle[2].onSelect();
    expect(toggle).toHaveBeenCalledTimes(1);
    const busy = noteActionItems({ copy() {}, history() {}, edit() {}, autoscroll: { running: true, toggle } });
    expect(busy[2].label).toBe('Stop scrolling');
    expect(busy[2].icon).toBe('pause');
  });
});

describe('renderSearchResults', () => {
  const hits = [
    { path: 'a.md', title: 'Alpha', snippet: 'x <b>hit</b>' },
    { path: 'b.md', title: '', snippet: '' },
  ];
  test('renders one button per hit and picks the path on click', () => {
    const box = document.createElement('div');
    const pick = jest.fn();
    renderSearchResults(box, hits, 'q', pick);
    const btns = box.querySelectorAll('button.hit');
    expect(btns).toHaveLength(2);
    expect(btns[0].querySelector('.hit-snippet b').textContent).toBe('hit');
    expect(btns[1].querySelector('.hit-title').textContent).toBe('b.md');
    btns[1].click();
    expect(pick).toHaveBeenCalledWith('b.md');
  });
  test('shows an empty message when nothing matches', () => {
    const box = document.createElement('div');
    renderSearchResults(box, [], 'zzz', jest.fn());
    expect(box.textContent).toContain('No matches for “zzz”');
  });
  test('clears the box for an empty query', () => {
    const box = document.createElement('div');
    box.textContent = 'old';
    renderSearchResults(box, null, '', jest.fn());
    expect(box.textContent).toBe('');
  });
});

describe('debounce', () => {
  test('fires once with the last arguments', () => {
    jest.useFakeTimers();
    const fn = jest.fn();
    const d = debounce(fn, 100);
    d('a'); d('b');
    jest.advanceTimersByTime(99);
    expect(fn).not.toHaveBeenCalled();
    jest.advanceTimersByTime(1);
    expect(fn).toHaveBeenCalledTimes(1);
    expect(fn).toHaveBeenCalledWith('b');
    jest.useRealTimers();
  });
});
