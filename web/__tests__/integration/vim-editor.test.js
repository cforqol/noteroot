/**
 * VimEditor (lib/vim-editor.js) against a scripted vim.wasm double and
 * the real circuit breaker. The double reproduces the behaviours the
 * session is built around: exports are the only way content leaves Vim,
 * readiness is the VimEnter export, and `:w` exports via BufWritePost.
 */
import { jest } from '@jest/globals';
import {
  VimEditor, vimFilePath, vimStartArgs, VIMRC_PATH, READ_COMMAND, QUIT_GRACE_MS, RESIZE_DEBOUNCE_MS,
} from '../../lib/vim-editor.js';
import { recordVimFailure, getVimModeState, shouldUseVim, resetVimCircuitBreaker } from '../../lib/vim-mode.js';

let instances = [];
const enc = (s) => new TextEncoder().encode(s).buffer;

class FakeVim {
  static mode = 'ready'; // 'ready' | 'silent' | 'throw'

  constructor(opts) {
    this.opts = opts;
    this.cmds = [];
    this.drops = [];
    this.resizes = [];
    this.resizes = [];
    this.worker = { terminate: jest.fn() };
    instances.push(this);
  }

  start(opts) {
    this.startOpts = opts;
    this.file = opts.cmdArgs[opts.cmdArgs.length - 1];
    if (FakeVim.mode === 'throw') throw new Error('cannot start');
    if (FakeVim.mode === 'ready') setTimeout(() => this.export(opts.files[this.file]), 0); // VimEnter
  }

  export(text, path = this.file) {
    this.onFileExport?.(path, enc(text));
  }

  async cmdline(cmd) {
    this.cmds.push(cmd);
    if (this.onCmd) return this.onCmd(cmd);
    return undefined;
  }

  async dropFile(name, bytes) {
    if (this.dropFails) throw new Error('drop failed');
    this.drops.push([name, new TextDecoder().decode(bytes)]);
  }

  focus() {
    this.focused = true;
  }

  resize(pixelWidth, pixelHeight) {
    this.resizes.push([pixelWidth, pixelHeight]);
  }
}

let els;
function dom() {
  document.body.innerHTML = `
    <div id="vim-container" hidden>
      <div id="vim-loading" hidden>Loading</div>
      <canvas id="vim-canvas"></canvas>
      <input id="vim-input">
    </div>`;
  els = {
    container: document.getElementById('vim-container'),
    loading: document.getElementById('vim-loading'),
    canvas: document.getElementById('vim-canvas'),
    input: document.getElementById('vim-input'),
  };
}

function editor(extra = {}) {
  return new VimEditor({ VimWasm: FakeVim, ...els, onFailure: () => recordVimFailure(), readyTimeout: 50, readTimeout: 50, ...extra });
}

const last = () => instances[instances.length - 1];

beforeEach(() => {
  instances = [];
  FakeVim.mode = 'ready';
  dom();
  resetVimCircuitBreaker();
});

afterEach(() => {
  jest.useRealTimers();
});

test('vimFilePath / vimStartArgs', () => {
  expect(vimFilePath('a/b/c.md')).toBe('/tmp/a_b_c.md');
  const args = vimStartArgs('/tmp/x.md');
  expect(args[args.length - 1]).toBe('/tmp/x.md');
  expect(args).toContain('autocmd VimEnter * export');
  expect(args).toContain('autocmd BufWritePost * export');
  expect(args.join(' ')).toMatch(/noswapfile.*hidden/);
  expect(args.join(' ')).not.toContain('source');
  const withRc = vimStartArgs('/tmp/x.md', true);
  expect(withRc.join(' ')).toContain(`source ${VIMRC_PATH}`);
  expect(withRc[withRc.length - 1]).toBe('/tmp/x.md');
});

describe('vimrc', () => {
  test('a set vimrc is passed as a file and sourced, after the file arg', async () => {
    const ed = editor({ getVimrc: () => 'set number\n' });
    await ed.open('a.md', 'x');
    const v = last();
    expect(v.startOpts.files).toEqual({
      '/tmp/a.md': 'x',
      [VIMRC_PATH]: 'set number\n',
    });
    expect(v.startOpts.cmdArgs.join(' ')).toContain(`silent! source ${VIMRC_PATH}`);
    expect(v.startOpts.cmdArgs.join(' ')).not.toContain('set number');
  });

  test('a blank vimrc is not passed at all', async () => {
    const ed = editor({ getVimrc: () => '   \n' });
    await ed.open('a.md', 'x');
    const v = last();
    expect(v.startOpts.files).toEqual({ '/tmp/a.md': 'x' });
    expect(v.startOpts.cmdArgs.join(' ')).not.toContain('source');
  });
});

describe('open', () => {
  test('boots Vim on the note and resolves on the VimEnter export', async () => {
    const ed = editor();
    const opening = ed.open('notes/a.md', 'hello');
    expect(els.container.hidden).toBe(false);
    expect(els.loading.hidden).toBe(false);
    expect(ed.running).toBe(false);
    await opening;
    expect(ed.running).toBe(true);
    expect(els.loading.hidden).toBe(true);
    const v = last();
    expect(v.opts).toEqual({ canvas: els.canvas, input: els.input, workerScriptPath: '/vim/vim-worker.js' });
    expect(v.startOpts.files).toEqual({ '/tmp/notes_a.md': 'hello' });
    expect(v.startOpts.cmdArgs).toEqual(vimStartArgs('/tmp/notes_a.md'));
    expect(v.cmds).toEqual([]); // nothing is sent before Vim is ready
  });

  test('times out when Vim never becomes ready; records a failure and tears down', async () => {
    FakeVim.mode = 'silent';
    const ed = editor();
    await expect(ed.open('a.md', 'x')).rejects.toThrow('did not start');
    expect(getVimModeState().failures).toBe(1);
    expect(els.container.hidden).toBe(true);
    expect(els.loading.hidden).toBe(true);
    expect(last().cmds).toEqual(['qall!']);
  });

  test('start throwing and onError before readiness both reject once', async () => {
    FakeVim.mode = 'throw';
    await expect(editor().open('a.md', 'x')).rejects.toThrow('cannot start');
    FakeVim.mode = 'silent';
    const ed = editor();
    const p = ed.open('b.md', 'y');
    last().onError(new Error('worker crashed'));
    await expect(p).rejects.toThrow('worker crashed');
    expect(getVimModeState().failures).toBe(2);
  });

  test('three failed starts trip the circuit breaker', async () => {
    FakeVim.mode = 'throw';
    for (let i = 0; i < 3; i += 1) await expect(editor().open(`n${i}.md`, '')).rejects.toThrow();
    expect(getVimModeState().enabled).toBe(false);
    expect(shouldUseVim({ checkCompatibility: () => undefined, viewportWidth: 1280 })).toBe(false);
  });

  test('works without container/loading elements or a failure hook', async () => {
    const ed = new VimEditor({ VimWasm: FakeVim, canvas: els.canvas, input: null });
    await ed.open('a.md', 'x');
    expect(ed.running).toBe(true);
    ed.close();
    FakeVim.mode = 'throw';
    await expect(new VimEditor({ VimWasm: FakeVim, canvas: els.canvas, input: null }).open('a.md', 'x')).rejects.toThrow();
    expect(getVimModeState().failures).toBe(0);
  });
});

describe('resizing the canvas', () => {
  // vim.wasm only listens for *window* resizes, so container-only layout
  // changes must be pushed by hand or Vim keeps drawing at the old size.
  let dpr;
  beforeEach(() => { dpr = globalThis.devicePixelRatio; });
  afterEach(() => {
    Object.defineProperty(globalThis, 'devicePixelRatio', { value: dpr, configurable: true });
    delete globalThis.ResizeObserver;
  });

  function sizeCanvas(width, height) {
    els.canvas.getBoundingClientRect = () => ({ width, height });
  }

  test('resizeTo truncates like vim.wasm, drives the backing store, once per size', async () => {
    const ed = editor();
    await ed.open('a.md', 'x');
    sizeCanvas(640, 480);

    // Fractional sizes floor (matching vim.wasm's own measurement), they
    // do not round up.
    expect(ed.resizeTo(640.4, 480.5)).toBe(true);
    expect(els.canvas.width).toBe(640);
    expect(els.canvas.height).toBe(480);
    expect(last().resizes).toEqual([[640, 480]]);
    // Same size again is a no-op, so a chatty observer cannot spam the worker.
    expect(ed.resizeTo(640, 480)).toBe(false);
    expect(last().resizes).toEqual([[640, 480]]);
  });

  test('scales the backing store by the device pixel ratio', async () => {
    Object.defineProperty(globalThis, 'devicePixelRatio', { value: 2, configurable: true });
    const ed = editor();
    await ed.open('a.md', 'x');
    expect(ed.resizeTo(300, 200)).toBe(true);
    expect(els.canvas.width).toBe(600);
    expect(els.canvas.height).toBe(400);
    expect(last().resizes).toEqual([[300, 200]]);
  });

  test('ignores degenerate sizes and editors that are not running', async () => {
    const idle = editor();
    expect(idle.resizeTo(100, 100)).toBe(false);
    await idle.open('a.md', 'x');
    expect(idle.resizeTo(0, 100)).toBe(false);
    expect(idle.resizeTo(100, 0)).toBe(false);
    expect(idle.resizeTo(-5, 50)).toBe(false);
    expect(last().resizes).toEqual([]);
  });

  test('syncSize forwards the canvas box', async () => {
    const ed = editor();
    await ed.open('a.md', 'x');
    sizeCanvas(800, 600);
    expect(ed.syncSize()).toBe(true);
    expect(last().resizes).toEqual([[800, 600]]);
  });

  test('open syncs the canvas once layout has settled', async () => {
    sizeCanvas(900, 700);
    const ed = editor();
    await ed.open('a.md', 'x');
    expect(last().resizes).toEqual([[900, 700]]);
  });

  test('watchSize follows the container, debounced', async () => {
    const observers = [];
    globalThis.ResizeObserver = class {
      constructor(cb) { this.cb = cb; observers.push(this); }
      observe(t) { this.target = t; }
      disconnect() { this.disconnected = true; }
    };
    const ed = editor();
    await ed.open('a.md', 'x');
    expect(observers).toHaveLength(1);
    expect(observers[0].target).toBe(els.container);

    sizeCanvas(500, 400);
    jest.useFakeTimers();
    observers[0].cb();
    observers[0].cb(); // a second nudge restarts the debounce
    expect(last().resizes).toEqual([]);
    jest.advanceTimersByTime(RESIZE_DEBOUNCE_MS);
    expect(last().resizes).toEqual([[500, 400]]);
    // Watching twice does not stack observers.
    ed.watchSize();
    expect(observers).toHaveLength(1);
  });

  test('degrades safely without a device pixel ratio or a measurable box', async () => {
    Object.defineProperty(globalThis, 'devicePixelRatio', { value: 0, configurable: true });
    const ed = editor();
    await ed.open('a.md', 'x');
    expect(ed.resizeTo(200, 100)).toBe(true); // falls back to a ratio of 1
    expect(els.canvas.width).toBe(200);
    expect(els.canvas.height).toBe(100);
    els.canvas.getBoundingClientRect = () => undefined; // canvas is not laid out
    expect(ed.syncSize()).toBe(false);
  });

  test('works without a ResizeObserver (older browsers) or a container', async () => {
    delete globalThis.ResizeObserver;
    const ed = editor();
    await ed.open('a.md', 'x');
    expect(ed.observer).toBeNull();
  });

  test('close stops watching and cancels a pending resize', async () => {
    const observers = [];
    globalThis.ResizeObserver = class {
      constructor(cb) { this.cb = cb; observers.push(this); }
      observe() {}
      disconnect() { this.disconnected = true; }
    };
    const ed = editor();
    await ed.open('a.md', 'x');
    jest.useFakeTimers();
    sizeCanvas(400, 300);
    observers[0].cb();
    ed.close();
    expect(observers[0].disconnected).toBe(true);
    jest.advanceTimersByTime(RESIZE_DEBOUNCE_MS * 5);
    expect(last().resizes).toEqual([]); // the cancelled timer never fires
  });
});

describe('reading the buffer', () => {
  test('a read sends one update+export command and resolves with the exported bytes', async () => {
    const ed = editor();
    await ed.open('a.md', 'v1');
    const v = last();
    v.onCmd = (cmd) => { if (cmd === READ_COMMAND) setTimeout(() => v.export('v2 edited\n'), 0); };
    const [a, b] = await Promise.all([ed.getContent(), ed.getContent()]); // coalesced
    expect(a).toBe('v2 edited\n');
    expect(b).toBe('v2 edited\n');
    expect(v.cmds).toEqual([READ_COMMAND]);
    expect(ed.content).toBe('v2 edited\n');
  });

  test('a read times out when no export arrives, and a rejected command fails it', async () => {
    const ed = editor();
    await ed.open('a.md', 'v1');
    await expect(ed.getContent()).rejects.toThrow('did not hand back');
    last().onCmd = () => Promise.reject(new Error('invalid command'));
    await expect(ed.getContent()).rejects.toThrow('invalid command');
  });

  test('when Vim is not running the last seen content is returned', async () => {
    const ed = editor();
    await expect(ed.getContent()).resolves.toBe('');
    await ed.open('a.md', 'seed');
    ed.close();
    await expect(ed.getContent()).resolves.toBe('seed');
  });
});

describe('events from Vim', () => {
  test(':w exports reach onSave; other files are ignored', async () => {
    const ed = editor();
    const saved = [];
    ed.onSave((t) => saved.push(t));
    await ed.open('a.md', 'x');
    last().export('typed\n');
    last().export('other', '/tmp/.nr-insert');
    expect(saved).toEqual(['typed\n']);
  });

  test('keystrokes mark the session dirty until it closes', async () => {
    const ed = editor();
    const dirty = jest.fn();
    ed.onDirty(dirty);
    await ed.open('a.md', 'x');
    els.input.dispatchEvent(new KeyboardEvent('keydown', { key: 'i' }));
    expect(dirty).toHaveBeenCalledTimes(1);
    ed.close();
    els.input.dispatchEvent(new KeyboardEvent('keydown', { key: 'x' }));
    expect(dirty).toHaveBeenCalledTimes(1);
  });

  test('a bare modifier keydown never reaches listeners behind Vim', async () => {
    const ed = editor();
    await ed.open('a.md', 'x');
    // vim.wasm attaches its own listener on the input; anything it sees
    // after ours must not include a modifier-only key (Shift would be
    // decoded as Ctrl-P and move the cursor up a line).
    const seen = [];
    els.input.addEventListener('keydown', (e) => seen.push(e.key));
    for (const key of ['Shift', 'Control', 'Alt', 'Meta', 'CapsLock']) {
      els.input.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true }));
    }
    els.input.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true, cancelable: true }));
    expect(seen).toEqual(['a']);
    // The guard goes away with the session.
    ed.close();
    els.input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Shift', bubbles: true, cancelable: true }));
    expect(seen).toEqual(['a', 'Shift']);
  });

  test('a quit closes the session and fails a pending read', async () => {
    const ed = editor();
    const closes = [];
    ed.onClose((e) => closes.push(e));
    await ed.open('a.md', 'x');
    const read = ed.getContent();
    last().onVimExit(0);
    await expect(read).rejects.toThrow('quit');
    expect(closes).toEqual([{ crashed: false }]);
    expect(ed.running).toBe(false);
  });

  test('a crash after start records a failure and reports crashed', async () => {
    const ed = editor();
    const closes = [];
    ed.onClose((e) => closes.push(e));
    await ed.open('a.md', 'x');
    const v = last();
    const read = ed.getContent();
    const err = new Error('boom');
    v.onError(err);
    await expect(read).rejects.toBe(err);
    expect(closes).toEqual([{ crashed: true, error: err }]);
    expect(getVimModeState().failures).toBe(1);
    expect(v.cmds).toContain('qall!');
  });
});

describe('replace, insert, focus, close', () => {
  test('replace restarts Vim on new content; the old instance is ignored', async () => {
    const ed = editor();
    const saved = [];
    ed.onSave((t) => saved.push(t));
    await ed.open('a.md', 'old');
    const first = last();
    await ed.replace('new text');
    const second = last();
    expect(second).not.toBe(first);
    expect(first.cmds).toContain('qall!');
    expect(second.startOpts.files).toEqual({ '/tmp/a.md': 'new text' });
    first.export('stale');
    expect(saved).toEqual([]);
    expect(ed.content).toBe('new text');
    expect(ed.running).toBe(true);
  });

  // :wq writes, and the save's header fix then asks for a restart while
  // Vim is already leaving. The restart must not kill it before its exit (#285).
  const key = (k, opts = {}) => els.input.dispatchEvent(new KeyboardEvent('keydown', { key: k, ...opts }));
  const typeKeys = (s) => { for (const k of s) key(k); };

  test.each([':wq', ':x', ':wq!', ':xit', ':wqa', ':x!'])('a write after %s is not restarted: Vim is leaving', async (cmd) => {
    const ed = editor();
    const closed = [];
    ed.onClose((c) => closed.push(c));
    await ed.open('a.md', 'old');
    const first = last();
    typeKeys(cmd);
    key('Enter');
    first.export('written');
    await ed.replace('fixed');
    expect(instances).toHaveLength(1);
    expect(first.cmds).not.toContain('qall!');
    expect(ed.content).toBe('fixed');
    first.onVimExit(0);
    expect(closed).toEqual([{ crashed: false }]);
  });

  test('the keys are seen even though vim.wasm stops them (capture phase)', async () => {
    const ed = editor();
    await ed.open('a.md', 'old');
    const first = last();
    // vim.wasm's own listener: capture phase, stops propagation.
    els.input.addEventListener('keydown', (e) => e.stopPropagation(), { capture: true });
    typeKeys(':wq');
    key('Enter');
    first.export('written');
    await ed.replace('fixed');
    expect(instances).toHaveLength(1);
  });

  test('close removes the key listener', async () => {
    const ed = editor();
    await ed.open('a.md', 'old');
    ed.close();
    typeKeys(':wq');
    key('Enter');
    expect(ed.quitIntent).toBe(false);
  });

  test('insertLikely follows the keys that enter and leave Insert mode', async () => {
    const ed = editor();
    await ed.open('a.md', 'old');
    expect(ed.insertLikely).toBe(false);
    key('j');
    expect(ed.insertLikely).toBe(false);
    key('i');
    expect(ed.insertLikely).toBe(true);
    typeKeys('hello');
    expect(ed.insertLikely).toBe(true);
    key('Escape');
    expect(ed.insertLikely).toBe(false);
    key('c');
    expect(ed.insertLikely).toBe(true);
    key('c', { ctrlKey: true });
    expect(ed.insertLikely).toBe(false);
    typeKeys(':startinsert');
    key('Enter');
    expect(ed.insertLikely).toBe(true);
    key('[', { ctrlKey: true });
    expect(ed.insertLikely).toBe(false);
    typeKeys(':s/a/i/');
    key('Enter');
    expect(ed.insertLikely).toBe(false);
  });

  test('ZZ is a quit too', async () => {
    const ed = editor();
    await ed.open('a.md', 'old');
    const first = last();
    typeKeys('ZZ');
    first.export('written');
    await ed.replace('fixed');
    expect(instances).toHaveLength(1);
  });

  test.each([':w', ':write', ':w newname', ':q', ':wqx', ':wq foo'])('a write after %s still restarts Vim', async (cmd) => {
    const ed = editor();
    await ed.open('a.md', 'old');
    const first = last();
    typeKeys(cmd);
    key('Enter');
    first.export('written');
    await ed.replace('fixed');
    expect(last()).not.toBe(first);
    expect(first.cmds).toContain('qall!');
  });

  test('editing the command line is followed: backspace, escape, ctrl keys', async () => {
    const ed = editor();
    await ed.open('a.md', 'old');
    const first = last();
    typeKeys(':wqq');
    key('Backspace');
    key('Enter');
    first.export('written');
    await ed.replace('fixed');
    expect(instances).toHaveLength(1); // :wq after the backspace
    typeKeys(':wq');
    key('Escape'); // abandoned
    typeKeys(':w');
    key('Enter');
    first.export('written');
    await ed.replace('again');
    expect(instances).toHaveLength(2);
    const second = last();
    typeKeys(':wq');
    key('c', { ctrlKey: true }); // Ctrl-C abandons the line
    key('Enter');
    second.export('written');
    await ed.replace('third');
    expect(instances).toHaveLength(3);
  });

  test('typing after the quit command ends the intent', async () => {
    const ed = editor();
    await ed.open('a.md', 'old');
    const first = last();
    typeKeys(':wq');
    key('Enter');
    first.export('written');
    key('i'); // Vim did not quit after all
    await ed.replace('fixed');
    expect(last()).not.toBe(first);
  });

  test('a quit command without a write is not a skipped restart', async () => {
    const ed = editor();
    await ed.open('a.md', 'old');
    const first = last();
    typeKeys(':q');
    key('Enter');
    await ed.replace('fixed'); // e.g. a draft restore: no write seen
    expect(last()).not.toBe(first);
  });

  test('a failed replace closes the session', async () => {
    const ed = editor();
    await ed.open('a.md', 'old');
    FakeVim.mode = 'throw';
    await expect(ed.replace('x')).rejects.toThrow('cannot start');
    expect(els.container.hidden).toBe(true);
  });

  // The header fix after a save (#287) must not restart Vim while the user
  // is typing: the restart waits until typing pauses and keeps what was typed.
  describe('replaceWhenIdle (#287)', () => {
    const HEAD = (u) => `---\nid: X\nupdated: ${u}\n---\n`;
    async function setup(live) {
      jest.useFakeTimers();
      const ed = editor();
      const closed = [];
      ed.onClose((c) => closed.push(c));
      const opened = ed.open('a.md', HEAD('old') + 'body');
      await jest.advanceTimersByTimeAsync(1);
      await opened;
      const first = last();
      first.live = live;
      first.onCmd = (cmd) => { if (cmd === READ_COMMAND) setTimeout(() => first.export(first.live), 0); };
      return { ed, first, closed };
    }
    const wait = (ms) => jest.advanceTimersByTimeAsync(ms);

    test('waits for typing to pause and keeps text typed at 0, 300 and 700 ms', async () => {
      const { ed, first } = await setup(HEAD('old') + 'body');
      first.export(HEAD('old') + 'body'); // :w
      ed.replaceWhenIdle(HEAD('new') + 'body');
      first.live = HEAD('old') + 'body a';
      key('a');
      await wait(300);
      first.live = HEAD('old') + 'body ab';
      key('b');
      await wait(700);
      first.live = HEAD('old') + 'body abc';
      key('c');
      await wait(1000);
      expect(instances).toHaveLength(1); // still typing recently: no restart
      await wait(2000);
      expect(instances).toHaveLength(2);
      expect(last().startOpts.files['/tmp/a.md']).toBe(HEAD('new') + 'body abc');
      expect(first.cmds).toContain('qall!');
    });

    test('untouched buffer restarts on the fixed content as it is', async () => {
      const { ed, first } = await setup(HEAD('old') + 'body');
      first.export(HEAD('old') + 'body');
      ed.replaceWhenIdle(HEAD('new') + 'tidy body');
      await wait(5000);
      expect(last().startOpts.files['/tmp/a.md']).toBe(HEAD('new') + 'tidy body');
    });

    test('typed text without a header in the buffer gets the fixed header in front', async () => {
      const { ed, first } = await setup('typed');
      first.export('');
      ed.replaceWhenIdle(HEAD('new'));
      key('t');
      await wait(5000);
      expect(last().startOpts.files['/tmp/a.md']).toBe(HEAD('new') + 'typed');
    });

    test('typed text under a fixed content without header is left alone', async () => {
      const { ed, first } = await setup('typed');
      first.export('');
      ed.replaceWhenIdle('fixed');
      key('t');
      await wait(5000);
      expect(instances).toHaveLength(1);
    });

    test('a write that was a quit command is never restarted', async () => {
      const { ed, first } = await setup('x');
      typeKeys(':wq');
      key('Enter');
      first.export('written');
      ed.replaceWhenIdle('fixed');
      await wait(5000);
      expect(instances).toHaveLength(1);
      expect(ed.content).toBe('fixed');
    });

    test('a key while the buffer is being read postpones the restart', async () => {
      const { ed, first } = await setup(HEAD('old') + 'body');
      first.export(HEAD('old') + 'body');
      ed.replaceWhenIdle(HEAD('new') + 'body');
      first.onCmd = (cmd) => {
        if (cmd !== READ_COMMAND) return;
        key('z'); // typed while the read is under way
        setTimeout(() => first.export(HEAD('old') + 'bodyz'), 0);
      };
      await wait(1600);
      expect(instances).toHaveLength(1);
      first.onCmd = (cmd) => { if (cmd === READ_COMMAND) setTimeout(() => first.export(HEAD('old') + 'bodyz'), 0); };
      await wait(3000);
      expect(last().startOpts.files['/tmp/a.md']).toBe(HEAD('new') + 'bodyz');
    });

    test('close and a full replace cancel the pending restart', async () => {
      const a = await setup(HEAD('old') + 'body');
      a.first.export(HEAD('old') + 'body');
      a.ed.replaceWhenIdle(HEAD('new') + 'body');
      a.ed.close();
      await wait(5000);
      expect(instances).toHaveLength(1);

      instances = [];
      dom();
      const b = await setup(HEAD('old') + 'body');
      b.first.export(HEAD('old') + 'body');
      b.ed.replaceWhenIdle(HEAD('new') + 'body');
      const full = b.ed.replace('whole new');
      await wait(1);
      await full;
      await wait(5000);
      expect(instances).toHaveLength(2);
      expect(last().startOpts.files['/tmp/a.md']).toBe('whole new');
    });

    test('a buffer that cannot be read is never restarted (typed text would be lost); a dead Vim is left alone', async () => {
      const warn = jest.spyOn(console, 'warn').mockImplementation(() => {});
      const { ed, first } = await setup(HEAD('old') + 'body');
      first.export(HEAD('old') + 'body');
      first.onCmd = () => { throw new Error('gone'); };
      ed.replaceWhenIdle(HEAD('new') + 'body');
      await wait(5000);
      expect(instances).toHaveLength(1);
      expect(ed.deferred).toBeNull();
      expect(warn).toHaveBeenCalled();
      warn.mockRestore();

      ed.replaceWhenIdle('again');
      ed.vim = null;
      ed.ready = false;
      await wait(5000);
      expect(instances).toHaveLength(1);
    });

    test('a newer write cancels the pending header fix (QA-1.2)', async () => {
      const { ed, first } = await setup(HEAD('old') + 'body');
      first.export(HEAD('old') + 'body');
      ed.replaceWhenIdle(HEAD('new') + 'body');
      first.live = HEAD('old') + 'body 2';
      first.export(HEAD('old') + 'body 2'); // second :w, needs no fix
      await wait(5000);
      expect(instances).toHaveLength(1);
    });

    test('frontmatter edited after the write is kept, not overwritten (QA-1.4)', async () => {
      const { ed, first } = await setup(HEAD('old') + 'body');
      first.export(HEAD('old') + 'body');
      ed.replaceWhenIdle(HEAD('new') + 'body');
      first.live = '---\nid: X\nupdated: old\ntags: [a]\n---\nbody';
      key('a');
      await wait(5000);
      expect(instances).toHaveLength(1);
    });

    test('a block added or removed after the write is kept too', async () => {
      const { ed, first } = await setup(HEAD('old') + 'body');
      first.export(HEAD('old') + 'body');
      ed.replaceWhenIdle(HEAD('new') + 'body');
      first.live = 'body only';
      key('a');
      await wait(5000);
      expect(instances).toHaveLength(1);
    });

    test('a restart that fails closes the session and reports the crash', async () => {
      const { ed, first, closed } = await setup(HEAD('old') + 'body');
      first.export(HEAD('old') + 'body');
      ed.replaceWhenIdle(HEAD('new') + 'body');
      FakeVim.mode = 'throw';
      await wait(5000);
      expect(closed).toHaveLength(1);
      expect(closed[0].crashed).toBe(true);
      expect(els.container.hidden).toBe(true);
    });
  });

  // The insert first reads the live buffer (to find where a frontmatter
  // block ends), so the double answers that read with `buffer`.
  async function insertInto(buffer, text = '![img](/r/1)') {
    const ed = editor();
    await ed.open('a.md', buffer);
    const v = last();
    v.onCmd = (cmd) => { if (cmd === READ_COMMAND) setTimeout(() => v.export(buffer), 0); };
    const ok = await ed.insert(text);
    const cmds = v.cmds.slice(1); // drop the read
    for (const c of cmds) expect(c.length).toBeLessThan(126); // vim.wasm's command-line cap
    expect(cmds.at(-1)).toBe('silent! bwipeout! /tmp/.nr-insert');
    return { ok, v, cmds: cmds.slice(0, -1) };
  }

  test('insert stages the text as a file and reads it below the cursor', async () => {
    const ed = editor();
    expect(await ed.insert('nope')).toBe(false); // not running
    const { ok, v, cmds } = await insertInto('plain note\n');
    expect(ok).toBe(true);
    expect(v.drops).toEqual([['tmp/.nr-insert', '![img](/r/1)']]);
    expect(cmds).toEqual(['silent buffer # | silent read /tmp/.nr-insert']);
    v.dropFails = true;
    expect(await ed.insert('again')).toBe(false);
  });

  test('insert never lands inside a leading frontmatter block', async () => {
    // vim.wasm has no +eval, so the block's last line is computed here and
    // :global with \%# picks whichever range holds the cursor.
    for (const buffer of ['---\ntitle: x\n---\nbody\n', '---\r\ntitle: x\r\n---\r\nbody', '---\ntitle: x\n---']) {
      const { ok, cmds } = await insertInto(buffer);
      expect(ok).toBe(true);
      expect(cmds).toEqual([
        'silent buffer #',
        'silent! 4,$g/\\%#/read /tmp/.nr-insert',
        'silent! 1,3g/\\%#/3read /tmp/.nr-insert',
      ]);
    }
    // Only a block at the very top counts; none of the commands needs +eval.
    const { cmds } = await insertInto('intro\n---\nnot: frontmatter\n---\n');
    expect(cmds).toEqual(['silent buffer # | silent read /tmp/.nr-insert']);
    for (const c of cmds) expect(c).not.toMatch(/\bexe\b|getline|line\(/);
  });

  test('insert fails cleanly when the buffer cannot be read', async () => {
    const ed = editor({ readTimeout: 10 });
    await ed.open('a.md', 'x'); // the double never answers the read
    const v = last();
    expect(await ed.insert('md')).toBe(false);
    expect(v.drops).toEqual([]);
  });

  test('focus forwards to Vim and is a no-op without it', async () => {
    const ed = editor();
    ed.focus();
    await ed.open('a.md', 'x');
    ed.focus();
    expect(last().focused).toBe(true);
  });

  test('close quits Vim, forces the worker down after a grace period, and is idempotent', async () => {
    const ed = editor();
    await ed.open('a.md', 'x');
    const v = last();
    jest.useFakeTimers();
    ed.close();
    ed.close();
    await Promise.resolve();
    expect(v.cmds).toEqual(['qall!']);
    expect(v.worker.terminate).not.toHaveBeenCalled();
    jest.advanceTimersByTime(QUIT_GRACE_MS);
    expect(v.worker.terminate).toHaveBeenCalledTimes(1);
    expect(els.container.hidden).toBe(true);
  });

  test('a worker that is already gone does not throw on teardown', async () => {
    const ed = editor();
    await ed.open('a.md', 'x');
    last().worker.terminate.mockImplementation(() => { throw new Error('gone'); });
    last().onCmd = () => Promise.reject(new Error('Vim is wedged'));
    jest.useFakeTimers();
    ed.close();
    await Promise.resolve();
    await Promise.resolve();
    expect(() => jest.advanceTimersByTime(QUIT_GRACE_MS)).not.toThrow();
  });
});
