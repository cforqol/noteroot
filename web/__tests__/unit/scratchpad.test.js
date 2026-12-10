import {
  SCRATCH_PATH, SCRATCH_START, scratchIsEmpty, scratchTitle, scratchFileName, scratchNoteContent,
  scratchWords, thresholdReached,
} from '../../lib/scratchpad.js';
import { firstH1, readFrontmatter } from '../../lib/frontmatter.js';

describe('scratchIsEmpty (#22, #187)', () => {
  test('nothing, whitespace and an untouched starter heading are empty', () => {
    expect(scratchIsEmpty('')).toBe(true);
    expect(scratchIsEmpty('  \n\n')).toBe(true);
    expect(scratchIsEmpty(SCRATCH_START)).toBe(true);
    expect(scratchIsEmpty('#')).toBe(true);
    expect(scratchIsEmpty(undefined)).toBe(true);
  });

  test('any real text is not empty', () => {
    expect(scratchIsEmpty('# Idea')).toBe(false);
    expect(scratchIsEmpty('just words')).toBe(false);
  });
});

describe('scratchTitle / scratchFileName (#188)', () => {
  test('the title is the first H1, frontmatter ignored', () => {
    expect(scratchTitle('# My idea\n\nbody')).toBe('My idea');
    expect(scratchTitle('---\nid: x\n---\n# After fm')).toBe('After fm');
    expect(scratchTitle('no heading')).toBe('');
  });

  test('file names drop path separators, leading dots and extra space', () => {
    expect(scratchFileName('Plan / Q3: ideas')).toBe('Plan - Q3: ideas');
    expect(scratchFileName('..hidden')).toBe('hidden');
    expect(scratchFileName('  spaced   out  ')).toBe('spaced out');
    expect(scratchFileName('a\\b')).toBe('a-b');
    expect(scratchFileName('///')).toBe('');
  });
});

describe('scratchNoteContent (#188)', () => {
  test('keeps an existing H1 as it is', () => {
    expect(scratchNoteContent('# Idea\n\ntext\n', 'Idea')).toBe('# Idea\n\ntext\n');
  });

  test('a note without H1 gets the chosen name as its first heading', () => {
    const out = scratchNoteContent('just some words\n', 'My note');
    expect(firstH1(out)).toBe('My note');
    expect(out).toContain('just some words');
  });

  test('an H1-only note keeps its single heading', () => {
    expect(scratchNoteContent(SCRATCH_START, 'Named')).toBe('# Named\n');
  });

  test('a leftover empty starter heading above the text is dropped', () => {
    expect(scratchNoteContent('# \n\nbody words', 'Named')).toBe('# Named\n\nbody words');
  });

  test('the chosen name replaces a different H1 so title, heading and file agree', () => {
    expect(scratchNoteContent('# Draft\n\nx', 'Final')).toBe('# Final\n\nx');
  });

  test('existing frontmatter gets the title too', () => {
    const out = scratchNoteContent('---\nid: abc\n---\n# Old\n\nx', 'New');
    expect(readFrontmatter(out).title).toBe('New');
    expect(firstH1(out)).toBe('New');
  });
});

describe('word counting and the threshold (#189)', () => {
  test('scratchWords counts body words only', () => {
    expect(scratchWords('# Title here\n\ntwo words')).toBe(5);
    expect(scratchWords('---\nid: x\n---\none')).toBe(1);
  });

  test('thresholdReached: 0 or invalid means never; otherwise at or above the count', () => {
    expect(thresholdReached('a b c', 0)).toBe(false);
    expect(thresholdReached('a b c', 'x')).toBe(false);
    expect(thresholdReached('a b c', -3)).toBe(false);
    expect(thresholdReached('a b', 3)).toBe(false);
    expect(thresholdReached('a b c', 3)).toBe(true);
    expect(thresholdReached('a b c', '3')).toBe(true);
  });

  test('the scratch path can never collide with a real note path', () => {
    expect(SCRATCH_PATH.startsWith('.')).toBe(true);
  });
});
