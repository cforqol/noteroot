// A text put into the plain editor after it was opened: the conflict banner's
// Reload and the draft Restore (#394).
//
// The text is the whole note as the server holds it, header block included,
// exactly what a normal open shows. Only the caret makes the difference: the
// value is set while the Reload/Restore button had the focus, so the next
// typed character landed at position 0, in front of the header, and the save
// then added a second header block. The caret goes to the end (after the
// header, where a typed character is body text) and the view to the top.
//
// The native undo history goes too (#395): a plain value assignment keeps it,
// so Ctrl+Z then Ctrl+Shift+Z could put the discarded text back in the box,
// where the next autosave would write it. Neither does setRangeText. Taking
// the element out of the document and putting it back at the same place makes
// the browser drop the undo entries of a removed element; the element itself
// (listeners, id) stays the same.

/**
 * @param {HTMLTextAreaElement|null} ta
 * @param {string} text
 */
export function loadTextareaText(ta, text) {
  if (!ta) return;
  ta.value = text;
  const parent = ta.parentNode;
  if (parent) {
    const next = ta.nextSibling;
    parent.removeChild(ta);
    parent.insertBefore(ta, next);
  }
  ta.focus({ preventScroll: true });
  ta.setSelectionRange(text.length, text.length);
  ta.scrollTop = 0;
}
