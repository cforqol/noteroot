import { jest } from '@jest/globals';
import {
  HIDDEN_CLASS,
  hideableSections,
  normalizeHidden,
  applySidebarVisibility,
  renderSidebarVisibility,
} from '../../lib/sidebar-visibility.js';
import { SIDEBAR_SECTION_INFO, SIDEBAR_SECTIONS, getSidebarHidden, setSidebarHidden } from '../../lib/prefs.js';

const REG = [
  { id: 'daily-notes', label: 'Daily Notes' },
  { id: 'tags', label: 'Tags' },
  { id: 'trash', label: 'Trash', pinned: true },
];

describe('registry (#277)', () => {
  test('SIDEBAR_SECTIONS is derived from the registry, trash is pinned', () => {
    expect(SIDEBAR_SECTIONS).toEqual(SIDEBAR_SECTION_INFO.map((s) => s.id));
    expect(SIDEBAR_SECTION_INFO.find((s) => s.id === 'trash').pinned).toBe(true);
    expect(SIDEBAR_SECTION_INFO.filter((s) => s.pinned).map((s) => s.id)).toEqual(['trash']);
  });

  test('hideableSections leaves out pinned sections', () => {
    expect(hideableSections(REG).map((s) => s.id)).toEqual(['daily-notes', 'tags']);
  });
});

describe('normalizeHidden', () => {
  test('drops unknown ids, pinned ids and duplicates', () => {
    expect(normalizeHidden(['tags', 'tags', 'gone', 'trash'], REG)).toEqual(['tags']);
  });
  test('tolerates garbage', () => {
    expect(normalizeHidden(null, REG)).toEqual([]);
    expect(normalizeHidden('tags', REG)).toEqual([]);
    expect(normalizeHidden([1, {}, null], REG)).toEqual([]);
  });
});

describe('applySidebarVisibility', () => {
  let root;
  beforeEach(() => {
    root = document.createElement('div');
    root.innerHTML = REG.map((s) => `<div data-sidebar-section="${s.id}" hidden></div>`).join('');
    document.body.replaceChildren(root);
  });
  const off = (id) => root.querySelector(`[data-sidebar-section="${id}"]`).classList.contains(HIDDEN_CLASS);

  test('hides the named sections and never the trash', () => {
    applySidebarVisibility(root, ['tags', 'trash'], REG);
    expect(off('tags')).toBe(true);
    expect(off('daily-notes')).toBe(false);
    expect(off('trash')).toBe(false);
  });

  test('showing again removes the class, and does not touch the hidden attribute', () => {
    applySidebarVisibility(root, ['tags'], REG);
    applySidebarVisibility(root, [], REG);
    expect(off('tags')).toBe(false);
    expect(root.querySelector('[data-sidebar-section="tags"]').hidden).toBe(true);
  });

  test('a stored id with no registry entry is ignored; a new section is shown by default', () => {
    applySidebarVisibility(root, ['gone'], REG);
    expect(root.querySelectorAll('.' + HIDDEN_CLASS)).toHaveLength(0);
  });

  test('a registry entry with no element does not throw', () => {
    root.querySelector('[data-sidebar-section="tags"]').remove();
    expect(() => applySidebarVisibility(root, ['tags'], REG)).not.toThrow();
  });
});

describe('renderSidebarVisibility', () => {
  let box;
  let onChange;
  const cb = (id) => box.querySelector(`input[data-section="${id}"]`);

  beforeEach(() => {
    box = document.createElement('div');
    document.body.replaceChildren(box);
    onChange = jest.fn();
  });

  test('lists every registry section as a labelled checkbox, shown by default', () => {
    renderSidebarVisibility(box, { hidden: [], registry: REG, onChange });
    expect(box.querySelector('fieldset legend').textContent).toMatch(/sections/i);
    expect(cb('daily-notes').checked).toBe(true);
    expect(cb('tags').checked).toBe(true);
    // The label is the text of the label element wrapping the checkbox.
    expect(cb('tags').closest('label').textContent).toContain('Tags');
  });

  test('reflects the stored hidden list', () => {
    renderSidebarVisibility(box, { hidden: ['tags', 'gone'], registry: REG, onChange });
    expect(cb('tags').checked).toBe(false);
    expect(cb('daily-notes').checked).toBe(true);
  });

  test('trash is shown checked, disabled and explained', () => {
    renderSidebarVisibility(box, { hidden: ['trash'], registry: REG, onChange });
    const t = cb('trash');
    expect(t.checked).toBe(true);
    expect(t.disabled).toBe(true);
    const describedBy = t.getAttribute('aria-describedby');
    expect(describedBy).toBeTruthy();
    expect(box.querySelector('#' + describedBy).textContent).toMatch(/always shown/i);
  });

  test('toggling reports the new hidden list', () => {
    renderSidebarVisibility(box, { hidden: ['tags'], registry: REG, onChange });
    cb('daily-notes').checked = false;
    cb('daily-notes').dispatchEvent(new Event('change', { bubbles: true }));
    expect(onChange).toHaveBeenLastCalledWith(['daily-notes', 'tags']);
    cb('tags').checked = true;
    cb('tags').dispatchEvent(new Event('change', { bubbles: true }));
    expect(onChange).toHaveBeenLastCalledWith(['daily-notes']);
  });

  test('a new registry section appears in the list with no other change', () => {
    const more = [...REG, { id: 'later', label: 'Later' }];
    renderSidebarVisibility(box, { hidden: [], registry: more, onChange });
    expect(cb('later').checked).toBe(true);
  });

  test('checkboxes are real inputs reachable by keyboard', () => {
    renderSidebarVisibility(box, { hidden: [], registry: REG, onChange });
    expect(cb('tags').type).toBe('checkbox');
    expect(cb('tags').tabIndex).toBe(0);
    expect(cb('tags').getAttribute('aria-label') || cb('tags').closest('label').textContent).toBeTruthy();
  });
});

describe('local cache of the hidden list', () => {
  beforeEach(() => window.localStorage.clear());
  test('round trips, normalized', () => {
    expect(getSidebarHidden()).toEqual([]);
    setSidebarHidden(['tags', 'trash', 'gone', 'tags']);
    expect(getSidebarHidden()).toEqual(['tags']);
  });
  test('a corrupt value reads as nothing hidden', () => {
    window.localStorage.setItem('nr.sidebarHidden', '{bad');
    expect(getSidebarHidden()).toEqual([]);
  });
});

describe('defaults and unknown ids', () => {
  test('uses the real registry by default', () => {
    expect(hideableSections().map((s) => s.id)).not.toContain('trash');
    expect(normalizeHidden(['tags', 'trash'])).toEqual(['tags']);
    const root = document.createElement('div');
    root.innerHTML = '<div data-sidebar-section="tags"></div>';
    applySidebarVisibility(root, ['tags']);
    expect(root.firstChild.classList.contains(HIDDEN_CLASS)).toBe(true);
  });

  test('an id this browser does not know is passed back unchanged on a toggle', () => {
    const box = document.createElement('div');
    const onChange = jest.fn();
    renderSidebarVisibility(box, { hidden: ['future'], registry: REG, onChange });
    const tags = box.querySelector('input[data-section="tags"]');
    tags.checked = false;
    tags.dispatchEvent(new Event('change'));
    expect(onChange).toHaveBeenLastCalledWith(['future', 'tags']);
  });

  test('a non-array hidden value renders everything shown', () => {
    const box = document.createElement('div');
    renderSidebarVisibility(box, { hidden: undefined, registry: REG });
    expect(box.querySelector('input[data-section="tags"]').checked).toBe(true);
  });
});

describe('focus survives a re-render', () => {
  test('the focused switch keeps focus', () => {
    const box = document.createElement('div');
    document.body.replaceChildren(box);
    renderSidebarVisibility(box, { hidden: [], registry: REG });
    box.querySelector('input[data-section="tags"]').focus();
    renderSidebarVisibility(box, { hidden: ['tags'], registry: REG });
    expect(document.activeElement).toBe(box.querySelector('input[data-section="tags"]'));
  });
});
