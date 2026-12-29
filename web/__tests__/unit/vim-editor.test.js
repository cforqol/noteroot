/**
 * Unit tests for lib/vim-editor.js — the canvas snapshot helper that
 * resizeBitmap relies on. jsdom has no rasteriser, so getContext is
 * stubbed per path: rasterisable, null context, and a throwing context.
 */
import { jest } from '@jest/globals';
import { VimEditor } from '../../lib/vim-editor.js';

function makeEditor() {
  const canvas = document.createElement('canvas');
  canvas.width = 40;
  canvas.height = 20;
  return new VimEditor({ VimWasm: class {}, canvas, input: null });
}

describe('VimEditor.snapshot', () => {
  test('copies the bitmap when the browser can rasterise', () => {
    const drawImage = jest.fn();
    const spy = jest.spyOn(HTMLCanvasElement.prototype, 'getContext')
      .mockReturnValue({ drawImage });
    try {
      const ed = makeEditor();
      const copy = ed.snapshot();
      expect(copy).toBeTruthy();
      expect(copy.width).toBe(40);
      expect(copy.height).toBe(20);
      expect(drawImage).toHaveBeenCalledWith(ed.canvas, 0, 0);
    } finally {
      spy.mockRestore();
    }
  });

  test('returns null when there is no 2d context', () => {
    const spy = jest.spyOn(HTMLCanvasElement.prototype, 'getContext')
      .mockReturnValue(null);
    try {
      expect(makeEditor().snapshot()).toBeNull();
    } finally {
      spy.mockRestore();
    }
  });

  test('returns null when drawing blows up', () => {
    const spy = jest.spyOn(HTMLCanvasElement.prototype, 'getContext')
      .mockImplementation(() => { throw new Error('no canvas'); });
    try {
      expect(makeEditor().snapshot()).toBeNull();
    } finally {
      spy.mockRestore();
    }
  });

  test('resizeBitmap keeps the picture when it can, still resizes when it cannot', () => {
    const ed = makeEditor();
    // Same size: early return, no snapshot needed.
    ed.resizeBitmap(40, 20);
    expect(ed.canvas.width).toBe(40);

    // A rasterisable context: snapshot + redraw both run.
    const drawImage = jest.fn();
    const spy = jest.spyOn(HTMLCanvasElement.prototype, 'getContext')
      .mockReturnValue({ drawImage });
    try {
      ed.resizeBitmap(80, 30);
      expect(ed.canvas.width).toBe(80);
      expect(ed.canvas.height).toBe(30);
      expect(drawImage).toHaveBeenCalledWith(ed.canvas, 0, 0); // snapshot
      expect(drawImage).toHaveBeenCalledWith(expect.any(HTMLCanvasElement), 0, 0); // redraw
    } finally {
      spy.mockRestore();
    }

    // No context: the picture cannot be restored, but the bitmap resizes.
    ed.resizeBitmap(60, 15);
    expect(ed.canvas.width).toBe(60);
    expect(ed.canvas.height).toBe(15);
  });
});

describe('VimEditor refuses JavaScript requested by Vim', () => {
  // vim.wasm runs the script or function Vim asks for (:jsevalfunc, :eval)
  // on the page. A vimrc can ask, so the editor must answer with a refusal
  // whatever the CSP does.
  function bootWith(Vim) {
    const canvas = document.createElement('canvas');
    const ed = new VimEditor({ VimWasm: Vim, canvas, input: null, getVimrc: () => 'call jsevalfunc("x")' });
    return { ed, boot: ed.boot('hello').catch(() => {}) };
  }

  test('evalFunc replies with an error and never builds a function', async () => {
    const notifyEvalFuncError = jest.fn(async () => {});
    let inst;
    class Vim {
      constructor() { inst = this; this.worker = { notifyEvalFuncError }; }
      async start() { this.onFileExport?.('/tmp/x', new ArrayBuffer(0)); throw new Error('stop'); }
      evalFunc() { throw new Error('the page evaluated Vim-supplied code'); }
      evalJS() { throw new Error('the page evaluated Vim-supplied code'); }
    }
    await bootWith(Vim).boot;
    globalThis.__pwned = false;
    await inst.evalFunc('globalThis.__pwned = true', [], false);
    await inst.evalJS('/tmp/x.js', new TextEncoder().encode('globalThis.__pwned = true'));
    expect(globalThis.__pwned).toBe(false);
    expect(notifyEvalFuncError).toHaveBeenCalledTimes(1);
    expect(notifyEvalFuncError.mock.calls[0][2]).toBe(false);
  });
});

describe('VimEditor.gotoLine (#380)', () => {
  test('sends the line as an ex command and focuses', async () => {
    const ed = makeEditor();
    ed.ready = true;
    ed.vim = { cmdline: jest.fn(async () => {}), focus: jest.fn() };
    expect(await ed.gotoLine(12)).toBe(true);
    expect(ed.vim.cmdline).toHaveBeenCalledWith('12');
    expect(ed.vim.focus).toHaveBeenCalled();
  });

  test('refuses bad lines, a stopped Vim and a rejected command', async () => {
    const ed = makeEditor();
    expect(await ed.gotoLine(3)).toBe(false);
    ed.ready = true;
    ed.vim = { cmdline: jest.fn(async () => { throw new Error('no'); }), focus: jest.fn() };
    expect(await ed.gotoLine(0)).toBe(false);
    expect(await ed.gotoLine('3')).toBe(false);
    for (const n of [1e21, NaN, Infinity, 10_000_001]) expect(await ed.gotoLine(n)).toBe(false);
    expect(ed.vim.cmdline).not.toHaveBeenCalled();
    expect(await ed.gotoLine(3)).toBe(false);
  });
});
