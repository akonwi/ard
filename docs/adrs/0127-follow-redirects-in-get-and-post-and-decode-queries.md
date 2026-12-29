# 0127: Follow redirects in `get` and `post`, and decode queries

## Status

Accepted

## Context

The native `ard/http` client returned a 302 as it was, so
`http::get("http://example.com")` gave an empty page wherever a site
sends its visitors on. A server was handed its query as the text that
was sent, `q=ard+lang&tag=a%2Fb`, and every handler had to split and
decode it.

Go's client follows up to ten redirects unless told otherwise, and so do
Python's `requests` and a browser's `fetch`. curl and Rust's `hyper` do
not follow any; `reqwest` follows ten.

## Decision

- **`get` and `post` follow up to ten redirects** and fail when sent on
  once more. They are the calls for "give me what is there".
- **`send` follows none unless asked**: `send(request, redirects: 5)`. It
  is the call for a program that wants to see each response.
- **A request sent on becomes a `GET` with no body**, except after 307
  and 308, which exist to say "the same request again". This is what
  browsers do with 301 and 302, whatever their first definition said.
- **`Authorization` and `Cookie` are left out for another host**, so a
  secret meant for one site is not handed to one it names.
- **`Location` is resolved against the address asked**: in full, without
  a scheme, from the root, beside the path, or a query alone. Dots in a
  path, `../`, are left for the server.
- **Decoding is `unescape` and `escape`, and `parse_query` for a whole
  query or form**, with `request.param(name)` for the common case of one
  value. `parse_query` reads `+` as a space, since forms write it so;
  `unescape` does not, since in a path `+` is a plus. `Request.path` and
  `Request.query` stay as they were sent, so nothing is decoded twice and
  a `%2F` in a path is still told from a `/`.

## Consequences

- A response does not say which address it came from in the end.
- A redirect to `https://` fails, as any `https://` address does.
