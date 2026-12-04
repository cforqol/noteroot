import { jest } from '@jest/globals';
import { renderTopbarSettings } from '../../lib/topbar-settings.js';
import { TOPBAR_ITEMS, getTopbarLayout, setTopbarLayout } from '../../lib/prefs.js';

const DEFAULT_IDS = TOPBAR_ITEMS.map((i) => i.id);

describe('renderTopbarSettings (#82, #167)', () => {
  let box;
  let changed;
  const rows = () => [...box.querySelectorAll('.topbar-row')];
  const rowIds = () => rows().map((r) => r.dataset.id);
  const row = (id) => box.querySelector(`.topbar-row[data-id="${id}"]`);

  beforeEach(() => {
    window.localStorage.clear();
    box = document.createElement('div');
    document.body.replaceChildren(box);
    changed = jest.fn();
    window.addEventListener('nr:topbar-layout', changed);
    renderTopbarSettings(box);
  });
  afterEach(() => window.removeEventListener('nr:topbar-layout', changed));

  test('lists every item with its icon and name, in the saved order', () => {
    expect(rowIds()).toEqual(DEFAULT_IDS);
    expect(row('theme').textContent).toContain('Theme');
    expect(row('theme').textContent).toContain('◐');
  });

  test('renders the saved order and visibility', () => {
    setTopbarLayout({ order: [...DEFAULT_IDS].reverse(), hidden: ['help'] });
    renderTopbarSettings(box);
    expect(rowIds()).toEqual([...DEFAULT_IDS].reverse());
    expect(row('help').querySelector('input[type=checkbox]').checked).toBe(false);
    expect(row('theme').querySelector('input[type=checkbox]').checked).toBe(true);
  });

  test('toggling visibility persists, applies immediately and re-renders', () => {
    const cb = row('help').querySelector('input[type=checkbox]');
    cb.checked = false;
    cb.dispatchEvent(new Event('change'));
    expect(getTopbarLayout().hidden).toEqual(['help']);
    expect(changed).toHaveBeenCalledTimes(1);
    expect(row('help').querySelector('input[type=checkbox]').checked).toBe(false);
  });

  test('a non-hideable item has a disabled, checked toggle', () => {
    const cb = row('settings').querySelector('input[type=checkbox]');
    expect(cb.disabled).toBe(true);
    expect(cb.checked).toBe(true);
  });

  test('move buttons reorder and persist; the ends are disabled', () => {
    row('theme').querySelector('.topbar-up').click();
    const order = DEFAULT_IDS.slice();
    const i = order.indexOf('theme');
    [order[i - 1], order[i]] = [order[i], order[i - 1]];
    expect(getTopbarLayout().order).toEqual(order);
    expect(rowIds()).toEqual(order);
    expect(changed).toHaveBeenCalledTimes(1);
    row('theme').querySelector('.topbar-down').click();
    expect(rowIds()).toEqual(DEFAULT_IDS);
    expect(rows()[0].querySelector('.topbar-up').disabled).toBe(true);
    expect(rows().at(-1).querySelector('.topbar-down').disabled).toBe(true);
  });

  test('Alt+Arrow on a row moves it and keeps focus on it', () => {
    row('theme').focus();
    row('theme').dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', altKey: true, bubbles: true }));
    const order = DEFAULT_IDS.slice();
    const i = order.indexOf('theme');
    [order[i], order[i + 1]] = [order[i + 1], order[i]];
    expect(rowIds()).toEqual(order);
    expect(document.activeElement).toBe(row('theme'));
    row('theme').dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', altKey: true, bubbles: true }));
    expect(rowIds()).toEqual(DEFAULT_IDS);
  });

  test('plain arrows and moving past an end do nothing', () => {
    row('theme').dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }));
    rows()[0].dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', altKey: true, bubbles: true }));
    expect(rowIds()).toEqual(DEFAULT_IDS);
    expect(changed).not.toHaveBeenCalled();
  });

  test('drag and drop moves a row before its target', () => {
    const dt = { setData() {}, effectAllowed: '' };
    row('help').dispatchEvent(Object.assign(new Event('dragstart', { bubbles: true }), { dataTransfer: dt }));
    const target = row('theme');
    const over = new Event('dragover', { bubbles: true, cancelable: true });
    target.dispatchEvent(over);
    expect(over.defaultPrevented).toBe(true);
    target.dispatchEvent(new Event('drop', { bubbles: true, cancelable: true }));
    const order = DEFAULT_IDS.filter((id) => id !== 'help');
    order.splice(order.indexOf('theme'), 0, 'help');
    expect(getTopbarLayout().order).toEqual(order);
    expect(changed).toHaveBeenCalledTimes(1);
  });

  test('dropping on itself or without a drag in progress changes nothing', () => {
    row('help').dispatchEvent(new Event('drop', { bubbles: true, cancelable: true }));
    row('help').dispatchEvent(Object.assign(new Event('dragstart', { bubbles: true }), { dataTransfer: null }));
    row('help').dispatchEvent(new Event('drop', { bubbles: true, cancelable: true }));
    row('help').dispatchEvent(new Event('dragend', { bubbles: true }));
    row('theme').dispatchEvent(new Event('drop', { bubbles: true, cancelable: true }));
    expect(changed).not.toHaveBeenCalled();
  });

  test('Reset to default restores order and visibility', () => {
    setTopbarLayout({ order: [...DEFAULT_IDS].reverse(), hidden: ['help'] });
    renderTopbarSettings(box);
    box.querySelector('.topbar-reset').click();
    expect(rowIds()).toEqual(DEFAULT_IDS);
    expect(getTopbarLayout()).toEqual({ order: DEFAULT_IDS, hidden: [] });
    expect(window.localStorage.getItem('nr.topbarLayout')).toBeNull();
    expect(changed).toHaveBeenCalledTimes(1);
  });
});
