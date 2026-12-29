// Keeps the autosave header restamp (`updated:`) out of the user-visible
// undo history of the plain editor (#389).
//
// The restamp is applied with execCommand so Undo keeps working after a
// save, but the browser records it as its own undo step: the first Undo
// after an autosave then only reverted the timestamp and the typed text
// stayed. The tracker remembers the last restamp (text before and after).
// When an undo leaves the buffer exactly at the pre-restamp text, only the
// restamp went, so a second native undo takes the user's edit too; Redo
// does the same in the other direction. This covers the toolbar and the
// keyboard action (undo/redo) and the native Ctrl+Z, which arrives as a
// historyUndo input event. Anything unexpected (a different value, no
// execCommand) leaves the single native step.

// exec runs a native editing command ("undo" / "redo") and returns success.
export function createRestampUndo(exec = (cmd) => document.execCommand(cmd)) {
  let restamp = null; // { before, after }: the restamp is the newest undo step
  let redoStamp = null; // the same restamp, sitting on top of the redo stack
  let busy = false; // our own undo/redo fire input events: not user edits

  const run = (cmd) => {
    try {
      return Boolean(exec(cmd));
    } catch {
      return false;
    }
  };
  const guarded = (fn) => {
    busy = true;
    try {
      return fn();
    } finally {
      busy = false;
    }
  };
  // After a native undo: if only the restamp went, take the user's edit too.
  const settleUndo = (ta) => {
    const stamp = restamp;
    restamp = null;
    redoStamp = null;
    if (stamp && ta.value === stamp.before && run("undo")) redoStamp = stamp;
  };
  const settleRedo = (ta) => {
    const stamp = redoStamp;
    redoStamp = null;
    if (stamp && ta.value === stamp.before) run("redo");
  };

  return {
    // Forget the remembered note text (editor closed or switched): the
    // tracker must not keep the text of a note, encrypted or not, alive.
    reset() {
      restamp = null;
      redoStamp = null;
    },
    noteRestamp(before, after) {
      restamp = before === after ? null : { before, after };
      redoStamp = null;
    },
    // Every input event of the editor. Native Ctrl+Z and Ctrl+Y arrive as
    // historyUndo and historyRedo; anything else buries the restamp under a
    // newer step. Events fired by our own undo/redo are ignored.
    onInput(inputType, ta) {
      if (busy) return;
      if (inputType === "historyUndo") guarded(() => settleUndo(ta));
      else if (inputType === "historyRedo") guarded(() => settleRedo(ta));
      else {
        restamp = null;
        redoStamp = null;
      }
    },
    // Toolbar and keyboard-action entry points.
    undo(ta) {
      return guarded(() => {
        const ok = run("undo");
        if (ok) settleUndo(ta);
        return ok;
      });
    },
    redo(ta) {
      return guarded(() => {
        const ok = run("redo");
        if (ok) settleRedo(ta);
        return ok;
      });
    },
  };
}
