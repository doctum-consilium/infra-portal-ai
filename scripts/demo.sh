#!/usr/bin/env bash
# Démo du portail, en une commande.
#
#   ./scripts/demo.sh local   sans cluster : Terraform hermétique, dépôt GitOps local, faux LLM
#   ./scripts/demo.sh up      sur k3d : ArgoCD, dépôt GitOps servi à ArgoCD, Terraform contre le cluster
#   ./scripts/demo.sh stop    arrête le portail, l'interface et le serveur Git
#   ./scripts/demo.sh down    arrête tout et supprime le cluster k3d
#
# Le script n'écrit jamais dans votre ~/.kube/config : l'accès au cluster de
# démo est rangé dans .kube/demo.yaml, ignoré par git.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CLUSTER="${CLUSTER:-portal-demo}"
API_PORT="${API_PORT:-18082}"
UI_PORT="${UI_PORT:-5183}"
GIT_PORT="${GIT_PORT:-18083}"
ARGO_PORT="${ARGO_PORT:-18084}"
DEMO_DIR="$ROOT/data/demo"
RUN_DIR="$DEMO_DIR/run"
REMOTE_DIR="$DEMO_DIR/remote"
CLUSTER_ACCESS="$ROOT/.kube/demo.yaml"
ARGO_TOKEN_FILE="$ROOT/.kube/portal-argocd.token"

need() {
  for bin in "$@"; do
    command -v "$bin" >/dev/null 2>&1 || { echo "Outil manquant : $bin" >&2; exit 1; }
  done
}

# start NOM COMMANDE… : lance un processus en arrière-plan et note son pid.
start() {
  local name="$1"; shift
  stop_one "$name"
  nohup "$@" >"$RUN_DIR/$name.log" 2>&1 &
  echo $! >"$RUN_DIR/$name.pid"
}

stop_one() {
  local pidfile="$RUN_DIR/$1.pid"
  if [[ -f "$pidfile" ]]; then
    kill "$(cat "$pidfile")" 2>/dev/null || true
    rm -f "$pidfile"
  fi
}

wait_http() {
  local url="$1"
  for _ in $(seq 1 60); do
    if curl -fsS -o /dev/null "$url" 2>/dev/null; then return 0; fi
    sleep 1
  done
  echo "Pas de réponse de $url" >&2
  return 1
}

build() {
  need go node npm
  mkdir -p "$RUN_DIR" "$ROOT/bin"
  (cd "$ROOT" && go build -o bin/portal ./cmd/portal && go build -o bin/gitserve ./cmd/gitserve)
  if [[ ! -d "$ROOT/web/node_modules" ]]; then (cd "$ROOT/web" && npm ci --no-fund --no-audit); fi
  (cd "$ROOT/web" && npm run build >/dev/null)
}

# Le dépôt GitOps de démo : un dépôt nu, avec un premier commit.
git_remote() {
  local bare="$REMOTE_DIR/gitops.git"
  if [[ -d "$bare" ]]; then return 0; fi
  mkdir -p "$REMOTE_DIR"
  local seed
  seed="$(mktemp -d)"
  # Git isolé de la configuration du poste : ni hooks, ni identité personnelle.
  local g=(env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
    GIT_AUTHOR_NAME=demo GIT_AUTHOR_EMAIL=demo@example.invalid
    GIT_COMMITTER_NAME=demo GIT_COMMITTER_EMAIL=demo@example.invalid git)
  "${g[@]}" init --quiet --bare -b main "$bare"
  "${g[@]}" clone --quiet "$bare" "$seed/gitops" 2>/dev/null
  mkdir -p "$seed/gitops/apps"
  printf '# Dépôt GitOps de démonstration\n\nLe portail écrit sous `apps/`. ArgoCD applique.\n' >"$seed/gitops/README.md"
  printf 'Les manifestes livrés par le portail arrivent ici.\n' >"$seed/gitops/apps/LISEZMOI.txt"
  "${g[@]}" -C "$seed/gitops" add README.md apps/LISEZMOI.txt
  "${g[@]}" -C "$seed/gitops" commit --quiet -m "chore: premier commit"
  "${g[@]}" -C "$seed/gitops" push --quiet origin HEAD:main
  rm -r "$seed"
}

start_portal() {
  # Arguments : des affectations VAR=valeur en plus, propres au mode.
  start portal env \
    LISTEN_ADDR="127.0.0.1:$API_PORT" DATA_DIR="$DEMO_DIR/portal" \
    CATALOG_DIR="$ROOT/catalog" POLICY_DIR="$ROOT/policies" UI_DIR="$ROOT/web/dist" \
    LLM_MODE="${LLM_MODE:-mock}" LLM_BASE_URL="${LLM_BASE_URL:-}" LLM_MODEL="${LLM_MODEL:-}" LLM_API_KEY="${LLM_API_KEY:-}" \
    DRY_RUN="${DRY_RUN:-false}" ALLOW_DESTROY="${ALLOW_DESTROY:-false}" \
    GITOPS_REPO_URL="$REMOTE_DIR/gitops.git" "$@" \
    "$ROOT/bin/portal"
  wait_http "http://localhost:$API_PORT/healthz"
  (cd "$ROOT/web" && PORTAL_API="http://localhost:$API_PORT" start ui node node_modules/vite/bin/vite.js preview --port "$UI_PORT" --strictPort)
  wait_http "http://localhost:$UI_PORT/"
}

ready() {
  cat <<MSG

Portail prêt ($1).
  Interface : http://localhost:$UI_PORT
  API       : http://localhost:$API_PORT   (/healthz, /readyz, /version, /metrics, /api/catalog)
  Journaux  : $RUN_DIR/portal.log
  Arrêt     : ./scripts/demo.sh $2
MSG
}

local_mode() {
  need git terraform tfsec conftest curl
  build
  git_remote
  start_portal
  ready "sans cluster : fiche de service en Terraform, application web en commit GitOps" stop
}

up() {
  need git terraform tfsec conftest curl docker k3d kubectl argocd
  build
  git_remote
  mkdir -p "$ROOT/.kube"
  if ! k3d cluster list "$CLUSTER" >/dev/null 2>&1; then
    k3d cluster create "$CLUSTER" --wait \
      --kubeconfig-update-default=false \
      --k3s-arg "--disable=traefik@server:0" \
      -p "$ARGO_PORT:30084@server:0"
  fi
  k3d kubeconfig get "$CLUSTER" >"$CLUSTER_ACCESS"
  chmod 600 "$CLUSTER_ACCESS"
  export KUBECONFIG="$CLUSTER_ACCESS"

  # Le dépôt GitOps vit sur l'hôte. ArgoCD le lit en HTTP, en lecture seule.
  start gitserve "$ROOT/bin/gitserve" -root "$REMOTE_DIR" -addr ":$GIT_PORT"
  wait_http "http://localhost:$GIT_PORT/gitops.git/info/refs?service=git-upload-pack"

  ensure_host_alias
  echo "Installation d'ArgoCD (version épinglée dans deploy/argocd/kustomization.yaml)…"
  # Premier passage : les CRD. Second passage : les objets qui en dépendent.
  kubectl apply --server-side --force-conflicts -k "$ROOT/deploy/argocd" >/dev/null 2>&1 || true
  kubectl wait --for=condition=Established crd/applications.argoproj.io crd/appprojects.argoproj.io --timeout=60s >/dev/null
  kubectl apply --server-side --force-conflicts -k "$ROOT/deploy/argocd" >/dev/null
  kubectl -n argocd rollout restart deployment/argocd-server >/dev/null
  kubectl -n argocd rollout status deployment/argocd-server --timeout=300s
  kubectl -n argocd rollout status deployment/argocd-repo-server --timeout=300s
  kubectl -n argocd rollout status statefulset/argocd-application-controller --timeout=300s
  wait_http "http://localhost:$ARGO_PORT/healthz"
  # Second contrôle : k3s a fini de poser ses composants, le nom doit rester.
  ensure_host_alias

  # Jeton du compte « portal » : créé par l'administrateur de la démo (ce
  # script), rangé dans .kube/, jamais affiché. Le portail ne reçoit que lui.
  ( umask 077
    kubectl config set-context --current --namespace=argocd >/dev/null
    argocd account generate-token --account portal --core >"$ARGO_TOKEN_FILE"
    kubectl config set-context --current --namespace=default >/dev/null )
  [[ -s "$ARGO_TOKEN_FILE" ]] || { echo "Jeton ArgoCD non généré" >&2; exit 1; }

  start_portal TF_KUBECONFIG="$CLUSTER_ACCESS" \
    ARGOCD_SERVER="localhost:$ARGO_PORT" ARGOCD_PLAINTEXT=true ARGOCD_AUTH_TOKEN="$(cat "$ARGO_TOKEN_FILE")"
  ready "k3d « $CLUSTER » + ArgoCD" down
  echo "  kubectl   : export KUBECONFIG=$CLUSTER_ACCESS"
}

stop_all() {
  for name in ui portal gitserve; do stop_one "$name"; done
}

# ArgoCD lit le dépôt GitOps de l'hôte par le nom host.k3d.internal. k3d
# l'inscrit dans CoreDNS à la création, mais k3s peut réécrire cette
# configuration juste après : le nom disparaît alors. On le remet si besoin.
ensure_host_alias() {
  local gateway hosts
  gateway="$(docker network inspect "k3d-$CLUSTER" -f '{{(index .IPAM.Config 0).Gateway}}')"
  for _ in $(seq 1 60); do
    if hosts="$(kubectl -n kube-system get configmap coredns -o jsonpath='{.data.NodeHosts}' 2>/dev/null)"; then
      if grep -q 'host\.k3d\.internal' <<<"$hosts"; then return 0; fi
      hosts="$(printf '%s\n%s host.k3d.internal\n' "$hosts" "$gateway")"
      kubectl -n kube-system patch configmap coredns --type merge \
        -p "$(HOSTS="$hosts" python3 -c 'import json,os;print(json.dumps({"data":{"NodeHosts":os.environ["HOSTS"]}}))')" >/dev/null
      echo "Nom host.k3d.internal remis dans CoreDNS ($gateway)."
      return 0
    fi
    sleep 2
  done
  echo "CoreDNS introuvable dans le cluster" >&2
  return 1
}

down() {
  stop_all
  if command -v k3d >/dev/null 2>&1 && k3d cluster list "$CLUSTER" >/dev/null 2>&1; then
    # k3d réécrit le kubeconfig courant à la suppression : on lui donne le
    # fichier de la démo, pour que ~/.kube/config ne soit jamais touché.
    mkdir -p "$ROOT/.kube"
    KUBECONFIG="$CLUSTER_ACCESS" k3d cluster delete "$CLUSTER"
  fi
  rm -f "$CLUSTER_ACCESS" "$ARGO_TOKEN_FILE"
  rm -rf "$DEMO_DIR"
}

case "${1:-}" in
  local) local_mode ;;
  up) up ;;
  stop) stop_all ;;
  down) down ;;
  *) echo "usage : $0 local|up|stop|down" >&2; exit 2 ;;
esac
