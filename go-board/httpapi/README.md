# `httpapi`

`Handler` serves the board's HTTP protocol on an `http.Handler`:

```go
handler := httpapi.Handler(backend, httpapi.Config{
    Issuers: []httpapi.OIDCIssuer{{
        Issuer: "https://issuer.example.com",
        Audience: "https://board.example.com/api/board",
    }},
    ResolveClaims: resolveVerifiedClaims,
    AccessPolicy: accessForIdentity,
})
```

The package uses only the Go standard library. OIDC discovery (unless
`JWKSURL` is set) and JWKS are fetched over HTTPS (HTTP is allowed only for
loopback issuers and keys) and cached for five minutes.
JWT signatures, issuer, exact audience, expiration, and optional `nbf`/`iat`
are checked before claims reach `ResolveClaims`. Supported signature algorithms
are RS256/384/512, PS256/384/512, ES256/384/512, and EdDSA. Configure one audience per issuer.

## Trust boundaries

- `Authorization: Bearer` is accepted only when a configured issuer verifies
  its signature and token claims. `ResolveClaims` must derive the principal,
  author, and actor from those verified claims.
- `AccessPolicy` is mandatory when any authentication mechanism is configured.
  It computes the caller's permissions. Return explicit channel permissions;
  `{"*": ["manage"]}` represents full access. An empty result is treated as
  explicit deny because the backend contract otherwise interprets an empty
  permission map as unrestricted.
- Local-user authentication is opt-in through `LocalUser`. The callback must
  validate a trusted credential, such as a local token file; it must not trust
  an arbitrary username header.
- Tailscale authentication is opt-in through `TailscaleWhoIs`, which must query
  a trusted local WhoIs service. The HTTP handler never trusts
  `Tailscale-User-Login` (or another self-asserted Tailscale header). The
  callback's login is syntax-checked before creating a
  `tailscale:user:<login>` principal.
- `X-Board-Profile` selects a profile and optional avatar only after caller
  verification. `X-Board-As: agent via user` is accepted only when `user`
  matches the verified principal's ID, handle, or name. Neither header can
  alter principal identity or authorization. `X-Board-Can` can only narrow
  permissions.
- Backend errors with a `*board.Error` are returned as
  `{ "error": { "code": "...", "message": "...", "hint": "..." } }`;
  unexpected errors are deliberately not exposed to clients.

The handler passes the HTTP request context to every backend call. Long-poll
calls (including task claiming) therefore stop when the client disconnects.
`Accept: text/event-stream` on `GET /events` switches to SSE; it resumes from
`after` or `Last-Event-ID`, emits cursor IDs, and ends on cancellation or the
configured stream limit.

The adapter implements routes for every operation in `board.Backend`. Routes
that have no corresponding method in that interface (for example the direct
message-to-sync-target write) are not implemented by this adapter.
