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
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/portal ./cmd/portal

# 3. Outils externes : versions épinglées, empreintes vérifiées.
FROM alpine:3.23 AS tools
RUN apk add --no-cache curl unzip
COPY scripts/install-tools.sh /install-tools.sh
RUN /install-tools.sh /out terraform tfsec conftest argocd

# 4. Exécution : utilisateur non root, rien d'autre que le nécessaire.
FROM alpine:3.23
RUN apk add --no-cache git openssh-client ca-certificates \
    && adduser -D -u 10001 -h /data portal
COPY --from=tools /out/ /usr/local/bin/
COPY --from=build /out/portal /usr/local/bin/portal
COPY --from=ui /web/dist /app/ui
COPY catalog /app/catalog
COPY policies /app/policies
ENV LISTEN_ADDR=:8080 \
    DATA_DIR=/data \
    CATALOG_DIR=/app/catalog \
    POLICY_DIR=/app/policies \
    UI_DIR=/app/ui \
    HOME=/data
USER 10001
WORKDIR /data
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["portal"]
