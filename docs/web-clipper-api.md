# Web clipper contract (#174)

noteroot does not ship a browser extension. A clipper (an extension, a
bookmarklet, a phone share target) lives in its own project and talks to the
public token API below. The server never fetches the page for it: the clipper
downloads the page and its images itself and uploads them, so every image goes
through the resource policy, quota and journal, and a note never has to link to
a remote host (remote images are blocked by the Content-Security-Policy unless
the operator lists the host in `NOTEROOT_IMAGE_HOSTS`).

## Token

Create a token in Settings → Integrations (or `POST /n/{slug}/tokens`) with the
narrowest scopes that work:

```
resources:write note:write:clips/*
```

`resources:write` uploads images; `note:write:clips/*` lets the token create
notes only under `clips/`. The token cannot read notes, resources or the tree.
Send it as `Authorization: Bearer <token>`. The clipper runs outside the page's
origin: an extension with host permission for the server, or a request from a
phone app, is not subject to CORS; a bearer request carries no browser session
and needs no CSRF Origin header.

## Steps

1. **Fetch and convert** the page in the clipper: take the article HTML,
   convert it to Markdown, collect the `<img>` URLs (absolute them against the
   page URL).
2. **Upload each image**: `POST /api/v1/n/{slug}/resources?filename=<name>`
   with the image bytes as the body and the image's `Content-Type`, or as
   `multipart/form-data` with a `file` field. The answer is `201` with
   `{"id", "sha", "filename", "size", "mime", "created"}`; `created: false`
   means the same bytes were already stored (uploads are content addressed, so
   repeating one is safe). Refused: a type the resource policy does not allow
   (SVG always), a file over the size limit (`413`), a full notebook quota
   (`507`). A refused image is best left as its remote link (it will show as a
   blocked image unless the host is allowed) or dropped; do not fail the clip.
3. **Rewrite the links** in the Markdown to `/n/{slug}/resources/{sha}`.
4. **Create the note**: `PUT /api/v1/n/{slug}/note?path=clips/<name>.md` with
   `If-None-Match: *` (create only: `412` if the name is taken, then pick another
   name such as `<name> (2).md`) and an `Idempotency-Key` header so a retry after
   a lost answer cannot create a second note. The body is the Markdown text with
   optional frontmatter:

   ```
   ---
   title: Page title
   url: https://example.com/article
   tags: [clip]
   ---

   # Page title
   ...
   ```

   `url` and `title` are read by noteroot (the note list and search); `tags`
   become notebook tags. The server adds the note `id` itself.

## Limits to design for

- A note is capped at the vault read limit; split or truncate a very long page.
- Resource uploads follow the server's policy (maximum size, allowed MIME types,
  quota); read `GET /api/v1/n/{slug}/resources/stats` with a token that also has
  `resources:read` if the clipper wants to show usage.
- A locked or encrypted (locked) notebook answers `423`; ask the user to unlock
  it in the app.
- Do not send credentials, cookies or other personal data from the page: clip
  the readable content only.
