- Paths are relative to the binding's `base_url`; an absolute URL is rejected, so a flow cannot reach a host the environment did not bind.
- Give at most one body source: `json=`, `body=`, `form=` or `files=`; `form=` may go with `files=` for a multipart upload. Anything else is an author error.
- Upload a repo resource with `files={"f": resource("@resources/x.pdf")}`.
- Response headers have lowercased names. `json()` fails with the body cited when it is not JSON.
- `with_headers({...})` returns a new surface with extra headers, so a token from `setup` applies without changing shared state. Values under sensitive header names are registered for redaction automatically.

### Redirects

- `follow_redirects` follows same-origin redirects only. Same origin means the scheme, hostname and port all match the request being redirected. A missing port counts as the scheme's default (80 or 443), and scheme and hostname are compared case-insensitively. There are no exceptions: an http to https upgrade on the same host is cross-origin.
- Origins are compared at every hop. A chain that starts same-origin and then leaves is refused at the hop that leaves. A relative `Location` is always same-origin.
- A cross-origin redirect is never followed, so the binding's headers never reach an origin the environment did not bind.
  - Under `check=True` the call fails as a protocol failure (verdict `fail`). The message gives the status and the refused `Location`.
  - Under `check=False` the 3xx is returned unfollowed, with its `Location` header readable.
- The evidence records the refused URL as `redirect_refused` in the call's detail, and the 3xx as its result.
- Same-origin redirects are capped at {{MAX_REDIRECTS}}. `follow_redirects: false` returns the first 3xx.
