{ config, pkgs, lib, ... }:
let
  llamaCppCuda = pkgs.llama-cpp.override { cudaSupport = true; };

  stateDir  = "/var/lib/llama-server";
  modelsDir = "${stateDir}/models";
  configF   = "${stateDir}/config";
  modelF    = "${stateDir}/model";
  apiKeyF   = "${stateDir}/apikey";
  defPort   = "8080";

  # Fixed model id llama-server reports via its API (--alias), regardless of
  # which actual GGUF 'nixllm load' points at underneath. opencode's provider
  # config below needs one stable id to reference instead of being rewritten
  # (and rebuilt) on every swap.
  opencodeModelId = "ursus-local";

  # opencode-serve (started by services.superbadger) runs with no HOME of
  # its own in the upstream module, so give it one and drop a provider
  # config there pointing at the local llama-server, under the fixed alias
  # above. Loopback only -- this box has no relay/tunnel in front of it, so
  # opencode and the web/mobile client both reach llama-server directly on
  # the same host.
  opencodeHome = "/var/lib/superbadger-opencode";
  opencodeConfig = pkgs.writeText "opencode.json" (builtins.toJSON {
    "$schema" = "https://opencode.ai/config.json";
    provider."llama.cpp" = {
      npm = "@ai-sdk/openai-compatible";
      name = "ursus (local)";
      options.baseURL = "http://127.0.0.1:${defPort}/v1";
      models.${opencodeModelId}.name = "ursus local model";
    };
  });

  # ExecStart for the llama-server systemd unit. Single GPU (the 4 GB P1000
  # that used to sit alongside this card is gone -- no more tensor-split /
  # multi-GPU layout to pick between). flash-attn forced off since the
  # P4000 is Pascal and predates the tensor cores flash-attn's CUDA kernels
  # need (Turing+ only). KV cache: only K is quantized -- llama.cpp requires
  # flash-attn for a quantized V cache specifically, which we can't turn on
  # here, so V stays f16.
  nixllmLaunch = pkgs.writeShellScript "nixllm-launch" ''
    set -euo pipefail

    # Loopback only: the public chat surface is super-badger's own client
    # (ursus.charlesragone.com -> port 8081), not llama-server directly --
    # opencode reaches this on the same host, nothing external needs to.
    NIXLLM_HOST="127.0.0.1"
    NIXLLM_PORT="${defPort}"
    NIXLLM_CTX="8192"
    NIXLLM_NGL="999"
    NIXLLM_CACHE_TYPE_K="q8_0"
    NIXLLM_EXTRA_ARGS=""
    if [ -f "${configF}" ]; then
      # shellcheck disable=SC1090
      . "${configF}"
    fi

    if [ ! -s "${modelF}" ]; then
      echo "nixllm: no model selected - run 'nixllm load <path-to-gguf>'" >&2
      exit 1
    fi
    MODEL="$(cat "${modelF}")"
    [ -f "$MODEL" ] || { echo "nixllm: active model does not exist: $MODEL" >&2; exit 1; }

    APIKEY_ARGS=""
    [ -s "${apiKeyF}" ] && APIKEY_ARGS="--api-key-file ${apiKeyF}"

    echo "nixllm: starting llama-server on $NIXLLM_HOST:$NIXLLM_PORT (model: $MODEL)"
    # shellcheck disable=SC2086
    exec ${llamaCppCuda}/bin/llama-server \
      --model "$MODEL" \
      --host "$NIXLLM_HOST" --port "$NIXLLM_PORT" \
      --ctx-size "$NIXLLM_CTX" --n-gpu-layers "$NIXLLM_NGL" \
      --flash-attn off \
      --cache-type-k "$NIXLLM_CACHE_TYPE_K" \
      --alias "${opencodeModelId}" \
      --metrics \
      $APIKEY_ARGS \
      $NIXLLM_EXTRA_ARGS
  '';

  # CLI for model loading + service control, ported from
  # github.com/canavan-a/preferences' nixllm (same name, same shape -- just
  # the CUDA bits swapped in for that flake's ROCm ones). 'load' and 'pull'
  # only change what the server would run next; they don't touch the
  # running process -- 'nixllm restart' (or 'start', the first time) always
  # has to follow for a new model to actually land in VRAM.
  nixllmCli = pkgs.writeShellApplication {
    name = "nixllm";
    runtimeInputs = with pkgs; [ curl coreutils gnugrep gnused systemd ];
    text = ''
      MODELS_DIR="${modelsDir}"
      CONFIG_F="${configF}"
      MODEL_F="${modelF}"
      API_KEY_F="${apiKeyF}"
      TOKEN_F="''${XDG_CONFIG_HOME:-$HOME/.config}/nixllm/token"
      PORT="${defPort}"

      hf_token() {
        # precedence: env -> 'nixllm login' file -> huggingface-cli login file
        if [ -n "''${HF_TOKEN:-}" ]; then printf '%s' "$HF_TOKEN"; return; fi
        if [ -s "$TOKEN_F" ]; then cat "$TOKEN_F"; return; fi
        if [ -s "$HOME/.cache/huggingface/token" ]; then cat "$HOME/.cache/huggingface/token"; return; fi
      }

      cfg_get() {
        if [ -f "$CONFIG_F" ] && grep -q "^$1=" "$CONFIG_F"; then
          grep "^$1=" "$CONFIG_F" | tail -n1 | cut -d= -f2- | sed 's/^"//; s/"$//'
        else
          printf '%s' "$2"
        fi
      }

      cfg_set() {
        touch "$CONFIG_F"
        if grep -q "^$1=" "$CONFIG_F"; then
          sed -i "s|^$1=.*|$1=\"$2\"|" "$CONFIG_F"
        else
          printf '%s="%s"\n' "$1" "$2" >> "$CONFIG_F"
        fi
      }

      health() {
        curl -fsS --max-time 2 "http://127.0.0.1:$PORT/health" 2>/dev/null || true
      }

      wait_health() {
        for _ in $(seq 1 60); do
          health | grep -q '"status"' && return 0
          sleep 1
        done
        return 1
      }

      cmd="''${1:-help}"
      [ "$#" -gt 0 ] && shift || true

      case "$cmd" in
        start)
          sudo systemctl start nixllm
          if wait_health; then
            echo "nixllm: up at http://127.0.0.1:$PORT  ($(health))"
          else
            echo "nixllm: service started but /health did not come up - check 'nixllm status'" >&2
            exit 1
          fi
          ;;
        stop)
          sudo systemctl stop nixllm
          echo "nixllm: stopped"
          ;;
        restart)
          sudo systemctl restart nixllm
          if wait_health; then
            echo "nixllm: restarted, up at http://127.0.0.1:$PORT"
          else
            echo "nixllm: restarted but /health did not come up - check 'nixllm status'" >&2
            exit 1
          fi
          ;;
        status)
          systemctl --no-pager --full status nixllm || true
          echo
          echo "endpoint: http://127.0.0.1:$PORT"
          echo "ctx     : $(cfg_get NIXLLM_CTX 8192)   ngl: $(cfg_get NIXLLM_NGL 999)"
          if [ -s "$MODEL_F" ]; then
            echo "model   : $(cat "$MODEL_F")"
          else
            echo "model   : (none - run 'nixllm load <path>')"
          fi
          [ -s "$API_KEY_F" ] && echo "apikey  : set"
          h="$(health)"
          if [ -n "$h" ]; then echo "health  : $h"; else echo "health  : unreachable"; exit 1; fi
          ;;
        load)
          [ "$#" -eq 1 ] || { echo "usage: nixllm load <path-to-gguf>" >&2; exit 1; }
          p="$(readlink -f "$1")"
          case "$p" in *.gguf) ;; *) echo "nixllm: not a .gguf file: $1" >&2; exit 1 ;; esac
          [ -f "$p" ] || { echo "nixllm: file not found: $p" >&2; exit 1; }
          printf '%s' "$p" > "$MODEL_F"
          echo "nixllm: active model -> $p"
          echo "nixllm: run 'nixllm restart' to apply"
          ;;
        context|ctx)
          if [ "$#" -eq 0 ]; then
            echo "context: $(cfg_get NIXLLM_CTX 8192) tokens"
            exit 0
          fi
          case "$1" in ""|*[!0-9]*) echo "usage: nixllm context <n-tokens>" >&2; exit 1 ;; esac
          cfg_set NIXLLM_CTX "$1"
          echo "nixllm: context -> $1 (run 'nixllm restart' to apply)"
          ;;
        models)
          shopt -s nullglob
          found=("$MODELS_DIR"/*.gguf)
          if [ ''${#found[@]} -eq 0 ]; then
            echo "nixllm: no models in $MODELS_DIR"
          else
            ls -lh "$MODELS_DIR"/*.gguf
          fi
          ;;
        login)
          if [ "$#" -eq 1 ]; then
            tok="$1"
          else
            printf 'Hugging Face token (input hidden): ' >&2
            read -rs tok
            echo >&2
          fi
          [ -n "$tok" ] || { echo "nixllm: empty token" >&2; exit 1; }
          mkdir -p "$(dirname "$TOKEN_F")"
          ( umask 077; printf '%s' "$tok" > "$TOKEN_F" )
          echo "nixllm: token saved to $TOKEN_F"
          ;;
        logout)
          rm -f "$TOKEN_F"
          echo "nixllm: removed $TOKEN_F"
          ;;
        pull)
          auth=()
          tok="$(hf_token)"
          [ -n "$tok" ] && auth=(-H "Authorization: Bearer $tok")
          mkdir -p "$MODELS_DIR"
          if [ "$#" -eq 1 ]; then
            url="$1"
            case "$url" in
              http://*|https://*) ;;
              *) echo "nixllm: single-arg pull needs a URL; or use 'nixllm pull <repo> <file.gguf>'" >&2; exit 1 ;;
            esac
            out="$MODELS_DIR/$(basename "''${url%%\?*}")"
          elif [ "$#" -eq 2 ]; then
            url="https://huggingface.co/$1/resolve/main/$2"
            out="$MODELS_DIR/$(basename "$2")"
          else
            echo "usage: nixllm pull <hf-url> | nixllm pull <repo> <file.gguf>" >&2
            exit 1
          fi
          echo "nixllm: downloading -> $out"
          curl -fL --progress-bar "''${auth[@]}" -o "$out" "$url"
          echo "nixllm: saved $out"
          echo "nixllm: run 'nixllm load $out' to select it"
          ;;
        apikey)
          sub="''${1:-show}"
          case "$sub" in
            show|"")
              if [ -s "$API_KEY_F" ]; then cat "$API_KEY_F"; echo; else echo "apikey: (none)"; fi
              ;;
            set)
              [ "$#" -eq 2 ] || { echo "usage: nixllm apikey set <key>" >&2; exit 1; }
              ( umask 077; printf '%s' "$2" > "$API_KEY_F" )
              chgrp wheel "$API_KEY_F" && chmod 640 "$API_KEY_F"
              echo "nixllm: api key set (run 'nixllm restart' to apply)"
              ;;
            generate|gen)
              k="$(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | cut -c1-40)"
              ( umask 077; printf '%s' "$k" > "$API_KEY_F" )
              chgrp wheel "$API_KEY_F" && chmod 640 "$API_KEY_F"
              echo "$k"
              echo "nixllm: run 'nixllm restart' to apply"
              ;;
            clear|none|rm)
              rm -f "$API_KEY_F"
              echo "nixllm: api key cleared (run 'nixllm restart' to apply)"
              ;;
            *)
              echo "nixllm: unknown apikey subcommand '$sub' (show|set <k>|generate|clear)" >&2
              exit 1
              ;;
          esac
          ;;
        help|*)
          cat <<EOF
nixllm <command>

  start | stop | restart         control the llama-server systemd unit
  status                         server status, config, model, health
  load <path-to-gguf>            point the server at a model already on disk
  pull <repo> <file.gguf>        download a GGUF from Hugging Face into
  pull <url>                     ${modelsDir}; 'login' first for gated repos
  models                         list downloaded GGUFs
  context [n]                    show/set context size (tokens)
  apikey show|set|generate|clear require Authorization: Bearer <key>
  login [token] | logout         save/remove a Hugging Face token (for pull)

'load'/'pull' only change what the server would run next -- they don't
touch the running process, so follow up with 'nixllm restart' (or
'nixllm start' the first time).
EOF
          ;;
      esac
    '';
  };
in
{
  boot.loader.systemd-boot.enable = true;
  boot.loader.efi.canTouchEfiVariables = true;

  networking.hostName = "ursus";
  networking.networkmanager.enable = true;

  # Memory-pressure safety net. hardware-configuration.nix has no swap, so
  # a runaway model/agent process used to hit a hard OOM and wedge the box
  # until a power cycle.
  #  - zram: compressed swap in RAM, fast, absorbs small spikes first.
  #  - swapfile: real disk swap behind it for bigger spikes (priority lower
  #    than zram, so it's only touched once zram is full).
  #  - earlyoom: kills the biggest offender *before* the box thrashes, so
  #    one service dies instead of the whole machine freezing. Prefers
  #    killing llama-server/opencode over sshd/NetworkManager.
  zramSwap = {
    enable = true;
    memoryPercent = 25;
    priority = 100;
  };
  swapDevices = [
    {
      device = "/var/lib/swapfile";
      size = 16 * 1024; # MiB; needs that much free on /
      priority = 10;
    }
  ];
  # Lean on swap only under real pressure (keeps model weights in RAM).
  boot.kernel.sysctl."vm.swappiness" = 20;
  services.earlyoom = {
    enable = true;
    freeMemThreshold = 5;  # act at <5% free RAM...
    freeSwapThreshold = 10; # ...and <10% free swap
    extraArgs = [
      "--prefer" "(^|/)(llama-server|opencode.*)$"
      "--avoid" "(^|/)(sshd|NetworkManager|systemd)$"
    ];
  };

  time.timeZone = "America/New_York";
  i18n.defaultLocale = "en_US.UTF-8";

  services.xserver.xkb = {
    layout = "us";
    variant = "";
  };

  users.users.nixos = {
    isNormalUser = true;
    description = "nixos";
    extraGroups = [ "networkmanager" "wheel" ];
    packages = with pkgs; [ ];
  };

  nix.settings.experimental-features = [ "nix-command" "flakes" ];
  nixpkgs.config.allowUnfree = true;

  environment.systemPackages = with pkgs; [
    git
    gh
    tmux
    ripgrep
    htop
    fzf
    jq
    curl
    nixllmCli
  ];

  services.openssh.enable = true;
  # 8081/8082: super-badger's web client + API, fronted publicly at
  # ursus.charlesragone.com / ursus-agent-api.charlesragone.com (BasicAuth-
  # gated there, not here -- same LAN-trust model as vecna/gear-box's own
  # NodePorts). llama-server (8080) stays loopback-only -- see above.
  networking.firewall.allowedTCPPorts = [ 22 8081 8082 ];

  system.stateVersion = "26.05";

  programs.bash.interactiveShellInit = ''
    NIXCFG="$HOME/monotheism/ursus"
    nixrb() {
      if [ -z "$TMUX" ]; then
        echo "please run this command inside of tmux to preserve tunnel connection"
        return 1
      fi
      sudo nixos-rebuild switch --flake "$NIXCFG#ursus"
    }
    nixsync() { cd "$NIXCFG" && git pull origin main; }
    nixclean() {
      sudo nix-collect-garbage --delete-older-than 20d
    }
    nixhelp() {
      cat <<'EOF'
nixrb           Rebuild and switch to ursus's flake config.
nixsync         Pull the latest config from origin main.
nixclean        Garbage-collect generations older than 20 days.
nixhelp         Show this list of custom nix commands.

Config lives at ~/monotheism/ursus (no /etc/nixos symlink needed).
EOF
    }
  '';

  # GPU/CUDA for local LLM inference (llama.cpp). Single card now -- the
  # 4 GB P1000 that used to sit alongside this one is gone. Pre-Turing
  # (P4000 = Pascal CC 6.1), so: no open kernel modules (Turing+ only),
  # legacy_580 driver branch (current nixpkgs guidance for Maxwell-through-
  # Volta), and no flash-attn (needs Turing+ tensor cores).
  nixpkgs.config.cudaSupport = true;
  nixpkgs.config.cudaCapabilities = [ "6.1" ];

  hardware.graphics.enable = true;
  hardware.nvidia = {
    package = config.boot.kernelPackages.nvidiaPackages.legacy_580;
    open = false;
    modesetting.enable = true;
  };
  services.xserver.videoDrivers = [ "nvidia" ];

  # State dir is group-writable by wheel so 'nixllm load/pull/apikey' need
  # no sudo (the service itself still runs as the dedicated llm user).
  systemd.tmpfiles.rules = [
    "d ${stateDir} 0775 llm wheel -"
    "d ${modelsDir} 0775 llm wheel -"
    "d ${opencodeHome}/.config/opencode 0755 root root -"
    "L+ ${opencodeHome}/.config/opencode/opencode.json - - - - ${opencodeConfig}"
  ];

  # Deliberately not in multi-user.target -- 'nixllm start' brings it up
  # once a model is loaded (see nixllmLaunch above for why a restart is
  # always needed after 'load'/'pull').
  systemd.services.nixllm = {
    description = "llama.cpp server (managed by the nixllm CLI)";
    serviceConfig = {
      ExecStart = nixllmLaunch;
      User = "llm";
      Group = "llm";
      Restart = "on-failure";
      RestartSec = 2;
      # llama-server won't exit while it has in-flight requests to cancel;
      # force it after a short grace period so stop/restart never hangs.
      TimeoutStopSec = 15;
      SupplementaryGroups = [ "video" ];
    };
  };

  users.groups.llm = { };
  users.users.llm = {
    isSystemUser = true;
    group = "llm";
    extraGroups = [ "video" ];
  };

  # opencode + super-badger (github.com/canavan-a/super-badger, renamed
  # super-galleon upstream -- services.superbadger still works, it's kept
  # as a compatibility alias): a control plane for coding agents, using the
  # already-running llama-server as the model backend (opencodeModelId/
  # opencodeConfig above). This -- not llama-server directly -- is the one
  # public chat surface: web client fronted at ursus.charlesragone.com, API
  # at ursus-agent-api.charlesragone.com. See URSUS.md.
  #
  # Not done here, since both need the service actually running first:
  #   - verify opencode actually reads opencodeHome's config (HOME
  #     resolution for a service with no explicit User= is the one part of
  #     this I couldn't fully confirm against the upstream module).
  #   - mint a client token: `sudo badger token generate <label>`
  services.superbadger = {
    enable = true;
    listenAddr = "0.0.0.0:8082";
    opencode.port = 4096;
    opencode.plugin.options.providers = [ "llama.cpp" ];
    web.enable = true;
    web.listenAddr = "0.0.0.0:8081";
    mullvad.enable = true;
  };

  systemd.services.opencode-serve.environment.HOME = opencodeHome;

  # Seeds every visitor's browser with the server URL + an auth token so
  # nobody has to paste either into Settings by hand on a new device/
  # browser -- settings.ts only ever *reads* localStorage on load
  # ({...DEFAULTS, ...saved}), so this just has to write that same key
  # before the app's own JS runs. Backfills serverUrl/authToken
  # specifically (preserving everything else already in the object, e.g.
  # theme) rather than only writing when the key is wholly absent -- a
  # browser that visited before this existed (or before a `nixos-rebuild
  # switch` actually applied it) already has the key saved with both
  # fields at the app's own empty-string default, which an absent-key-only
  # check would then never backfill. The storage key and the plain-
  # localStorage (no prefix) behavior both come straight from
  # @react-native-async-storage/async-storage's web fallback, which this
  # app pins at 1.24.0 -- see its AsyncStorage.js.
  #
  # The token itself is never written here or anywhere else in this repo:
  # it's read from /etc/ursus-agent/public-web-token at *activation* time,
  # same pattern as every other secret in this repo (vecna's htpasswd,
  # super-argus's JWT secret, ...) -- create it once by hand:
  #   sudo install -Dm600 <(sudo badger token generate public-web | head -1) \
  #     /etc/ursus-agent/public-web-token
  #
  # Collapses the API's own token gate into the ingress BasicAuth gate
  # below it -- anyone past vecna-basic-auth now gets shell access with no
  # second step. Fine for one personal login; revisit if this box ever
  # gets a wider audience.
  #
  # super-badger's own activation script (superbadgerBuild) rebuilds
  # /var/lib/superbadger/web from scratch on every switch (rm -rf + mv),
  # so this has to run after it and reapply every time too -- ordered via
  # `deps`, not a one-shot systemd unit, since it's filesystem state the
  # upstream script would otherwise immediately clobber.
  system.activationScripts.ursusAgentWebDefaults = {
    deps = [ "superbadgerBuild" ];
    text = ''
      webDir=/var/lib/superbadger/web
      tokenFile=/etc/ursus-agent/public-web-token
      if [ -f "$webDir/index.html" ] && [ -s "$tokenFile" ]; then
        token="$(cat "$tokenFile")"
        cat > "$webDir/ursus-agent-defaults.js" <<JS
      (function () {
        try {
          var key = 'superbadger.settings.v1';
          var raw = localStorage.getItem(key);
          var current = raw ? JSON.parse(raw) : {};
          if (!current.serverUrl || !current.authToken) {
            current.serverUrl = 'https://ursus-agent-api.charlesragone.com';
            current.authToken = '$token';
            localStorage.setItem(key, JSON.stringify(current));
          }
        } catch (e) {}
      })();
JS
        ${pkgs.gnused}/bin/sed -i \
          's#</head>#<script src="/ursus-agent-defaults.js"></script></head>#' \
          "$webDir/index.html"
      fi
    '';
  };
}
