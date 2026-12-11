#!/bin/sh
# Preuve que l'image fonctionne sans aucun réseau et sans privilège.
#
#   ./scripts/smoke-offline.sh [IMAGE]            (docker par défaut)
#   CONTAINER_ENGINE=podman ./scripts/smoke-offline.sh [IMAGE]
#
# Le conteneur est lancé comme le pod de production : aucun réseau
# (--network none), racine en lecture seule, utilisateur non root, toutes les
# capacités retirées, mémoire et CPU bornés, seuls /data et /tmp inscriptibles.
# Le script y déroule une demande complète du module hermétique
# (plan, approbation, apply), puis vérifie l'arrêt propre sur SIGTERM.
# Tout passe par `exec` dans le conteneur : sans réseau, aucun port n'est joignable.
set -eu

IMAGE="${1:-infra-portal-ai:ci}"
ENGINE="${CONTAINER_ENGINE:-docker}"
NAME="portal-offline-$$"
USER_HEADER="X-Auth-Request-Email: smoke@example.com"
API="http://127.0.0.1:8080"

fail() {
  echo "ÉCHEC : $*" >&2
  "$ENGINE" logs "$NAME" 2>&1 | tail -n 40 >&2 || true
  exit 1
}
cleanup() { "$ENGINE" rm -f "$NAME" >/dev/null 2>&1 || true; }
trap cleanup EXIT

in_ctr() { "$ENGINE" exec "$NAME" "$@"; }
get() { in_ctr wget -qO- --header "$USER_HEADER" "$API$1"; }
post() { in_ctr wget -qO- --header "$USER_HEADER" --header "Content-Type: application/json" --post-data "$2" "$API$1"; }
# field NOM : première valeur de chaîne "NOM":"…" lue sur l'entrée.
field() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p" | head -n 1; }

"$ENGINE" run -d --name "$NAME" \
  --network none --read-only --user 10001:10001 \
  --cap-drop ALL --security-opt no-new-privileges \
  --memory 512m --cpus 0.5 --pids-limit 256 \
  --tmpfs /tmp:rw,size=64m,mode=1777 \
  --tmpfs /data:rw,size=256m,uid=10001,gid=10001,mode=0750 \
  -e TRUSTED_USER_HEADER=X-Auth-Request-Email -e REQUIRE_USER=true \
  -e GOMEMLIMIT=96MiB \
  "$IMAGE" >/dev/null

ready=0
for _ in $(seq 1 30); do
  if in_ctr wget -qO- "$API/readyz" >/dev/null 2>&1; then ready=1; break; fi
  sleep 1
done
[ "$ready" = 1 ] || fail "/readyz ne répond pas"
echo "prêt : $(in_ctr wget -qO- "$API/readyz")"
echo "version : $(in_ctr wget -qO- "$API/version")"

# Confinement : pas de réseau, pas de privilège, écriture dans /data et /tmp seulement.
[ "$(in_ctr ls /sys/class/net)" = "lo" ] || fail "le conteneur a une interface réseau"
[ "$(in_ctr id -u)" = "10001" ] || fail "le conteneur ne tourne pas sous l'utilisateur 10001"
in_ctr grep -q '^CapEff:[[:space:]]*0000000000000000$' /proc/1/status || fail "il reste des capacités"
in_ctr grep -q '^NoNewPrivs:[[:space:]]*1$' /proc/1/status || fail "no-new-privileges n'est pas actif"
for dir in / /app /app/terraform/providers /usr/local/bin /etc; do
  if in_ctr touch "$dir/.ecriture" 2>/dev/null; then fail "$dir est inscriptible"; fi
done
for dir in /data /tmp; do
  in_ctr touch "$dir/.ecriture" || fail "$dir n'est pas inscriptible"
  in_ctr rm "$dir/.ecriture"
done
echo "confinement : aucun réseau, uid 10001, aucune capacité, racine en lecture seule"

# Identité exigée : sans l'en-tête du proxy, l'API refuse.
if in_ctr wget -qO- "$API/api/catalog" >/dev/null 2>&1; then fail "l'API a répondu sans identité"; fi

# Sans cluster ni dépôt GitOps, deux modules sur trois sont indisponibles, et l'API le dit.
catalog="$(get /api/catalog)"
[ "$(printf '%s' "$catalog" | grep -o '"available":false' | wc -l)" = 2 ] || fail "deux modules indisponibles attendus : $catalog"
printf '%s' "$catalog" | grep -q 'TF_KUBECONFIG' || fail "raison absente pour le module qui demande un cluster"
printf '%s' "$catalog" | grep -q 'GITOPS_REPO_URL' || fail "raison absente pour le module GitOps"

# Chaîne complète du module hermétique : fmt, init (miroir local), validate,
# plan, tfsec, conftest, puis apply après approbation.
planned="$(post /api/requests '{"module":"service-record","params":{"team":"paiement","service":"api","owner_email":"lea@example.com"}}')"
id="$(printf '%s' "$planned" | field id)"
token="$(printf '%s' "$planned" | field token)"
status="$(printf '%s' "$planned" | field status)"
[ "$status" = "attente_approbation" ] && [ -n "$token" ] || fail "plan hors ligne en échec (état « $status ») : $planned"
echo "plan : demande $id en attente d'approbation"

applied="$(post "/api/requests/$id/approve" "{\"token\":\"$token\"}")"
status="$(printf '%s' "$applied" | field status)"
[ "$status" = "appliquee" ] || fail "apply hors ligne en échec (état « $status ») : $applied"
in_ctr test -s /data/stacks/service-record/paiement/api/terraform.tfstate || fail "l'état Terraform n'a pas été écrit"
echo "apply : demande $id livrée, état Terraform écrit"

# Le fournisseur vient du miroir de l'image : un lien, pas une copie.
link="$(in_ctr readlink -f "/data/requests/$id/.terraform/providers/registry.terraform.io/hashicorp/random")"
case "$link" in
  /data/*) ;;
  *) fail "dossier des fournisseurs inattendu : $link" ;;
esac
in_ctr sh -c "readlink -f /data/requests/$id/.terraform/providers/registry.terraform.io/hashicorp/random/*/linux_amd64" | grep -q '^/app/terraform/providers/' \
  || fail "le fournisseur ne vient pas du miroir de l'image"
echo "fournisseur : lien vers /app/terraform/providers, rien de téléchargé"

if [ "${SMOKE_STATS:-0}" = 1 ]; then
  "$ENGINE" stats --no-stream --format '{{.Name}} mémoire {{.MemUsage}} cpu {{.CPUPerc}}' "$NAME"
fi

# Arrêt propre : SIGTERM, code de sortie 0, et la ligne « portail arrêté ».
"$ENGINE" stop -t 30 "$NAME" >/dev/null
code="$("$ENGINE" inspect -f '{{.State.ExitCode}}' "$NAME")"
[ "$code" = 0 ] || fail "code de sortie $code après SIGTERM"
"$ENGINE" logs "$NAME" 2>&1 | grep -q '"msg":"portail arrêté"' || fail "pas de ligne d'arrêt propre dans les journaux"
if "$ENGINE" logs "$NAME" 2>&1 | grep -q "$token"; then fail "le jeton de confirmation figure dans les journaux"; fi
echo "arrêt : SIGTERM, code 0, aucun jeton dans les journaux"
echo "OK : l'image fait plan + apply sans réseau, sans privilège, racine en lecture seule."
