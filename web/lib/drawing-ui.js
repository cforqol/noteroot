/**
 * The drawing pad (#354): a canvas with pen, eraser, colours, sizes, undo and
 * redo for mouse, touch and stylus. The dialog hands back a PNG File that the
 * editor uploads like any other attachment. The strokes live in drawing.js.
 */

import { setIcon } from './icons.js';
import { formDialog } from './dialog.js';
import {
  PALETTE, SIZES, createDrawing, paint, sheetSize, drawingFileName,
} from './drawing.js';

function node(doc, tag, className, text) {
  const e = doc.createElement(tag);
  e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}

function button(doc, label, icon, className = 'btn small ghost') {
  const b = node(doc, 'button', className);
  setIcon(b, icon);
  b.type = 'button';
  b.setAttribute('aria-label', label);
  b.title = label;
  return b;
}

/** Build the pad. `win` supplies the viewport size. */
export function createDrawingPad(doc = document, win = window) {
  const model = createDrawing();
  const { width, height } = sheetSize(win.innerWidth, win.innerHeight);
  let tool = 'pen';
  let color = PALETTE[0].value;
  let size = SIZES[1].value;

  const root = node(doc, 'div', 'draw-pad');
  root.tabIndex = -1;
  const bar = node(doc, 'div', 'draw-bar');
  bar.setAttribute('role', 'toolbar');
  bar.setAttribute('aria-label', 'Drawing tools');
  const canvas = node(doc, 'canvas', 'draw-canvas');
  canvas.width = width;
  canvas.height = height;
  canvas.setAttribute('role', 'img');
  canvas.setAttribute('aria-label', 'Drawing area');
  const ctx = canvas.getContext('2d');

  const redraw = () => paint(ctx, model.strokes(), width, height);

  const penBtn = button(doc, 'Pen', 'pen');
  const eraserBtn = button(doc, 'Eraser', 'eraser');
  const swatches = PALETTE.map((c) => {
    const b = button(doc, c.name, '', 'draw-swatch');
    b.style.background = c.value;
    b.dataset.color = c.value;
    return b;
  });
  const sizeBtns = SIZES.map((s) => {
    const b = button(doc, `${s.name} line`, '', 'draw-size');
    b.dataset.size = String(s.value);
    const dot = node(doc, 'span', 'draw-dot');
    dot.style.width = dot.style.height = `${Math.min(s.value + 2, 16)}px`;
    b.append(dot);
    return b;
  });
  const undoBtn = button(doc, 'Undo (Ctrl+Z)', 'rotate-left');
  const redoBtn = button(doc, 'Redo (Ctrl+Shift+Z)', 'rotate-right');
  const clearBtn = button(doc, 'Clear the drawing', 'Clear', 'btn small ghost');
  clearBtn.textContent = 'Clear';

  const sync = () => {
    penBtn.setAttribute('aria-pressed', String(tool === 'pen'));
    eraserBtn.setAttribute('aria-pressed', String(tool === 'eraser'));
    for (const b of swatches) b.setAttribute('aria-pressed', String(b.dataset.color === color));
    for (const b of sizeBtns) b.setAttribute('aria-pressed', String(Number(b.dataset.size) === size));
    undoBtn.disabled = !model.canUndo();
    redoBtn.disabled = !model.canRedo();
    clearBtn.disabled = model.isEmpty();
  };

  penBtn.addEventListener('click', () => { tool = 'pen'; sync(); });
  eraserBtn.addEventListener('click', () => { tool = 'eraser'; sync(); });
  for (const b of swatches) b.addEventListener('click', () => { color = b.dataset.color; tool = 'pen'; sync(); });
  for (const b of sizeBtns) b.addEventListener('click', () => { size = Number(b.dataset.size); sync(); });
  const act = (fn) => () => { fn(); redraw(); sync(); };
  undoBtn.addEventListener('click', act(() => model.undo()));
  redoBtn.addEventListener('click', act(() => model.redo()));
  clearBtn.addEventListener('click', act(() => model.clear()));

  bar.append(penBtn, eraserBtn, ...swatches, ...sizeBtns, undoBtn, redoBtn, clearBtn);

  // Pointer position in sheet pixels, whatever size CSS gives the canvas.
  const at = (e) => {
    const r = canvas.getBoundingClientRect();
    const sx = r.width > 0 ? width / r.width : 1;
    const sy = r.height > 0 ? height / r.height : 1;
    return [Math.round((e.clientX - r.left) * sx * 10) / 10, Math.round((e.clientY - r.top) * sy * 10) / 10];
  };
  let drawing = false;
  canvas.addEventListener('pointerdown', (e) => {
    if (drawing || e.isPrimary === false || (e.button !== undefined && e.button > 0)) return;
    e.preventDefault();
    root.focus(); // so Ctrl+Z reaches the pad
    try {
      canvas.setPointerCapture(e.pointerId); // keeps the stroke when the pen leaves the sheet
    } catch {
      /* a pointer that is already gone: the stroke still starts */
    }
    const [x, y] = at(e);
    drawing = model.begin(tool, color, size, x, y);
    redraw();
    sync();
  });
  canvas.addEventListener('pointermove', (e) => {
    if (!drawing) return;
    const events = e.getCoalescedEvents ? e.getCoalescedEvents() : [];
    for (const ev of events.length ? events : [e]) {
      const [x, y] = at(ev);
      model.add(x, y);
    }
    redraw();
  });
  const finish = () => {
    if (!drawing) return;
    drawing = false;
    model.end();
    sync();
  };
  canvas.addEventListener('pointerup', finish);
  canvas.addEventListener('pointercancel', finish);
  canvas.addEventListener('lostpointercapture', finish);

  root.addEventListener('keydown', (e) => {
    if (!(e.ctrlKey || e.metaKey) || e.key.toLowerCase() !== 'z') return;
    e.preventDefault();
    if (e.shiftKey) model.redo(); else model.undo();
    redraw();
    sync();
  });

  root.append(bar, canvas);
  redraw();
  sync();

  return {
    el: root,
    canvas,
    model,
    isEmpty: () => model.isEmpty(),
    /** The drawing as a PNG blob. */
    toBlob: () => new Promise((resolve, reject) => {
      canvas.toBlob((b) => (b ? resolve(b) : reject(new Error('could not make the picture'))), 'image/png');
    }),
  };
}

/** Open the drawing dialog. Resolves with a PNG File, or null when cancelled. */
export async function drawDialog(doc = document, win = window, now = () => new Date()) {
  const pad = createDrawingPad(doc, win);
  const shown = formDialog({
    title: 'Draw',
    message: 'Draw with a mouse, a finger or a pen. The picture is saved as a PNG and linked in the note.',
    extra: pad.el,
    okLabel: 'Insert',
    wide: true,
    validate: () => (pad.isEmpty() ? 'Draw something first.' : null),
  }, doc);
  pad.el.focus(); // the dialog is up: shortcuts work at once
  const res = await shown;
  if (!res) return null;
  const blob = await pad.toBlob();
  return new win.File([blob], drawingFileName(now()), { type: 'image/png' });
}
