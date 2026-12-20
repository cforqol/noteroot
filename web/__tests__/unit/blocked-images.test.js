/**
 * A remote image the CSP refuses says why (#346).
 */
import { blockedHost, installBlockedImageMarker } from '../../lib/blocked-images.js';

function violation(doc, props) {
  const e = new Event('securitypolicyviolation', { bubbles: true });
  Object.assign(e, props);
  doc.dispatchEvent(e);
}

beforeEach(() => {
  document.body.innerHTML = '<div id="note"><img id="a" src="https://img.example.com/x.png"><img id="b" src="/n/work/resources/abc"></div>';
});

test('blockedHost reads http(s) hosts only', () => {
  expect(blockedHost('https://img.example.com/x.png?q=1')).toBe('img.example.com');
  expect(blockedHost('http://host:8080/a')).toBe('host:8080');
  expect(blockedHost('data:image/png;base64,AAAA')).toBe('');
  expect(blockedHost('inline')).toBe('');
  expect(blockedHost('')).toBe('');
});

test('a refused remote image is marked with its host', () => {
  const off = installBlockedImageMarker(document);
  violation(document, { effectiveDirective: 'img-src', blockedURI: 'https://img.example.com/x.png' });
  const a = document.getElementById('a');
  expect(a.classList.contains('img-blocked')).toBe(true);
  expect(a.title).toContain('img.example.com');
  expect(a.title).toContain('NOTEROOT_IMAGE_HOSTS');
  expect(document.getElementById('b').classList.contains('img-blocked')).toBe(false);
  off();
});

test('other directives, non-http URIs and unknown images change nothing; removing the listener stops it', () => {
  const off = installBlockedImageMarker(document);
  violation(document, { effectiveDirective: 'script-src', blockedURI: 'https://img.example.com/x.png' });
  violation(document, { effectiveDirective: 'img-src', blockedURI: 'data' });
  violation(document, { effectiveDirective: 'img-src', blockedURI: 'https://other.example.com/y.png' });
  expect(document.querySelector('.img-blocked')).toBeNull();
  off();
  violation(document, { effectiveDirective: 'img-src', blockedURI: 'https://img.example.com/x.png' });
  expect(document.querySelector('.img-blocked')).toBeNull();
});
