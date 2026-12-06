# Preview links

A person opens what an agent built (a dev server, a web app, a notebook) in a
browser, from a link, with no API key:

```sh
cairn exec demo -- sh -c 'cd app && nohup npm run dev >dev.log 2>&1 &'
cairn preview demo 5173            # --for 2h; default 8h, at most 168h
http://ws-3f2a9c0d1e4b5a6c-5173.localhost:7420/?cairn_preview=…
```

The agent can make one itself: through MCP, `exec` with `background=true`
and `preview=5173` starts the server and returns its link; or with the Python SDK
(`ws.preview(5173)`) or the API (`POST /v1/workspaces/{id}/previews`
`{"port": 5173, "ttl_seconds": 7200}`), and hand the link to its user.

## What it does

- **It works with the workspace's network off.** The engine reaches the port
  from inside the sandbox (a relay started in the workspace for each
  connection), so nothing is opened on the host and no network is needed.
- **Apps listening only on localhost work**, on 127.0.0.1 or ::1 (Node
  resolves `localhost` to ::1). The app sees `Host: localhost:PORT`, as it
  would on its developer's machine, so dev servers that check the Host
  header (Vite) accept it.
- **WebSockets pass through**: live reload and hot module replacement work.
- **Nothing listening yet?** The page says so and names the port; reload
  once the app is up. A link can be made before the app starts.
- **A paused workspace wakes** on the first request, with its processes.
- **Saves are never held up.** A full save, a pause, a resume or a delete
  closes the workspace's open preview connections rather than waiting for
  them; the browser reconnects.

## Who can open it

- The link carries a token the engine signed: the workspace, the port and
  when it expires. Whoever holds the link can open that port until then.
  Share it like you would share the app itself.
- The first visit trades the token for a cookie on the preview's own host
  (HttpOnly, SameSite=Lax) and removes it from the address bar. The token and
  any `Authorization` header never reach the app.
- Each preview is its own site (`ws-…-PORT.DOMAIN`), so one app cannot read
  another's cookies or storage, or the API's.
- Making a link needs a write key that may use the workspace; it is in the
  workspace's activity log and the audit (port and expiry, never the token).
- Deleting the workspace ends its links. Deleting `preview.key` in the
  engine's data folder (then restarting it) ends every link.

## On a server

By default links are `http://*.localhost` on the API's port. Browsers send
`*.localhost` to their own machine, so that works on the machine running the
engine, or through a port-forward (`kubectl port-forward svc/cairn 7420`).

For people on other machines, give previews a wildcard name that reaches the
engine:

```sh
cairnd --preview-url 'https://*.preview.example.com' …
```

- DNS: `*.preview.example.com` points at the engine (or its load balancer).
- TLS: a certificate for `*.preview.example.com`, on the engine
  (`--tls-cert`) or on the proxy in front of it.
- The engine answers any request whose host is `LABEL.preview.example.com`
  as a preview; every other host is the API.

With the Helm chart, set `previewURL` and route the wildcard host to the
engine's service with an Ingress:

```yaml
previewURL: https://*.preview.example.com
```

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: cairn-previews, namespace: cairn}
spec:
  tls: [{hosts: ["*.preview.example.com"], secretName: preview-wildcard-tls}]
  rules:
    - host: "*.preview.example.com"
      http:
        paths:
          - {path: /, pathType: Prefix, backend: {service: {name: cairn, port: {number: 7420}}}}
```
