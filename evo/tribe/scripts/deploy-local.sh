#!/usr/bin/env bash
# Runs ON the bw server itself (192.168.1.91): pulls the given branch (or
# whatever's currently checked out if none given), builds the evo-tribe
# Docker image, imports it into k3s's containerd, and rolls it out. Called
# either by the deploy webhook (see hooks.json.example + VECNA.md) or by
# hand via deploy-bw-server.sh from another machine.
#
# evo-server and evo-client stay on the Azure cluster (see
# .github/workflows/production_evo.yml) — only the tribe server moved here.
#
# Usage: deploy-local.sh [branch]
set -euo pipefail

REPO_DIR="/home/charlie/monotheism"
BRANCH="${1:-}"

cd "$REPO_DIR"
git fetch origin
if [ -n "$BRANCH" ]; then
  git checkout "$BRANCH"
fi
git pull --ff-only

SHA="$(git rev-parse --short HEAD)"
IMAGE="evo-tribe:$SHA"

# Build context is evo/, not evo/tribe/, because the dockerfile also needs core/.
docker build -t "$IMAGE" -f evo/tribe/dockerfile evo

# k3s uses containerd, not the host's docker daemon, so the freshly built
# image has to be handed over explicitly rather than just being "docker run"-able.
docker save "$IMAGE" | sudo k3s ctr images import -

sudo k3s kubectl apply -f kubernetes/evo-tribe-production.yaml
sudo k3s kubectl apply -f kubernetes/evo-tribe-ingress.yaml
sudo k3s kubectl -n default set image deployment/prod-evo-tribe prod-evo-tribe="$IMAGE"
sudo k3s kubectl -n default rollout status deployment/prod-evo-tribe

echo "Deployed $IMAGE to k3s on $(hostname)."
