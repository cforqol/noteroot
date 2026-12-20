/**
 * Remote images are refused by the Content-Security-Policy unless the server
 * lists the host (NOTEROOT_IMAGE_HOSTS, #346). The browser then shows a broken
 * image with no explanation. This marks such an image so the note says why:
 * it gets the class `img-blocked` and a title with the host.
 */

/** The host of a blocked URI, or '' when it is not an http(s) URL. */
export function blockedHost(uri) {
  try {
    const u = new URL(uri);
    return u.protocol === 'https:' || u.protocol === 'http:' ? u.host : '';
  } catch {
    return '';
  }
}

/**
 * @param {Document} doc
 * @returns {() => void} removes the listener
 */
export function installBlockedImageMarker(doc) {
  const onViolation = (e) => {
    if (e.effectiveDirective !== 'img-src') return;
    const host = blockedHost(e.blockedURI);
    if (!host) return;
    for (const img of doc.querySelectorAll('img')) {
      if (img.src !== e.blockedURI) continue;
      img.classList.add('img-blocked');
      img.title = `Remote image from ${host} is blocked by this server (ask the administrator to add it to NOTEROOT_IMAGE_HOSTS)`;
    }
  };
  doc.addEventListener('securitypolicyviolation', onViolation);
  return () => doc.removeEventListener('securitypolicyviolation', onViolation);
}
