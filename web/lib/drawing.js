/**
 * Freehand drawing (#354): the model of a drawing (strokes with undo and redo)
 * and how it is painted. No DOM: the pad in drawing-ui.js feeds it points and
 * gives it a canvas context. A drawing is saved as a PNG, never as SVG.
 */

export const PALETTE = [
  { name: 'Black', value: '#000000' },
  { name: 'Grey', value: '#6b7280' },
  { name: 'Red', value: '#dc2626' },
  { name: 'Orange', value: '#ea580c' },
  { name: 'Green', value: '#16a34a' },
  { name: 'Blue', value: '#2563eb' },
  { name: 'Purple', value: '#9333ea' },
];

export const SIZES = [
  { name: 'Fine', value: 2 },
  { name: 'Medium', value: 5 },
  { name: 'Bold', value: 12 },
];

export const BACKGROUND = '#ffffff';
export const MAX_STROKES = 2000;
export const MAX_POINTS = 5000;

const COLORS = new Set(PALETTE.map((c) => c.value));
const SIZE_VALUES = new Set(SIZES.map((s) => s.value));

const finite = (n) => Number.isFinite(n);

/** The canvas size for a viewport: a 4:3 sheet that fits a phone and stays at most 800 wide. */
export function sheetSize(viewportWidth, viewportHeight) {
  const w = Math.max(200, Math.min(800, Math.floor((viewportWidth || 800) - 56)));
  const hMax = Math.max(150, Math.floor((viewportHeight || 600) - 260));
  const h = Math.max(150, Math.min(Math.round((w * 3) / 4), hMax));
  return { width: w, height: h };
}

/** drawing-YYYYMMDD-HHMMSS.png in local time. */
export function drawingFileName(date = new Date()) {
  const p = (n) => String(n).padStart(2, '0');
  return `drawing-${date.getFullYear()}${p(date.getMonth() + 1)}${p(date.getDate())}-${p(date.getHours())}${p(date.getMinutes())}${p(date.getSeconds())}.png`;
}

/** A drawing under construction: strokes, undo and redo. */
export function createDrawing() {
  let strokes = [];
  let undone = [];
  let open = null;

  const api = {
    strokes: () => strokes,
    isEmpty: () => strokes.length === 0,
    canUndo: () => strokes.length > 0,
    canRedo: () => undone.length > 0,
    /** Start a stroke. Unknown colours and sizes fall back to the first of each list. */
    begin(tool, color, size, x, y) {
      if (!finite(x) || !finite(y) || strokes.length >= MAX_STROKES) return false;
      open = {
        tool: tool === 'eraser' ? 'eraser' : 'pen',
        color: COLORS.has(color) ? color : PALETTE[0].value,
        size: SIZE_VALUES.has(size) ? size : SIZES[0].value,
        points: [[x, y]],
      };
      strokes.push(open);
      undone = [];
      return true;
    },
    add(x, y) {
      if (!open || !finite(x) || !finite(y) || open.points.length >= MAX_POINTS) return false;
      const last = open.points[open.points.length - 1];
      if (last[0] === x && last[1] === y) return false;
      open.points.push([x, y]);
      return true;
    },
    end() {
      open = null;
    },
    undo() {
      open = null;
      const s = strokes.pop();
      if (!s) return false;
      undone.push(s);
      return true;
    },
    redo() {
      const s = undone.pop();
      if (!s) return false;
      strokes.push(s);
      return true;
    },
    clear() {
      open = null;
      if (strokes.length === 0) return false;
      undone = strokes.slice().reverse(); // clearing can be undone with redo: the oldest stroke comes back first
      strokes = [];
      return true;
    },
  };
  return api;
}

/** Paint a white sheet and the strokes. The eraser paints the sheet colour. */
export function paint(ctx, strokes, width, height) {
  ctx.fillStyle = BACKGROUND;
  ctx.fillRect(0, 0, width, height);
  ctx.lineCap = 'round';
  ctx.lineJoin = 'round';
  for (const s of strokes) {
    const color = s.tool === 'eraser' ? BACKGROUND : s.color;
    const size = s.tool === 'eraser' ? s.size * 3 : s.size;
    ctx.strokeStyle = color;
    ctx.fillStyle = color;
    ctx.lineWidth = size;
    if (s.points.length === 1) {
      ctx.beginPath();
      ctx.arc(s.points[0][0], s.points[0][1], size / 2, 0, Math.PI * 2);
      ctx.fill();
      continue;
    }
    ctx.beginPath();
    ctx.moveTo(s.points[0][0], s.points[0][1]);
    for (let i = 1; i < s.points.length; i += 1) ctx.lineTo(s.points[i][0], s.points[i][1]);
    ctx.stroke();
  }
}
