import { jest } from '@jest/globals';
import { markReviewedText, markReviewed, CONFLICT_MESSAGE } from '../../lib/ai-review.js';

const NOW = new Date(2026, 11, 28, 10, 0, 0);
const note = (fm, body = '# T\n\nbody\n') => `---\n${fm}\n---\n${body}`;

describe('markReviewedText', () => {
  test('inline list keeps other tags', () => {
    expect(markReviewedText(note('id: A\ntags: [ai-unreviewed, work]'), NOW))
      .toBe(note('id: A\ntags: [work]\nreviewed: 2026-12-28'));
  });

  test('inline list with quotes, comment and the tag in the middle', () => {
    expect(markReviewedText(note('tags: ["a, b", \'ai-unreviewed\', c] # x'), NOW))
      .toBe(note('tags: ["a, b", c]\nreviewed: 2026-12-28'));
  });

  test('block list keeps other tags', () => {
    expect(markReviewedText(note('tags:\n  - work\n  - ai-unreviewed\n  - "home"\ntitle: T'), NOW))
      .toBe(note('tags:\n  - work\n  - "home"\ntitle: T\nreviewed: 2026-12-28'));
  });

  test('only tag becomes tags: [] (inline, block, scalar)', () => {
    expect(markReviewedText(note('tags: [ai-unreviewed]'), NOW)).toBe(note('tags: []\nreviewed: 2026-12-28'));
    expect(markReviewedText(note('tags:\n- ai-unreviewed\nid: A'), NOW)).toBe(note('tags: []\nid: A\nreviewed: 2026-12-28'));
    expect(markReviewedText(note('tags: ai-unreviewed'), NOW)).toBe(note('tags: []\nreviewed: 2026-12-28'));
  });

  test('replaces an existing reviewed line', () => {
    expect(markReviewedText(note('reviewed: 2020-01-01\ntags: [ai-unreviewed]'), NOW))
      .toBe(note('reviewed: 2026-12-28\ntags: []'));
  });

  test('removes source: ai (any quoting) so the note can be indexed, keeps other sources', () => {
    expect(markReviewedText(note('source: ai\ntags: [ai-unreviewed]'), NOW)).toBe(note('tags: []\nreviewed: 2026-12-28'));
    expect(markReviewedText(note('source: "AI" # x\ntags: [ai-unreviewed]'), NOW)).toBe(note('tags: []\nreviewed: 2026-12-28'));
    expect(markReviewedText(note('source: web\ntags: [ai-unreviewed]'), NOW)).toBe(note('source: web\ntags: []\nreviewed: 2026-12-28'));
  });

  test('source: ai with a continuation line is left whole (no orphan line)', () => {
    expect(markReviewedText(note('source: ai\n  more\ntags: [ai-unreviewed]'), NOW))
      .toBe(note('source: ai\n  more\ntags: []\nreviewed: 2026-12-28'));
  });

  test('a multi-line old reviewed value is replaced whole', () => {
    expect(markReviewedText(note('reviewed: |\n  old\n  more\ntags: [ai-unreviewed]'), NOW))
      .toBe(note('reviewed: 2026-12-28\ntags: []'));
  });

  test('keeps CRLF line endings and appends before trailing blank lines', () => {
    const src = '---\r\ntags: [ai-unreviewed, x]\r\n\r\n---\r\nbody\r\n';
    expect(markReviewedText(src, NOW)).toBe('---\r\ntags: [x]\r\nreviewed: 2026-12-28\r\n\r\n---\r\nbody\r\n');
  });

  test('null when no frontmatter, no tags, or already reviewed', () => {
    expect(markReviewedText('# just text\n', NOW)).toBeNull();
    expect(markReviewedText(note('title: T'), NOW)).toBeNull();
    expect(markReviewedText(note('tags: [work]'), NOW)).toBeNull();
    expect(markReviewedText(note('tags:\n  - work'), NOW)).toBeNull();
    expect(markReviewedText(note('tags: other'), NOW)).toBeNull();
    expect(markReviewedText(note('tags: [unclosed'), NOW)).toBeNull();
  });

  test('hostile tag text is not mistaken for the tag', () => {
    expect(markReviewedText(note('tags: [ai-unreviewed-not, "ai-unreviewed x", x-ai-unreviewed]'), NOW)).toBeNull();
    expect(markReviewedText(note('title: ai-unreviewed\ntags: [x]'), NOW)).toBeNull();
    expect(markReviewedText(note('tags: [x]', '# T\n\ntags: [ai-unreviewed]\n'), NOW)).toBeNull();
  });

  test('body is untouched, default date works', () => {
    const body = '# T\n\n---\ntags: [ai-unreviewed]\n';
    const out = markReviewedText(note('tags: [ai-unreviewed]', body));
    expect(out.endsWith(`---\n${body}`)).toBe(true);
    expect(out).toMatch(/\nreviewed: \d{4}-\d{2}-\d{2}\n/);
  });
});

describe('markReviewed', () => {
  const src = note('tags: [ai-unreviewed]');
  const mk = (over = {}) => ({
    getSource: jest.fn(async () => ({ text: src, sha: 'abc' })),
    saveNote: jest.fn(async () => ({})),
    ...over,
  });

  test('success saves with baseSha and no offline queue', async () => {
    const api = mk();
    expect(await markReviewed('nb', 'ai/a.md', api, NOW)).toEqual({ ok: true });
    expect(api.saveNote).toHaveBeenCalledWith('nb', 'ai/a.md', note('tags: []\nreviewed: 2026-12-28'), { baseSha: 'abc', queueOffline: false });
  });

  test('412 is a conflict with the message', async () => {
    const api = mk({ saveNote: jest.fn(async () => { throw Object.assign(new Error('stale'), { status: 412 }); }) });
    expect(await markReviewed('nb', 'a.md', api, NOW)).toEqual({ ok: false, conflict: true, error: CONFLICT_MESSAGE });
  });

  test('an unsynced local draft refuses before any read or save', async () => {
    const api = mk({ mayHaveLocalDraft: jest.fn(() => true) });
    const r = await markReviewed('nb', 'a.md', api, NOW);
    expect(r.ok).toBe(false);
    expect(r.error).toMatch(/unsynced/);
    expect(api.getSource).not.toHaveBeenCalled();
    expect(api.saveNote).not.toHaveBeenCalled();
    const ok = mk({ mayHaveLocalDraft: jest.fn(() => false) });
    expect((await markReviewed('nb', 'a.md', ok, NOW)).ok).toBe(true);
  });

  test('other errors carry their message or a default', async () => {
    let api = mk({ saveNote: jest.fn(async () => { throw new Error('boom'); }) });
    expect(await markReviewed('nb', 'a.md', api, NOW)).toEqual({ ok: false, error: 'boom' });
    api = mk({ getSource: jest.fn(async () => { throw {}; }) });
    expect((await markReviewed('nb', 'a.md', api, NOW)).error).toBe('Could not mark the note reviewed.');
  });

  test('never saves without a sha, for a reviewed note or an unsafe path', async () => {
    let api = mk({ getSource: jest.fn(async () => ({ text: src, sha: '' })) });
    expect((await markReviewed('nb', 'a.md', api, NOW)).ok).toBe(false);
    expect(api.saveNote).not.toHaveBeenCalled();
    api = mk({ getSource: jest.fn(async () => ({ text: note('tags: [x]'), sha: 's' })) });
    expect((await markReviewed('nb', 'a.md', api, NOW)).ok).toBe(false);
    expect(api.saveNote).not.toHaveBeenCalled();
    api = mk();
    expect((await markReviewed('nb', '../x.md', api, NOW)).ok).toBe(false);
    expect(api.getSource).not.toHaveBeenCalled();
  });
});
