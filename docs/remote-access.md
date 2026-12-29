# Remote access

To stream away from home, the **Base URL** you set in **General** (under Settings) must be reachable from the device running your Stremio client — the manifest, catalog and video URLs your client uses are all built from it. StreamNZB itself serves plain HTTP; if you want HTTPS, terminate TLS in front of it with a reverse proxy.

The playback path moves a lot of data continuously, so how you expose the server matters more than for a typical web app. Options, in order of recommendation:

## VPN (recommended): Tailscale or WireGuard

The simplest safe setup. Nothing is exposed to the internet, and throughput is limited only by your line.

- **Tailscale** — install it on the server and on each client device, then set the Base URL to the server's Tailscale IP, e.g. `http://100.64.0.1:7000`. Plain HTTP is fine here: the tunnel is already encrypted.
- **WireGuard** — same idea with a self-hosted tunnel; use the server's VPN address as the Base URL.

## Reverse proxy with HTTPS

For access without a VPN, put a reverse proxy with a real domain in front of StreamNZB on a directly reachable host, and set the Base URL to `https://streamnzb.example.com`.

**Caddy** (automatic HTTPS):

```
streamnzb.example.com {
    reverse_proxy localhost:7000
}
```

**nginx** — the two settings that matter for streaming are buffering and timeouts, and the dashboard needs its WebSocket (`/api/ws`) passed on:

```nginx
# http { } block: ask for an upgrade only when the browser did
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    server_name streamnzb.example.com;
    listen 443 ssl;
    # ssl_certificate ...; ssl_certificate_key ...;

    location / {
        proxy_pass http://127.0.0.1:7000;
        proxy_http_version 1.1;
        proxy_set_header Host $http_host;             # $http_host keeps the port; $host drops it
        proxy_set_header X-Forwarded-Host $http_host; # overwrite, never pass the client's copy through
        proxy_set_header X-Forwarded-Proto $scheme;   # marks the login cookie Secure
        proxy_set_header Upgrade $http_upgrade;       # these two pass WebSockets on
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;        # stream video through, don't spool it
        proxy_read_timeout 1h;      # playback connections are long-lived
    }
}
```

StreamNZB reads `X-Forwarded-Proto` to tell whether the browser reached it over HTTPS, and marks the admin session cookie `Secure` when it did — so the browser will not send that cookie back over plain HTTP. Caddy sets the header on its own; nginx needs the line above. Without it, everything still works, the cookie simply misses a protection it could have had.

A Jellyfin client's [Quick Connect](jellyfin.md#quick-connect) poll puts a sign-in secret in its query string, and nginx's access log records the query. To skip just that request and keep logging the rest, add a `map` in the `http` block and an `if=` to the `access_log` you already use:

```nginx
# http { } block: $uri is the path without its query, matched without regard to case
map $uri $log_request {
    ~*^/jellyfin/(emby/)?quickconnect/connect/?$  0;
    default                                        1;
}

# server { } block, on your existing access_log line
access_log /var/log/nginx/access.log combined if=$log_request;
```

The session cookie holds a login session of its own, not your admin token. **Log out** ends that session on the server, so a copy of the cookie stops working too, and changing the admin password ends every other browser's session while keeping the one you changed it from. Sessions last seven days and survive a restart. The admin token itself never changes — API scripts, Home Assistant and Newznab download links built on it keep working.

The cookie is `SameSite=Strict`, but a page served from another port of the same host counts as the same *site* to the browser and would get the cookie attached. So a cookie-authenticated request that changes something, and the WebSocket handshake, are also refused unless the browser marks them `Sec-Fetch-Site: same-origin` (or a direct navigation). The admin password change asks for the current password on the server too, except on the forced reset right after a first login.

## Behind a reverse-proxy login (Authelia, Authentik)

If the proxy in front of StreamNZB already asks for a login — Authelia, Authentik, oauth2-proxy and similar — the dashboard's own login is a second door behind the first. Its session lasts seven days, so every week it asks for the admin password again even though the proxy already checked who you are. Trusted-proxy authentication removes that second door.

Two settings, both required (`config.json` or environment):

```
trusted_proxy_auth_header: Remote-User      # TRUSTED_PROXY_AUTH_HEADER
trusted_proxies: ["172.18.0.0/16"]          # TRUSTED_PROXIES=172.18.0.0/16
```

A request that arrives **from one of those addresses** and **carries that header with a name in it** is treated as the admin. Everything else — a request from any other address, or one without the header — still gets the normal login, so a proxy that is down or bypassed leaves the dashboard as locked as it was. Setting only one of the two, a blank entry, a catch-all network such as `0.0.0.0/0`, or a header name no proxy could send is refused when saved from the dashboard; the same values arriving from the environment leave the feature off with a warning in the log.

The address list is the security boundary. The header alone proves nothing, because anyone who can reach the listener directly can write one; the proxy's address is what an outsider cannot forge. Two rules follow:

- List only the proxy. On Docker that is the network the proxy container sits on (`docker network inspect <name>` shows the subnet), not `0.0.0.0/0`.
- **Do not publish StreamNZB's port** (`ports:` in compose, `-p` on the command line) when this is on. Docker's port forwarding rewrites every outside connection to the bridge gateway address, which sits inside the network you just trusted, so a published port turns "the proxy" into "anyone on the internet". The same holds for a proxy on `127.0.0.1` if the port is also bound on loopback. Let the proxy reach StreamNZB over the Docker network only. StreamNZB logs the trusted list at startup so it can be checked against the listen address.
- **The proxy must strip the identity header from every request it does not authenticate.** Bypass rules are the trap: Stremio addon paths need them, and a bypassed request still arrives from the proxy's address. Authelia behind Traefik's `forwardAuth` is safe — Traefik deletes each `authResponseHeaders` name before copying Authelia's answer, on bypassed requests too. Caddy's `forward_auth copy_headers` and nginx's `auth_request_set` only copy headers that are present and leave the client's own copy alone on a bypass, so with those add an unconditional delete at the edge (`request_header -Remote-User` in Caddy, `proxy_set_header Remote-User "";` before the auth block in nginx). Whatever the proxy, keep `/api/` out of every bypass rule.

Two things the proxy must do for writes to work. It must pass the identity header through, and it must tell StreamNZB the host the browser addressed, port included: either leave `Host` as the browser sent it (Traefik and Caddy do this by default; nginx needs `proxy_set_header Host $http_host;` — `$http_host` keeps a non-standard port, `$host` drops it) or **set** `X-Forwarded-Host` itself, overwriting anything the client sent (Traefik and Caddy do; nginx only with `proxy_set_header X-Forwarded-Host $http_host;`). A forwarded host the proxy merely passes through from the client is not trustworthy and must not be relied on. A proxy that rewrites `Host` and sets nothing makes every browser `Origin` look foreign, and the dashboard then loads normally but answers every save and the live stats socket with a login screen; the refusal is logged at Warn (rate-limited, the rest at Debug) with the origin and host it compared.

Traefik with Authelia's `forwardAuth` middleware:

```yaml
http:
  middlewares:
    authelia:
      forwardAuth:
        address: http://authelia:9091/api/authz/forward-auth
        trustForwardHeader: true   # only safe with entryPoints.<name>.forwardedHeaders.trustedIPs set to the upstream proxy
        authResponseHeaders:
          - Remote-User
          - Remote-Groups
          - Remote-Email
          - Remote-Name
```

A request that presents its own credential — `Authorization: Bearer` or `?token=` — is judged on that credential alone and never lifted to the admin by the proxy. `trustForwardHeader` makes Traefik pass the client's `X-Forwarded-*` headers to Authelia; that is only safe when the entry point's `forwardedHeaders.trustedIPs` names the proxy in front of Traefik, or when Traefik itself is the edge and the setting is left off. Authelia writes `Remote-User` on every request it lets through and strips whatever the client sent, which is exactly the property this relies on. Authentik uses `X-authentik-username`; oauth2-proxy uses `X-Forwarded-User` when `--set-xauthrequest` is on. Put that header name in `trusted_proxy_auth_header`.

Cross-site requests: the dashboard's own session cookie is `SameSite=Strict`, which is what stops another site from making your browser change settings. A proxy identity has no cookie of its own, so StreamNZB rebuilds that guarantee from the browser's own fetch metadata: a state-changing request marked `Sec-Fetch-Site: cross-site` or carrying an `Origin` for a different host gets no proxy identity and is refused. Reads are unaffected, and scripts behind the proxy that send neither header keep working. A WebSocket handshake counts as a write for this purpose, since the socket it opens is readable by the page that opened it. The one gap left open on purpose: a browser old enough to send neither `Sec-Fetch-Site` nor `Origin` on a cross-site form post — Safari before 16.4 — is indistinguishable from a script and is let through; keeping scripts working was judged worth that residue.

What stays the same: the Stremio addon and stream URLs are unaffected (they carry their own tokens), the admin password still exists and still works, `/api/login` still answers, and a bearer token still works for scripts. The admin token is never returned to a proxy-vouched request, so revoking the person at the proxy revokes their access. The **Log out** button clears StreamNZB's cookie only; the next request is vouched for again by the proxy, so to actually sign out, sign out of the proxy.

## Single sign-on with OpenID Connect

The dashboard can offer **Sign in with SSO** next to the password login. An OpenID Connect provider you run (Authelia, Authentik, Keycloak and the like) signs you in, and members of one group you name become the StreamNZB admin. It covers the dashboard only: Stremio, Jellyfin, Newznab and NNTP clients keep their own credentials. This is separate from the trusted-proxy login above, and you need only one of the two.

It is set by environment variables only, read once at startup, so restart after changing them:

| Variable | Meaning |
|---|---|
| `OIDC_ENABLED` | `true` turns the feature on. Default `false` |
| `OIDC_ISSUER` | The provider's issuer URL, `https`, exactly as it publishes it (a trailing slash counts) |
| `OIDC_CLIENT_ID` | Client ID registered at the provider |
| `OIDC_CLIENT_SECRET` | That client's secret. The client must be confidential |
| `OIDC_REDIRECT_URI` | The public `https` address of the callback, ending in `/api/auth/oidc/callback` |
| `OIDC_ADMIN_GROUP` | Members of this group are the admin. Matched exactly, including case |

If one is missing or invalid, StreamNZB logs which and runs with SSO off; the password login is not affected.

```sh
OIDC_ENABLED=true
OIDC_ISSUER=https://auth.example.com
OIDC_CLIENT_ID=streamnzb
OIDC_CLIENT_SECRET=the-plaintext-secret
OIDC_REDIRECT_URI=https://streamnzb.example.com/api/auth/oidc/callback
OIDC_ADMIN_GROUP=streamnzb-admins
```

Put your user in that group at the provider, and register the redirect URI there character for character.

### Authelia

An example client, to adapt to your Authelia version. It was tested against Authelia 4.39.28 with `authorization_policy: one_factor`; `two_factor` was not tested.

```yaml
identity_providers:
  oidc:
    clients:
      - client_id: streamnzb
        client_name: StreamNZB
        # authelia crypto hash generate pbkdf2 --variant sha512 --random
        # prints both: the digest goes here, the password in OIDC_CLIENT_SECRET.
        client_secret: '$pbkdf2-sha512$...'
        public: false
        authorization_policy: two_factor
        require_pkce: true
        pkce_challenge_method: S256
        redirect_uris:
          - https://streamnzb.example.com/api/auth/oidc/callback
        scopes: [openid, groups]
        response_types: [code]
        grant_types: [authorization_code]
        token_endpoint_auth_method: client_secret_basic
        userinfo_signed_response_alg: none
```

### Keycloak

Keycloak's **Group Membership** mapper sends full group paths unless told otherwise, so a top-level group arrives as `/streamnzb-admins`, and `OIDC_ADMIN_GROUP=streamnzb-admins` does not match it. Do one of these:

- Set the whole path, leading slash and any parent groups included: `OIDC_ADMIN_GROUP=/streamnzb-admins`.
- Turn off **Full group path** on the mapper and set the name alone: `OIDC_ADMIN_GROUP=streamnzb-admins`. Groups with the same name under different parents then look the same, so any of them would be the admin.

The mapper's **Token Claim Name** has to be `groups`. This comes from Keycloak's own source and was not tested against a running Keycloak.

### What the provider has to support

- The authorization code flow with PKCE (`S256`), and `client_secret_basic` or `client_secret_post` at the token endpoint. StreamNZB tries the first, then the second.
- Authorization codes that work only once, as the OAuth standard requires. See [Sessions, logout and recovery](#sessions-logout-and-recovery).
- A `groups` claim that is a list of strings, in the ID token or the UserInfo response. UserInfo is asked only when the ID token has no such claim. UserInfo must be plain JSON, not a signed JWT. The claim name is not configurable.
- StreamNZB requests `openid groups` when the provider lists a `groups` scope, otherwise `openid profile` when it lists `profile` or publishes no list, and otherwise just `openid`. If your provider lists `groups` but the client is not allowed it, sign-in fails with `invalid_scope`. If it sends groups through a claim mapper without a `groups` scope (common with Keycloak and Authentik), the mapper has to apply under a scope that is requested.

### HTTPS and reverse proxies

The issuer, every endpoint it advertises and the redirect URI must be `https`, with a certificate StreamNZB's host trusts; a private CA has to be in the system trust store. Plain HTTP is refused. A provider on a private address is fine. TLS may end at your proxy: StreamNZB takes the public address from `OIDC_REDIRECT_URI`, never from request headers, and the session cookie from an SSO login is always `Secure`. **Sign in with SSO** always goes to the host in the redirect URI, even if you opened the dashboard on another address.

Under a path prefix (`https://example.com/nzb/`), include the prefix in the redirect URI. A fresh visit there shows the login screen, as does a failed sign-in. You can also start a sign-in directly at `https://example.com/nzb/api/auth/oidc/start`.

The callback's query string carries a one-time authorization code. To keep it out of nginx's **access log**, add another `map` after the Quick Connect one and log on its result instead:

```nginx
# http { } block. $request_uri is the request as the browser sent it; $uri can
# change while nginx handles it, for example on the way to a custom error page.
map $request_uri $log_request_oidc {
    ~*^[^?]*/api/auth/oidc/callback/?(\?|$)  0;
    default                                  $log_request;
}

# server { } block, replacing the earlier if=$log_request
access_log /var/log/nginx/access.log combined if=$log_request_oidc;
```

This does not affect nginx's **error log**. When a request fails at the proxy (for example, because StreamNZB cannot be reached), the error log can record the whole request line, query string included, and `if=` does not apply to it. Treat error logs as sensitive: limit who can read them, keep them no longer than needed, and remove query strings before sharing them. The same applies to the provider's own requests, which carry `state` and `nonce`, if it runs behind the same nginx.

### Sessions, logout and recovery

- A sign-in has ten minutes to finish. Until then it lives only in the browser that began it, in an encrypted cookie; StreamNZB stores nothing about it. The key is made at startup and never saved, so a restart ends unfinished sign-ins, but not sessions.
- StreamNZB clears that cookie when the browser comes back, but keeps no list of finished sign-ins. That a used callback address does not work again rests on the provider accepting each authorization code once.
- StreamNZB does not impose a shared server-side limit on pending OIDC sign-ins. Multiple concurrent sign-ins in the same browser are supported, subject to browser cookie limits and reverse-proxy request-header limits.
- If a large number of unfinished sign-ins prevents the callback from completing, wait for the pending flow cookies to expire (ten minutes) or clear the OIDC flow cookies (`oidc_flow_…`) for the StreamNZB site and retry. Local password authentication remains available.
- An SSO login gets the same session as a password login: seven days, ended by **Log out** or by changing the admin password.
- **Log out** ends the StreamNZB session only. You stay signed in at the provider, so **Sign in with SSO** may let you straight back in.
- Removing someone from the group, or disabling them at the provider, stops their next SSO login but not a session they already have. Changing the admin password from your own session ends all the others.
- Every group member is the same single admin. Changing the admin password takes the current one, unless a forced password change is pending: an SSO login is then shown the same change screen.
- The password login always stays, so a provider outage does not lock you out. Keep that password safe; if it is lost, see [Lost admin password](troubleshooting.md#lost-admin-password).

## What to avoid

- **Cloudflare Tunnel / proxied Cloudflare DNS** — throttles sustained video throughput and may violate Cloudflare's terms. See [Troubleshooting](troubleshooting.md#buffering-behind-cloudflare-tunnel).
- **Exposing port 7000 raw on the internet** — if you must go direct, at least front it with HTTPS via a reverse proxy; the web UI is password-protected, but credentials over plain HTTP on the open internet are a bad idea.

## Notes

- **Changing the Base URL changes your manifest URLs.** Already-installed addons keep pointing at the old address, so reinstall the stream in your clients after switching (the token stays the same, so playback history is kept).
- The **NNTP proxy** (default port 1119) is raw TCP, not HTTP — it cannot go through an HTTP reverse proxy. Reach it over the VPN, or forward its port separately. See [NNTP proxy](nntp-proxy.md).
