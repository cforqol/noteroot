import { planBufferSync } from '../../lib/header-sync.js';
import { normalizeNote } from '../../lib/frontmatter.js';

const HEAD = '---\nid: a\ncreated: 2020-01-01 10:00\nupdated: 2020-01-01 10:00\n---\n';
const HEAD2 = '---\nid: a\ncreated: 2020-01-01 10:00\nupdated: 2026-01-01 10:00\n---\n';
const apply = (s, r) => s.slice(0, r.start) + r.text + s.slice(r.end);

describe('planBufferSync: what an autosave writes back into the plain editor (#389)', () => {
  test('nothing differs: no write, raw is the buffer', () => {
    const live = `${HEAD}\nbody\n`;
    expect(planBufferSync(live, live)).toEqual({ range: null, raw: live });
  });

  test('only the restamp differs: no write, the buffer stays as typed', () => {
    const live = `${HEAD}\nbody TYPED\n`;
    const plan = planBufferSync(live, `${HEAD2}\nbody TYPED\n`);
    expect(plan.range).toBeNull();
    expect(plan.raw).toBe(live);
  });

  test('a header added to a note without one: no write', () => {
    const live = '# Title\n\ntext\n';
    const plan = planBufferSync(live, `${HEAD2}${live}`);
    expect(plan.range).toBeNull();
    expect(plan.raw).toBe(live);
  });

  test('CRLF notes: header-only difference is still no write', () => {
    const live = HEAD.replace(/\n/g, '\r\n') + '\r\nbody\r\n';
    const sent = HEAD2.replace(/\n/g, '\r\n') + '\r\nbody\r\n';
    expect(planBufferSync(live, sent).range).toBeNull();
  });

  test('a body change is synced in buffer coordinates; the stale header stays', () => {
    const live = `${HEAD}\nline  \nrest\n`;
    const sent = `${HEAD2}\nline\nrest\n`;
    const plan = planBufferSync(live, sent);
    expect(plan.range).toEqual({ start: HEAD.length + 5, end: HEAD.length + 7, text: '' });
    expect(plan.raw).toBe(`${HEAD}\nline\nrest\n`);
    expect(apply(live, plan.range)).toBe(plan.raw);
  });

  test('body change on a note without a header: range in the whole buffer', () => {
    const live = 'a  \nb\n';
    const plan = planBufferSync(live, `${HEAD2}a\nb\n`);
    expect(plan.range).toEqual({ start: 1, end: 3, text: '' });
    expect(plan.raw).toBe('a\nb\n');
  });

  test('sent without a header block: the whole text is synced', () => {
    const plan = planBufferSync('x\n', 'y\n');
    expect(plan.range).toEqual({ start: 0, end: 1, text: 'y' });
    expect(plan.raw).toBe('y\n');
  });

  test('real normalizeNote output: restamp of a typed note writes nothing', () => {
    const live = `${HEAD}\n# T\n\ntyped\n`;
    const norm = normalizeNote(live, { path: 'a.md', id: 'a', created: '2020-01-01 10:00', updated: '2020-01-01 10:00', touch: true });
    expect(norm.changed).toBe(true);
    expect(norm.content).not.toBe(live);
    expect(planBufferSync(live, norm.content).range).toBeNull();
  });
});
