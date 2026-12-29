import { jest } from '@jest/globals';
import { adoptedBaseAfterRefusal, whenEventOrTimeout, acceptSyncedSha } from '../../lib/replay-follow.js';

const args = (over = {}) => ({
  sentBase: 'old', getBase: () => 'new', getAdopted: () => 'new',
  isReplaying: () => false, whenReplayEnds: async () => {}, ...over,
});

describe('acceptSyncedSha: only a real sha string is adopted (#393)', () => {
  test.each([['abc', 'abc'], ['', null], [undefined, null], [null, null], [42, null], [{}, null], [['x'], null]])(
    '%p -> %p', (sha, out) => expect(acceptSyncedSha(sha)).toBe(out));
});

describe('adoptedBaseAfterRefusal: a 412 caused by our own replay is retried once (#393)', () => {
  test('the base moved to the replayed sha: that sha is returned', async () => {
    expect(await adoptedBaseAfterRefusal(args())).toBe('new');
  });
  test('the base did not move (another writer): null, nothing adopted', async () => {
    expect(await adoptedBaseAfterRefusal(args({ getBase: () => 'old', getAdopted: () => null }))).toBeNull();
  });
  test('the base moved but not through a replay: null', async () => {
    expect(await adoptedBaseAfterRefusal(args({ getAdopted: () => null }))).toBeNull();
    expect(await adoptedBaseAfterRefusal(args({ getAdopted: () => 'other' }))).toBeNull();
  });
  test('the save already carried the adopted sha: it was a real conflict', async () => {
    expect(await adoptedBaseAfterRefusal(args({ sentBase: 'new' }))).toBeNull();
  });
  test('while a replay runs it waits for it before deciding', async () => {
    let base = 'old'; let adopted = null; let waited = 0;
    const out = await adoptedBaseAfterRefusal(args({
      getBase: () => base, getAdopted: () => adopted, isReplaying: () => true,
      whenReplayEnds: async () => { waited++; base = 'new'; adopted = 'new'; },
    }));
    expect(waited).toBe(1);
    expect(out).toBe('new');
  });
  test('an asynchronous isReplaying answer is awaited (false does not wait)', async () => {
    const whenReplayEnds = jest.fn();
    await adoptedBaseAfterRefusal(args({ isReplaying: () => Promise.resolve(false), whenReplayEnds }));
    expect(whenReplayEnds).not.toHaveBeenCalled();
    await adoptedBaseAfterRefusal(args({ isReplaying: () => Promise.resolve(true), whenReplayEnds }));
    expect(whenReplayEnds).toHaveBeenCalledTimes(1);
  });
  test('no replay running: it does not wait', async () => {
    const whenReplayEnds = jest.fn();
    await adoptedBaseAfterRefusal(args({ whenReplayEnds }));
    expect(whenReplayEnds).not.toHaveBeenCalled();
  });
  test('a replay that ends without touching this note leaves the conflict real', async () => {
    expect(await adoptedBaseAfterRefusal(args({
      getBase: () => 'old', getAdopted: () => null, isReplaying: () => true,
    }))).toBeNull();
  });
});

describe('whenEventOrTimeout', () => {
  afterEach(() => jest.useRealTimers());
  test('resolves when the event fires', async () => {
    const t = new EventTarget();
    const p = whenEventOrTimeout(t, 'x', 1000);
    t.dispatchEvent(new Event('x'));
    await expect(p).resolves.toBeUndefined();
  });
  test('resolves after the timeout when the event never comes, and drops its listener', async () => {
    jest.useFakeTimers();
    const t = new EventTarget();
    const spy = jest.spyOn(t, 'removeEventListener');
    const p = whenEventOrTimeout(t, 'x', 1000);
    jest.advanceTimersByTime(1000);
    await expect(p).resolves.toBeUndefined();
    expect(spy).toHaveBeenCalled();
  });
});
