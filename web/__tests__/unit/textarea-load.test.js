import { jest } from '@jest/globals';
import { loadTextareaText } from '../../lib/textarea-load.js';

const make = (initial = '') => {
  const ta = document.createElement('textarea');
  ta.value = initial;
  document.body.appendChild(ta);
  return ta;
};

describe('loadTextareaText: a text put into the plain editor after the open (#394)', () => {
  afterEach(() => { document.body.innerHTML = ''; });

  test('the textarea holds exactly the text, header block included', () => {
    const ta = make('old');
    const text = '---\nid: x\n---\n\n# T\n\nbody\n';
    loadTextareaText(ta, text);
    expect(ta.value).toBe(text);
  });

  test('the caret is at the end, so a typed character cannot land in front of the header', () => {
    const ta = make('old');
    loadTextareaText(ta, 'abc\ndef');
    expect([ta.selectionStart, ta.selectionEnd]).toEqual([7, 7]);
  });

  test('the editor has focus and is scrolled back to the top', () => {
    const ta = make('old');
    ta.scrollTop = 40;
    const spy = jest.spyOn(ta, 'focus');
    loadTextareaText(ta, 'a\nb');
    expect(spy).toHaveBeenCalledTimes(1);
    expect(ta.scrollTop).toBe(0);
  });

  test('focus does not scroll the textarea away from the top', () => {
    const ta = make('');
    const calls = [];
    ta.focus = (o) => calls.push(o);
    loadTextareaText(ta, 'x');
    expect(calls).toEqual([{ preventScroll: true }]);
  });

  test('an empty text leaves the caret at 0', () => {
    const ta = make('old');
    loadTextareaText(ta, '');
    expect(ta.value).toBe('');
    expect(ta.selectionStart).toBe(0);
  });

  test('the element is taken out and put back at the same place, so the undo history is dropped (#395)', () => {
    const before = document.createElement('span');
    const after = document.createElement('span');
    document.body.append(before);
    const ta = make('old');
    document.body.append(after);
    const removed = [];
    new MutationObserver((r) => r.forEach((m) => removed.push(...m.removedNodes))).observe(document.body, { childList: true });
    loadTextareaText(ta, 'new');
    expect([...document.body.children]).toEqual([before, ta, after]);
    expect(document.body.contains(ta)).toBe(true);
    return Promise.resolve().then(() => expect(removed).toContain(ta));
  });

  test('a textarea with no parent is still loaded', () => {
    const ta = document.createElement('textarea');
    loadTextareaText(ta, 'x');
    expect(ta.value).toBe('x');
  });

  test('no textarea: nothing happens', () => {
    expect(() => loadTextareaText(null, 'x')).not.toThrow();
  });
});
