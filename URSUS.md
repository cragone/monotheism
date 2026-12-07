# Ursus — GPU rig for local LLM + coding-agent serving

Ursus (`192.168.1.104` on the home LAN, NixOS, user `nixos`) is a home GPU box
that serves a local LLM (`llama.cpp`, managed by the `nixllm` CLI) fronted by
[super-badger](https://github.com/canavan-a/super-badger) — a coworker's
open-source "opencode management server": opencode itself plus a Go control
plane and a TUI/web/mobile client. (The upstream project has since renamed
itself **super-galleon**; the NixOS module keeps `services.superbadger` as a
compatibility alias, so nothing here had to change names.)

Config lives in `ursus/` (`flake.nix`, `configuration.nix`,
`hardware-configuration.nix`) — a self-contained flake, not wired into this
repo's top-level `flake.nix`, same as how `evo/`, `vecna/`, and `gear-box/`
each carry their own `flake.nix`.

This previously lived in a work monorepo, alongside UUP-internal tooling
(a Super Matrix relay, a secretman agent, a nixhook deploy endpoint) that has
since moved to a different host. This repo's copy is **personal-use only** —
just the GPU/LLM/super-badger pieces, nothing UUP-internal.

## Hardware

One NVIDIA Quadro P4000 (8 GB VRAM, Pascal, CC 6.1). This box used to also
have a 4 GB Quadro P1000 and split larger models across both via
`llama-server --tensor-split`; the P1000 has since been physically removed,
so the config now just targets the single P4000 — no tensor-split, no
multi-GPU layout logic.

## Deploying

From a checkout of this repo on the box itself (`~/monotheism`), inside
`tmux` (so a dropped SSH session doesn't kill the rebuild):

```sh
cd ~/monotheism/ursus
sudo nixos-rebuild switch --flake .#ursus
```

Or use the `nixrb` shell helper installed by `configuration.nix` (same idea,
same tmux requirement). `nixsync` pulls the latest config from `origin main`
first; `nixclean` garbage-collects generations older than 20 days.

## `nixllm` — the local model server

```sh
nixllm status                  # server status, config, model, health
nixllm models                  # list downloaded GGUFs
nixllm load <path-to-gguf>     # point the server at a model already on disk
nixllm pull <repo> <file.gguf> # download a GGUF from Hugging Face
nixllm context [n]             # show/set context size (tokens)
nixllm apikey generate         # require Authorization: Bearer <key>
nixllm start | stop | restart  # control the systemd service
```

`load`/`pull` only change what the server would run *next* — always follow
with `nixllm restart` (or `nixllm start` the first time) to actually apply.

Models already on disk (`/var/lib/llama-server/models/`), all comfortably
under 8 GB on their own:

| File | Size |
|---|---|
| `Qwen2.5-7B-Instruct-Q5_K_M.gguf` | ~5.4 GB |
| `Qwen2.5-7B-Instruct-abliterated-v2.Q5_K_M.gguf` | ~5.4 GB |
| `Huihui-Qwen3-8B-abliterated-v2.Q5_K_M.gguf` | ~3.0 GB |
| `orca-2-7b.Q5_K_M.gguf` | ~258 MB |

## Chat — ursus.charlesragone.com

One surface, not two: super-badger's own client is the chat. It's opencode
running on top of the local llama-server model, with bash, git, curl, nix,
grep/sed/etc. on its PATH, so it can hold a normal conversation *and* run
shell commands or reach the internet in the same thread when asked —
there's no separate "plain chat" (`llama-server`'s own bundled web UI isn't
publicly exposed; it stays loopback-only at `127.0.0.1:8080`, used only by
opencode on the same host).

Fronted at two hostnames via `kubernetes/ursus-production.yaml` (Service +
manually-maintained Endpoints — ursus isn't a pod in bw-server's cluster,
so there's no Deployment, just a pointer at `192.168.1.104` over the LAN)
and `kubernetes/ursus-ingress.yaml` (the two IngressRoutes):

- `ursus.charlesragone.com` — the static web/mobile client (port 8081),
  behind `vecna-basic-auth` (same login as vecna/gear-box). This is the
  one you actually open.
- `ursus-agent-api.charlesragone.com` — super-badger's own API (port 8082).
  The web client needs this as a second hostname rather than a same-origin
  path: it has no default server URL (by design — it's meant to be pointed
  at any super-badger server) and calls the API cross-origin (CORS is wide
  open there on purpose). **No BasicAuth here** — Traefik's auth middleware
  would intercept the browser's CORS preflight too and answer it with a
  bare 401 and no CORS headers, which the browser treats as a blocked
  request (every `fetch()` from the web client then fails with "TypeError:
  Failed to fetch" before super-badger's own router ever sees it, which is
  exactly the bug that shipped briefly before this was caught). The API's
  own Bearer-token check gates it instead — see below.

Apply both manifests on the bw server (`192.168.1.91`) after pulling this
repo there:

```sh
sudo k3s kubectl apply -f kubernetes/ursus-production.yaml
sudo k3s kubectl apply -f kubernetes/ursus-ingress.yaml
```

One-time, not committed anywhere (same as every other `*.charlesragone.com`
hostname): add `ursus.charlesragone.com` and `ursus-agent-api.charlesragone.com`
entries (both `-> http://localhost:80`) to `~/.cloudflared/config.yml` on
the bw server, `cloudflared tunnel route dns vecna-bw-server <hostname>` for
each, then restart the tunnel (`systemctl restart cloudflared-tunnel`).

Auto-configured — no per-device setup: `ursusAgentWebDefaults` in
`configuration.nix` injects a small script into the served `index.html`
that seeds a new visitor's browser with the server URL and a token (only
if Settings hasn't already been customized, so it never clobbers a
visitor's own changes). The token itself is never written to this repo —
it's read at activation time from `/etc/ursus-agent/public-web-token` on
the box, same pattern as every other secret here (vecna's htpasswd,
super-argus's JWT secret, ...). Create it once by hand:

```sh
sudo install -Dm600 <(sudo badger token generate public-web | head -1) \
  /etc/ursus-agent/public-web-token
```

(`badger token generate` also turns auth on in the first place — the API
stays wide open until at least one token exists.) This collapses the
API's own token gate into the BasicAuth login above: anyone past
`vecna-basic-auth` now gets shell access automatically, with no second
step to type through. That's fine for one personal login; if this box
ever gets a wider audience, pull that file and go back to pasting a
per-device token into Settings instead.

Mullvad VPN is enabled through super-badger's own module
(`services.superbadger.mullvad.enable`), controllable via its `/mullvad/*`
API endpoints.
