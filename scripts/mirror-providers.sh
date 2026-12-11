#!/bin/sh
# Construit le miroir local des fournisseurs Terraform du catalogue, pour que
# le portail n'ait rien à télécharger à l'exécution.
#
#   ./scripts/mirror-providers.sh CATALOGUE DOSSIER
#
# Pour chaque module, `terraform providers mirror` télécharge exactement les
# versions du fichier .terraform.lock.hcl et vérifie leurs empreintes. Les
# archives sont ensuite dépliées (forme « unpacked ») : `terraform init` pose
# alors un simple lien vers le miroir, sans copie ni écriture.
# Linux amd64 seulement, comme le reste de l'image. Le dossier temporaire suit
# TMPDIR.
set -eu

CATALOG="${1:?usage : mirror-providers.sh CATALOGUE DOSSIER}"
DEST="${2:?usage : mirror-providers.sh CATALOGUE DOSSIER}"
PLATFORM=linux_amd64

WORK="$(mktemp -d)"
trap 'rm -r "$WORK"' EXIT
mkdir -p "$DEST" "$WORK/packed"

found=0
for lock in "$CATALOG"/*/terraform/.terraform.lock.hcl; do
  [ -f "$lock" ] || continue
  found=1
  module="$(basename "$(dirname "$(dirname "$lock")")")"
  # Copie de travail : le catalogue reste intact.
  mkdir -p "$WORK/src/$module"
  cp "$(dirname "$lock")"/*.tf "$lock" "$WORK/src/$module/"
  terraform -chdir="$WORK/src/$module" providers mirror -platform="$PLATFORM" "$WORK/packed" >/dev/null
  echo "miroir : $module"
done
[ "$found" = 1 ] || { echo "Aucun module Terraform verrouillé dans $CATALOG" >&2; exit 1; }

# hôte/espace/type/terraform-provider-type_VERSION_linux_amd64.zip
#   → hôte/espace/type/VERSION/linux_amd64/
find "$WORK/packed" -name "*_${PLATFORM}.zip" | while read -r zip; do
  rel="${zip#"$WORK/packed/"}"
  name="$(basename "$zip" "_${PLATFORM}.zip")"
  version="${name##*_}"
  target="$DEST/$(dirname "$rel")/$version/$PLATFORM"
  mkdir -p "$target"
  unzip -q -o "$zip" -d "$target"
  echo "fournisseur : $(dirname "$rel") $version"
done
