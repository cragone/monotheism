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

## super-badger

`sudo badger token generate <label>` mints a client auth token. The API is at
`http://192.168.1.104:8082` and the web/mobile client at
`http://192.168.1.104:8081`, both reachable from the home LAN (no outside
tunnel — this box has no other inbound exposure). `llama-server` itself
(port 8080) stays loopback-only; only opencode, running on the same host,
talks to it directly.

Mullvad VPN is enabled through super-badger's own module
(`services.superbadger.mullvad.enable`), controllable via its `/mullvad/*`
API endpoints.

## Coding agent — ursus-agent.charlesragone.com

The plain chat above is just the model with no tools. super-badger's own
client is a real coding agent on top of the same model: opencode running
with bash, git, curl, nix, grep/sed/etc. on its PATH, so it can run shell
commands and reach the internet. It's fronted the same way as the plain
chat, but needs two hostnames since the web client has no default server
URL (by design — it's meant to be pointed at any super-badger server) and
calls the API cross-origin (CORS is wide open there on purpose):

- `ursus-agent.charlesragone.com` — the static web/mobile client (port 8081).
- `ursus-agent-api.charlesragone.com` — super-badger's own API (port 8082),
  which the web client calls directly.

Both behind `vecna-basic-auth`, same login as everything else. Manifests:
`kubernetes/ursus-agent-production.yaml` (Service + Endpoints, same
out-of-cluster pattern as `ursus-production.yaml`) and
`kubernetes/ursus-agent-ingress.yaml` (the two IngressRoutes).

First time: open `https://ursus-agent.charlesragone.com`, go to Settings,
and set the server URL to `https://ursus-agent-api.charlesragone.com` plus
an auth token from `sudo badger token generate <label>` on the box (shown
once at creation — the API stays wide open until at least one token
exists, so this is also what turns auth on in the first place). This is a
second, independent gate behind the BasicAuth login above: it protects
something that can execute arbitrary shell commands, so don't skip it.

## Chat UI — ursus.charlesragone.com

`llama-server` ships its own chat web UI (and OpenAI-compatible API) at `/`
on port 8080 — no separate frontend needed. It's fronted publicly at
`https://ursus.charlesragone.com`, same pattern as `vecna.charlesragone.com`
and `gear-box.charlesragone.com`:

- `kubernetes/ursus-production.yaml` — a Service + manually-maintained
  Endpoints (ursus isn't a pod in bw-server's cluster, so there's no
  Deployment) pointing at `192.168.1.104:8080` over the LAN.
- `kubernetes/ursus-ingress.yaml` — a Traefik IngressRoute for
  `ursus.charlesragone.com`, reusing the existing `vecna-basic-auth`
  Middleware/Secret (same login as vecna/gear-box — one set of credentials
  unlocks all three).

Apply both on the bw server (`192.168.1.91`) after pulling this repo there:

```sh
sudo k3s kubectl apply -f kubernetes/ursus-production.yaml
sudo k3s kubectl apply -f kubernetes/ursus-ingress.yaml
```

One-time, not committed anywhere (same as every other `*.charlesragone.com`
hostname): add an `ursus.charlesragone.com -> http://localhost:80` entry to
`~/.cloudflared/config.yml` on the bw server, `cloudflared tunnel route dns
vecna-bw-server ursus.charlesragone.com`, then restart the tunnel
(`systemctl restart cloudflared-tunnel`).

`nixllm`'s llama-server binds `0.0.0.0:8080` (not loopback) so bw-server's
k3s can reach it directly; ursus's own firewall opens 8080 the same way it
already opens 8081/8082 (reachable on the home LAN, not forwarded by the
router — the actual public gate is the BasicAuth middleware above, same
trust model as vecna/gear-box).
