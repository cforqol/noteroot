// Helpers for the phone layout (#83): the search dialog's live results and
// the single note-actions dropdown that replaces Copy / History / Edit.

/** Menu items for the note-actions dropdown, in display order. */
export function noteActionItems({ copy, history, edit, autoscroll }) {
  return [
    ...(copy ? [{ icon: "copy", label: "Copy", onSelect: copy }] : []),
    { icon: "clock-rotate-left", label: "History", onSelect: history },
    ...(autoscroll ? [{ icon: autoscroll.running ? "pause" : "play", label: autoscroll.running ? "Stop scrolling" : "Scroll", onSelect: autoscroll.toggle }] : []),
    ...(edit ? [{ icon: "pen", label: "Edit", onSelect: edit }] : []),
  ];
}

/**
 * Fill `box` with search hits. A null `hits` (blank query) clears it.
 * Snippets are server-sanitized: only <b> survives.
 */
export function renderSearchResults(box, hits, query, onPick) {
  if (!hits) { box.replaceChildren(); return; }
  if (!hits.length) {
    const p = document.createElement("p");
    p.className = "muted";
    p.textContent = `No matches for “${query}”.`;
    box.replaceChildren(p);
    return;
  }
  const frag = document.createDocumentFragment();
  for (const hit of hits) {
    const b = document.createElement("button");
    b.className = "node hit";
    const title = document.createElement("div");
    title.className = "hit-title";
    title.textContent = hit.title || hit.path;
    const snippet = document.createElement("div");
    snippet.className = "hit-snippet";
    snippet.innerHTML = hit.snippet;
    const path = document.createElement("div");
    path.className = "muted";
    path.textContent = hit.path;
    b.append(title, snippet, path);
    b.onclick = () => onPick(hit.path);
    frag.append(b);
  }
  box.replaceChildren(frag);
}

export function debounce(fn, ms) {
  let t;
  return (...args) => {
    clearTimeout(t);
    t = setTimeout(() => fn(...args), ms);
  };
}
