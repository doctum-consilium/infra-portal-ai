#!/bin/sh
# Analyse de l'image avec Trivy, et inventaire de ce qu'elle contient (SBOM).
#
#   ./scripts/scan-image.sh IMAGE DOSSIER_DE_SORTIE
#
# 1. Contrôle bloquant : échec si une faille HIGH ou CRITICAL corrigeable
#    touche ce que ce dépôt construit — les paquets du système de l'image et
#    le binaire du portail.
# 2. Rapport non bloquant : les mêmes failles dans les outils tiers embarqués
#    (terraform, tfsec, conftest, argocd, fournisseurs Terraform). Ce sont des
#    binaires publiés par d'autres projets, épinglés dans
#    scripts/install-tools.sh et dans le catalogue : leur correctif est une
#    montée de version, pas un changement de ce dépôt. Voir SECURITY.md.
# 3. SBOM de l'image entière, au format CycloneDX.
set -eu

IMAGE="${1:?usage : scan-image.sh IMAGE DOSSIER_DE_SORTIE}"
OUT="${2:?usage : scan-image.sh IMAGE DOSSIER_DE_SORTIE}"
mkdir -p "$OUT"

THIRD_PARTY="usr/local/bin/terraform usr/local/bin/tfsec usr/local/bin/conftest usr/local/bin/argocd"
skip=""
for file in $THIRD_PARTY; do skip="$skip --skip-files $file"; done

echo "SBOM (CycloneDX) : $OUT/sbom.cdx.json"
trivy image --quiet --format cyclonedx --output "$OUT/sbom.cdx.json" "$IMAGE"

echo "Rapport des outils tiers embarqués (non bloquant) : $OUT/outils-embarques.txt"
trivy image --quiet --scanners vuln --severity HIGH,CRITICAL --ignore-unfixed \
  --exit-code 0 --format table --output "$OUT/outils-embarques.txt" "$IMAGE"

echo "Contrôle bloquant : système de l'image et binaire du portail"
# shellcheck disable=SC2086 # la liste d'options est découpée exprès
trivy image --quiet --scanners vuln --severity HIGH,CRITICAL --ignore-unfixed \
  --exit-code 1 $skip --skip-dirs app/terraform/providers "$IMAGE"
echo "OK : aucune faille HIGH ou CRITICAL corrigeable dans le système de l'image ni dans le portail."
