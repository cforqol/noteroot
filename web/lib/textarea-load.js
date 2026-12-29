// A text put into the plain editor after it was opened: the conflict banner's
// Reload and the draft Restore (#394).
//
// The text is the whole note as the server holds it, header block included,
// exactly what a normal open shows. Only the caret makes the difference: the
// value is set while the Reload/Restore button had the focus, so the next
// typed character landed at position 0, in front of the header, and the save
// then added a second header block. The caret goes to the end (after the
// header, where a typed character is body text) and the view to the top.

/**
 * @param {HTMLTextAreaElement|null} ta
 * @param {string} text
 */
export function loadTextareaText(ta, text) {
  if (!ta) return;
  ta.value = text;
  ta.focus({ preventScroll: true });
  ta.setSelectionRange(text.length, text.length);
  ta.scrollTop = 0;
}
