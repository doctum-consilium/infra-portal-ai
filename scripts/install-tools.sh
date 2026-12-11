#!/bin/sh
# Installe les outils externes du portail, à version épinglée, et vérifie
# l'empreinte SHA-256 de chaque téléchargement. Linux amd64 seulement.
#
#   ./scripts/install-tools.sh DOSSIER [outil…]
#
# Sans liste d'outils, tout est installé. Le Dockerfile et la CI s'en servent :
# une seule liste de versions pour tout le dépôt.
set -eu

DEST="${1:?usage : install-tools.sh DOSSIER [outil…]}"
shift
TOOLS="${*:-terraform tfsec conftest opa argocd golangci-lint kustomize trivy}"

TERRAFORM_VERSION=1.16.4
TERRAFORM_SHA256=dc94af0eef1147718ad7c8daea792ed199e3e0492eec180d0adafa2a65a879df
TFSEC_VERSION=1.28.14
TFSEC_SHA256=a32d0799bbefababaa4fcd814da9f4d251cd932789590b99d1d5fcb89ace6f68
CONFTEST_VERSION=0.71.1
CONFTEST_SHA256=c3f6b2a753bd56e377a1e51a95ae3e057f926f2e9139f7d5b5dfbbaf810f7985
OPA_VERSION=1.23.2
OPA_SHA256=287fd4055e516c612d6beaf04d29413cdea2c3bcbac57d8e0b385f83ec025c5b
ARGOCD_VERSION=3.4.4
ARGOCD_SHA256=b93c312956880c9597a246a7d1e705fbb7ee7f19c5229affdec99b26d5663e09
GOLANGCI_VERSION=2.16.0
GOLANGCI_SHA256=9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758
KUSTOMIZE_VERSION=5.8.3
KUSTOMIZE_SHA256=cb9e31198d3f63b44848bd0afc4c8efc56e6cfef9c93a4a39a211940e6decd61
TRIVY_VERSION=0.77.0
TRIVY_SHA256=c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6

mkdir -p "$DEST"
WORK="$(mktemp -d)"
trap 'rm -r "$WORK"' EXIT

# fetch URL EMPREINTE FICHIER : télécharge, puis refuse le fichier si l'empreinte diffère.
fetch() {
  curl -fsSL -o "$WORK/$3" "$1"
  echo "$2  $WORK/$3" | sha256sum -c - >/dev/null || { echo "Empreinte inattendue pour $3" >&2; exit 1; }
}

for tool in $TOOLS; do
  case "$tool" in
    terraform)
      fetch "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_linux_amd64.zip" "$TERRAFORM_SHA256" terraform.zip
      unzip -q -o "$WORK/terraform.zip" terraform -d "$WORK"
      install -m 755 "$WORK/terraform" "$DEST/terraform" ;;
    tfsec)
      fetch "https://github.com/aquasecurity/tfsec/releases/download/v${TFSEC_VERSION}/tfsec-linux-amd64" "$TFSEC_SHA256" tfsec
      install -m 755 "$WORK/tfsec" "$DEST/tfsec" ;;
    conftest)
      fetch "https://github.com/open-policy-agent/conftest/releases/download/v${CONFTEST_VERSION}/conftest_${CONFTEST_VERSION}_Linux_x86_64.tar.gz" "$CONFTEST_SHA256" conftest.tar.gz
      tar -xzf "$WORK/conftest.tar.gz" -C "$WORK" conftest
      install -m 755 "$WORK/conftest" "$DEST/conftest" ;;
    opa)
      fetch "https://github.com/open-policy-agent/opa/releases/download/v${OPA_VERSION}/opa_linux_amd64_static" "$OPA_SHA256" opa
      install -m 755 "$WORK/opa" "$DEST/opa" ;;
    argocd)
      fetch "https://github.com/argoproj/argo-cd/releases/download/v${ARGOCD_VERSION}/argocd-linux-amd64" "$ARGOCD_SHA256" argocd
      install -m 755 "$WORK/argocd" "$DEST/argocd" ;;
    golangci-lint)
      fetch "https://github.com/golangci/golangci-lint/releases/download/v${GOLANGCI_VERSION}/golangci-lint-${GOLANGCI_VERSION}-linux-amd64.tar.gz" "$GOLANGCI_SHA256" golangci.tar.gz
      tar -xzf "$WORK/golangci.tar.gz" -C "$WORK"
      install -m 755 "$WORK/golangci-lint-${GOLANGCI_VERSION}-linux-amd64/golangci-lint" "$DEST/golangci-lint" ;;
    kustomize)
      fetch "https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2Fv${KUSTOMIZE_VERSION}/kustomize_v${KUSTOMIZE_VERSION}_linux_amd64.tar.gz" "$KUSTOMIZE_SHA256" kustomize.tar.gz
      tar -xzf "$WORK/kustomize.tar.gz" -C "$WORK" kustomize
      install -m 755 "$WORK/kustomize" "$DEST/kustomize" ;;
    trivy)
      fetch "https://github.com/aquasecurity/trivy/releases/download/v${TRIVY_VERSION}/trivy_${TRIVY_VERSION}_Linux-64bit.tar.gz" "$TRIVY_SHA256" trivy.tar.gz
      tar -xzf "$WORK/trivy.tar.gz" -C "$WORK" trivy
      install -m 755 "$WORK/trivy" "$DEST/trivy" ;;
    *)
      echo "Outil inconnu : $tool" >&2
      exit 2 ;;
  esac
  echo "installé : $tool"
done
