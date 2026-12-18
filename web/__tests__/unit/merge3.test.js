/**
 * Three-way line merge for offline conflicts (#316).
 */
import { merge3 } from '../../lib/merge3.js';

const text = (...lines) => lines.join('\n');
const base = text('# Title', 'one', 'two', 'three', 'four', 'five', '');

test('edits of different lines merge and keep both', () => {
  const local = base.replace('one', 'ONE');
  const remote = base.replace('four', 'FOUR');
  expect(merge3(base, local, remote)).toEqual({ ok: true, text: base.replace('one', 'ONE').replace('four', 'FOUR') });
});

test('the order of the edits does not matter', () => {
  const a = base.replace('five', 'FIVE');
  const b = base.replace('one', 'ONE');
  expect(merge3(base, a, b)).toEqual(merge3(base, b, a));
});

test('an insertion and a deletion elsewhere merge', () => {
  const local = text('# Title', 'one', 'new line', 'two', 'three', 'four', 'five', '');
  const remote = text('# Title', 'one', 'two', 'three', 'five', '');
  expect(merge3(base, local, remote)).toEqual({ ok: true, text: text('# Title', 'one', 'new line', 'two', 'three', 'five', '') });
});

test('lines are added at both ends', () => {
  const local = `top\n${base}`;
  const remote = `${base}bottom\n`;
  expect(merge3(base, local, remote)).toEqual({ ok: true, text: `top\n${base}bottom\n` });
});

test('the same change on both sides counts once', () => {
  const both = base.replace('two', 'TWO');
  expect(merge3(base, both, both)).toEqual({ ok: true, text: both });
  const x = base.replace('two', 'TWO');
  const y = base.replace('two', 'TWO').replace('five', 'FIVE');
  expect(merge3(base, x, y)).toEqual({ ok: true, text: y });
});

test('only one side changed: that side wins', () => {
  const local = base.replace('one', 'ONE');
  expect(merge3(base, local, base)).toEqual({ ok: true, text: local });
  expect(merge3(base, base, local)).toEqual({ ok: true, text: local });
});

test('a change to the same line is refused', () => {
  expect(merge3(base, base.replace('two', 'local'), base.replace('two', 'remote'))).toEqual({ ok: false });
});

test('overlapping changes of several lines are refused', () => {
  const local = text('# Title', 'one', 'X', 'Y', 'four', 'five', '');
  const remote = text('# Title', 'one', 'two', 'Z', 'W', 'five', '');
  expect(merge3(base, local, remote)).toEqual({ ok: false });
});

test('adjacent changes are refused, one unchanged line between them is enough', () => {
  expect(merge3(base, base.replace('one', 'ONE'), base.replace('two', 'TWO'))).toEqual({ ok: false });
  expect(merge3(base, base.replace('one', 'ONE'), base.replace('three', 'THREE')).ok).toBe(true);
});

test('two different insertions at the same place are refused', () => {
  const local = base.replace('two\n', 'two\nA\n');
  const remote = base.replace('two\n', 'two\nB\n');
  expect(merge3(base, local, remote)).toEqual({ ok: false });
});

test('a deletion that meets an edit of the same line is refused', () => {
  const local = text('# Title', 'one', 'three', 'four', 'five', '');
  expect(merge3(base, local, base.replace('two', 'TWO'))).toEqual({ ok: false });
});

test('no line of either side is lost in a clean merge', () => {
  const local = base.replace('one', 'ONE').replace('five', 'FIVE');
  const remote = base.replace('three', 'THREE');
  const { ok, text: merged } = merge3(base, local, remote);
  expect(ok).toBe(true);
  for (const l of ['ONE', 'FIVE', 'THREE', '# Title', 'two', 'four']) expect(merged.split('\n')).toContain(l);
});

test('texts without a trailing newline and with CRLF merge', () => {
  const b = 'a\r\nb\r\nc\r\nd';
  expect(merge3(b, 'A\r\nb\r\nc\r\nd', 'a\r\nb\r\nc\r\nD')).toEqual({ ok: true, text: 'A\r\nb\r\nc\r\nD' });
});

test('an empty base merges when only one side wrote', () => {
  expect(merge3('', 'new', '')).toEqual({ ok: true, text: 'new' });
});

test('a text too big to compare cheaply is refused, never guessed', () => {
  const big = Array.from({ length: 2500 }, (_, i) => `line ${i}`);
  const local = big.map((l, i) => (i % 2 ? `L${l}` : l)).join('\n');
  const remote = big.map((l, i) => (i % 2 ? l : `R${l}`)).join('\n');
  expect(merge3(big.join('\n'), local, remote)).toEqual({ ok: false });
  expect(merge3(big.join('\n'), local, big.join('\n') + '\nmore').ok).toBe(false);
});
