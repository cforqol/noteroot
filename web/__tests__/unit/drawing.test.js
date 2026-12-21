/** @jest-environment jsdom */
import {
  PALETTE, SIZES, MAX_STROKES, MAX_POINTS, sheetSize, drawingFileName, createDrawing, paint,
} from '../../lib/drawing.js';
import { createDrawingPad, drawDialog } from '../../lib/drawing-ui.js';

function fakeCtx() {
  const calls = [];
  const rec = (name) => (...a) => calls.push([name, ...a]);
  return {
    calls,
    fillRect: rec('fillRect'), beginPath: rec('beginPath'), moveTo: rec('moveTo'), lineTo: rec('lineTo'),
    stroke: rec('stroke'), arc: rec('arc'), fill: rec('fill'),
    set strokeStyle(v) { calls.push(['strokeStyle', v]); },
    set fillStyle(v) { calls.push(['fillStyle', v]); },
    set lineWidth(v) { calls.push(['lineWidth', v]); },
    set lineCap(v) { calls.push(['lineCap', v]); },
    set lineJoin(v) { calls.push(['lineJoin', v]); },
  };
}

describe('sheet and file name', () => {
  test('a 4:3 sheet that fits phones and caps at 800', () => {
    expect(sheetSize(1600, 1200)).toEqual({ width: 800, height: 600 });
    const phone = sheetSize(390, 800);
    expect(phone.width).toBe(334);
    expect(phone.height).toBe(Math.round((334 * 3) / 4));
    expect(sheetSize(100, 100)).toEqual({ width: 200, height: 150 });
    expect(sheetSize(0, 0).width).toBe(744);
    expect(sheetSize(1200, 400).height).toBe(150);
  });
  test('the file name carries the local time and is a png', () => {
    expect(drawingFileName(new Date(2026, 0, 5, 7, 8, 9))).toBe('drawing-20260105-070809.png');
    expect(drawingFileName()).toMatch(/^drawing-\d{8}-\d{6}\.png$/);
  });
});

describe('drawing model', () => {
  const c = PALETTE[2].value;
  test('strokes, undo and redo', () => {
    const d = createDrawing();
    expect(d.isEmpty()).toBe(true);
    expect(d.undo()).toBe(false);
    expect(d.redo()).toBe(false);
    expect(d.begin('pen', c, 5, 1, 1)).toBe(true);
    expect(d.add(2, 2)).toBe(true);
    expect(d.add(2, 2)).toBe(false);
    d.end();
    d.begin('eraser', c, 5, 3, 3);
    d.end();
    expect(d.strokes()).toHaveLength(2);
    expect(d.undo()).toBe(true);
    expect(d.canRedo()).toBe(true);
    expect(d.redo()).toBe(true);
    expect(d.strokes()).toHaveLength(2);
    d.undo();
    d.begin('pen', c, 5, 4, 4);
    expect(d.canRedo()).toBe(false);
  });
  test('clear can be undone with redo, oldest stroke first', () => {
    const d = createDrawing();
    expect(d.clear()).toBe(false);
    d.begin('pen', c, 2, 1, 1); d.end();
    d.begin('pen', c, 2, 2, 2); d.end();
    expect(d.clear()).toBe(true);
    expect(d.isEmpty()).toBe(true);
    d.redo();
    expect(d.strokes()[0].points[0]).toEqual([1, 1]);
    d.redo();
    expect(d.strokes()).toHaveLength(2);
  });
  test('unknown tools, colours and sizes fall back; bad points and overflow are refused', () => {
    const d = createDrawing();
    expect(d.begin('laser', 'url(x)', 99, NaN, 1)).toBe(false);
    d.begin('laser', 'url(x)', 99, 1, 1);
    const s = d.strokes()[0];
    expect(s).toMatchObject({ tool: 'pen', color: PALETTE[0].value, size: SIZES[0].value });
    expect(d.add(Infinity, 1)).toBe(false);
    for (let i = 0; i < MAX_POINTS + 5; i += 1) d.add(i + 10, 5);
    expect(s.points).toHaveLength(MAX_POINTS);
    d.end();
    expect(d.add(1, 1)).toBe(false);
    const big = createDrawing();
    for (let i = 0; i < MAX_STROKES; i += 1) big.begin('pen', c, 2, i, 0);
    expect(big.begin('pen', c, 2, 1, 1)).toBe(false);
  });
});

describe('paint', () => {
  test('fills the sheet, draws lines and dots, and erases in the sheet colour', () => {
    const d = createDrawing();
    d.begin('pen', PALETTE[5].value, 5, 1, 1); d.add(5, 5); d.end();
    d.begin('pen', PALETTE[5].value, 12, 9, 9); d.end();
    d.begin('eraser', PALETTE[5].value, 5, 2, 2); d.add(3, 3); d.end();
    const ctx = fakeCtx();
    paint(ctx, d.strokes(), 100, 80);
    const names = ctx.calls.map((x) => x[0]);
    expect(ctx.calls[0]).toEqual(['fillStyle', '#ffffff']);
    expect(ctx.calls).toContainEqual(['fillRect', 0, 0, 100, 80]);
    expect(names).toContain('arc');
    expect(ctx.calls).toContainEqual(['arc', 9, 9, 6, 0, Math.PI * 2]);
    expect(ctx.calls).toContainEqual(['lineTo', 5, 5]);
    expect(ctx.calls).toContainEqual(['lineWidth', 15]); // eraser is three times wider
    const strokeStyles = ctx.calls.filter((x) => x[0] === 'strokeStyle').map((x) => x[1]);
    expect(strokeStyles).toEqual([PALETTE[5].value, PALETTE[5].value, '#ffffff']);
  });
});

describe('drawing pad', () => {
  let ctx;
  beforeEach(() => {
    ctx = fakeCtx();
    HTMLCanvasElement.prototype.getContext = () => ctx;
    HTMLCanvasElement.prototype.toBlob = function toBlob(cb, type) { cb(new Blob(['png'], { type })); };
    document.body.innerHTML = '';
  });

  const win = { innerWidth: 1000, innerHeight: 900, File };

  function pad() {
    const p = createDrawingPad(document, win);
    document.body.append(p.el);
    p.canvas.getBoundingClientRect = () => ({ left: 10, top: 20, width: 400, height: 300 });
    p.canvas.setPointerCapture = () => {};
    return p;
  }
  const fire = (el, type, init = {}) => {
    const e = new Event(type, { cancelable: true, bubbles: true });
    Object.assign(e, init);
    el.dispatchEvent(e);
    return e;
  };
  const btn = (p, label) => p.el.querySelector(`button[aria-label="${label}"]`);

  test('builds the tools and the sheet', () => {
    const p = pad();
    expect(p.canvas.width).toBe(800);
    expect(p.canvas.height).toBe(600);
    expect(p.el.querySelectorAll('.draw-swatch')).toHaveLength(PALETTE.length);
    expect(p.el.querySelectorAll('.draw-size')).toHaveLength(SIZES.length);
    expect(btn(p, 'Pen').getAttribute('aria-pressed')).toBe('true');
    expect(btn(p, 'Undo (Ctrl+Z)').disabled).toBe(true);
    expect(btn(p, 'Clear the drawing').disabled).toBe(true);
    expect(p.isEmpty()).toBe(true);
  });

  test('a drag draws in sheet pixels even when CSS scales the canvas', () => {
    const p = pad();
    fire(p.canvas, 'pointerdown', { pointerId: 1, button: 0, clientX: 10, clientY: 20 });
    fire(p.canvas, 'pointermove', { clientX: 210, clientY: 170 });
    fire(p.canvas, 'pointerup', {});
    expect(p.model.strokes()[0].points).toEqual([[0, 0], [400, 300]]);
    expect(p.isEmpty()).toBe(false);
    expect(btn(p, 'Undo (Ctrl+Z)').disabled).toBe(false);
    fire(p.canvas, 'pointermove', { clientX: 300, clientY: 300 });
    expect(p.model.strokes()[0].points).toHaveLength(2); // not drawing any more
  });

  test('uses coalesced events when the browser has them, ignores other buttons', () => {
    const p = pad();
    fire(p.canvas, 'pointerdown', { pointerId: 1, button: 2, clientX: 10, clientY: 20 });
    expect(p.isEmpty()).toBe(true);
    fire(p.canvas, 'pointerdown', { pointerId: 1, clientX: 10, clientY: 20 });
    fire(p.canvas, 'pointermove', {
      getCoalescedEvents: () => [{ clientX: 20, clientY: 30 }, { clientX: 30, clientY: 40 }],
    });
    fire(p.canvas, 'pointercancel');
    expect(p.model.strokes()[0].points).toHaveLength(3);
  });

  test('defaults to the page, tolerates a missing pointer capture and an empty coalesced list', () => {
    const p = createDrawingPad();
    p.canvas.setPointerCapture = undefined; // not a function: the throw is swallowed too
    document.body.append(p.el);
    p.canvas.getBoundingClientRect = () => ({ left: 0, top: 0, width: p.canvas.width, height: p.canvas.height });
    fire(p.canvas, 'pointerup'); // nothing drawn yet: ignored
    fire(p.canvas, 'pointerdown', { pointerId: 1, button: 0, clientX: 1, clientY: 1 });
    fire(p.canvas, 'pointermove', { clientX: 4, clientY: 4, getCoalescedEvents: () => [] });
    fire(p.canvas, 'pointerup');
    expect(p.model.strokes()[0].points).toEqual([[1, 1], [4, 4]]);
  });

  test('a second pointer or a pointer during a stroke is ignored; a press focuses the pad', () => {
    const p = pad();
    fire(p.canvas, 'pointerdown', { pointerId: 1, isPrimary: false, clientX: 10, clientY: 20 });
    expect(p.isEmpty()).toBe(true);
    fire(p.canvas, 'pointerdown', { pointerId: 1, isPrimary: true, clientX: 10, clientY: 20 });
    fire(p.canvas, 'pointerdown', { pointerId: 2, isPrimary: true, clientX: 50, clientY: 50 });
    expect(p.model.strokes()).toHaveLength(1);
    expect(document.activeElement).toBe(p.el);
    fire(p.canvas, 'pointerup');
  });

  test('a pointer that cannot be captured still draws', () => {
    const p = pad();
    p.canvas.setPointerCapture = () => { throw new Error('InvalidPointerId'); };
    fire(p.canvas, 'pointerdown', { pointerId: 99, clientX: 10, clientY: 20 });
    fire(p.canvas, 'pointerup');
    expect(p.model.strokes()).toHaveLength(1);
  });

  test('a canvas with no layout still maps points', () => {
    const p = pad();
    p.canvas.getBoundingClientRect = () => ({ left: 0, top: 0, width: 0, height: 0 });
    fire(p.canvas, 'pointerdown', { pointerId: 1, clientX: 5, clientY: 6 });
    fire(p.canvas, 'lostpointercapture');
    expect(p.model.strokes()[0].points[0]).toEqual([5, 6]);
  });

  test('tool, colour and size choices apply to the next stroke', () => {
    const p = pad();
    btn(p, 'Eraser').click();
    expect(btn(p, 'Eraser').getAttribute('aria-pressed')).toBe('true');
    btn(p, 'Red').click();
    expect(btn(p, 'Pen').getAttribute('aria-pressed')).toBe('true');
    btn(p, 'Bold line').click();
    fire(p.canvas, 'pointerdown', { pointerId: 1, clientX: 10, clientY: 20 });
    fire(p.canvas, 'pointerup');
    expect(p.model.strokes()[0]).toMatchObject({ tool: 'pen', color: PALETTE[2].value, size: 12 });
  });

  test('undo, redo and clear by button and by keyboard', () => {
    const p = pad();
    for (let i = 0; i < 2; i += 1) {
      fire(p.canvas, 'pointerdown', { pointerId: 1, clientX: 10 + i, clientY: 20 });
      fire(p.canvas, 'pointerup');
    }
    btn(p, 'Undo (Ctrl+Z)').click();
    expect(p.model.strokes()).toHaveLength(1);
    btn(p, 'Redo (Ctrl+Shift+Z)').click();
    expect(p.model.strokes()).toHaveLength(2);
    const key = (init) => fire(p.el, 'keydown', init);
    key({ key: 'z', ctrlKey: true });
    expect(p.model.strokes()).toHaveLength(1);
    key({ key: 'Z', metaKey: true, shiftKey: true });
    expect(p.model.strokes()).toHaveLength(2);
    expect(key({ key: 'x', ctrlKey: true }).defaultPrevented).toBe(false);
    expect(key({ key: 'z' }).defaultPrevented).toBe(false);
    btn(p, 'Clear the drawing').click();
    expect(p.isEmpty()).toBe(true);
  });

  test('toBlob gives a png and fails when the canvas cannot', async () => {
    const p = pad();
    expect((await p.toBlob()).type).toBe('image/png');
    HTMLCanvasElement.prototype.toBlob = (cb) => cb(null);
    await expect(p.toBlob()).rejects.toThrow('could not make the picture');
  });

  describe('dialog', () => {
    const open = () => {
      const result = drawDialog(document, win, () => new Date(2026, 5, 1, 10, 0, 0));
      const dlg = document.querySelector('.modal.dialog');
      const canvas = dlg.querySelector('canvas');
      canvas.getBoundingClientRect = () => ({ left: 0, top: 0, width: 800, height: 600 });
      canvas.setPointerCapture = () => {};
      return { result, dlg, canvas };
    };

    test('refuses an empty drawing, then resolves a png File', async () => {
      const { result, dlg, canvas } = open();
      dlg.querySelector('button[type="submit"]').click();
      expect(dlg.querySelector('.dialog-error').textContent).toBe('Draw something first.');
      fire(canvas, 'pointerdown', { pointerId: 1, clientX: 10, clientY: 10 });
      fire(canvas, 'pointerup');
      dlg.querySelector('button[type="submit"]').click();
      const file = await result;
      expect(file.name).toBe('drawing-20260601-100000.png');
      expect(file.type).toBe('image/png');
      expect(document.querySelector('.modal.dialog')).toBeNull();
    });

    test('works with the page defaults', async () => {
      const result = drawDialog();
      const dlg = document.querySelector('.modal.dialog');
      const canvas = dlg.querySelector('canvas');
      canvas.getBoundingClientRect = () => ({ left: 0, top: 0, width: canvas.width, height: canvas.height });
      fire(canvas, 'pointerdown', { pointerId: 1, clientX: 3, clientY: 3 });
      fire(canvas, 'pointerup');
      dlg.querySelector('button[type="submit"]').click();
      expect((await result).name).toMatch(/^drawing-\d{8}-\d{6}\.png$/);
    });

    test('the pad has focus while the dialog is open', () => {
      const { dlg } = open();
      expect(document.activeElement).toBe(dlg.querySelector('.draw-pad'));
    });

    test('cancel gives null', async () => {
      const { result, dlg } = open();
      [...dlg.querySelectorAll('button')].find((b) => b.textContent === 'Cancel').click();
      expect(await result).toBeNull();
    });
  });
});
