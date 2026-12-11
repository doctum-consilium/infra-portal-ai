# 1. Interface : construite par Vite, servie ensuite par le backend Go.
FROM node:24-alpine AS ui
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-fund --no-audit
COPY web/ ./
RUN npm run build

# 2. Backend : un binaire statique.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
# Identité du binaire, rendue par /version. La CI et le workflow de release
# les renseignent ; un build à la main garde « dev ».
ARG VERSION=dev
ARG COMMIT=inconnu
ARG BUILD_DATE=inconnue
RUN V=github.com/doctum-consilium/infra-portal-ai/internal/version \
    && CGO_ENABLED=0 go build -trimpath \
       -ldflags="-s -w -X $V.Version=$VERSION -X $V.Commit=$COMMIT -X $V.Date=$BUILD_DATE" \
       -o /out/portal ./cmd/portal

# 3. Outils externes : versions épinglées, empreintes vérifiées.
FROM alpine:3.23 AS tools
RUN apk add --no-cache curl unzip
COPY scripts/install-tools.sh /install-tools.sh
RUN /install-tools.sh /out terraform tfsec conftest argocd
# Miroir des fournisseurs Terraform du catalogue, aux versions verrouillées par
# chaque .terraform.lock.hcl. C'est le seul téléchargement de fournisseurs : à
# l'exécution, le portail n'en fait aucun.
COPY scripts/mirror-providers.sh /mirror-providers.sh
COPY catalog /catalog
RUN PATH="/out:$PATH" /mirror-providers.sh /catalog /mirror

# 4. Exécution : utilisateur non root, rien d'autre que le nécessaire.
FROM alpine:3.23
# `apk upgrade` : l'image prend les correctifs de sécurité publiés depuis la
# sortie de l'image de base (la CI échoue sur une faille corrigeable).
RUN apk upgrade --no-cache \
    && apk add --no-cache git openssh-client ca-certificates \
    && adduser -D -u 10001 -h /data portal
COPY --from=tools /out/ /usr/local/bin/
COPY --from=build /out/portal /usr/local/bin/portal
COPY --from=ui /web/dist /app/ui
COPY catalog /app/catalog
COPY policies /app/policies
COPY --from=tools /mirror /app/terraform/providers
COPY image/offline.tfrc /app/terraform/offline.tfrc
# TF_CLI_CONFIG_FILE : Terraform ne connaît que le miroir de l'image. Le
# conteneur n'écrit que dans /data et /tmp.
ENV LISTEN_ADDR=:8080 \
    DATA_DIR=/data \
    CATALOG_DIR=/app/catalog \
    POLICY_DIR=/app/policies \
    UI_DIR=/app/ui \
    TF_CLI_CONFIG_FILE=/app/terraform/offline.tfrc \
    HOME=/data
ARG VERSION=dev
ARG COMMIT=inconnu
LABEL org.opencontainers.image.title="infra-portal-ai" \
      org.opencontainers.image.description="Portail de demandes d'infrastructure, avec garde-fous" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$COMMIT"
USER 10001
WORKDIR /data
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["portal"]
