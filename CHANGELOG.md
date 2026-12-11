# Journal des versions

Les changements notables de ce projet sont consignés ici. Le format suit [Keep a Changelog](https://keepachangelog.com/fr/1.1.0/), et les versions suivent le [versionnage sémantique](https://semver.org/lang/fr/).

## [Non publié]

Début d'industrialisation : le portail peut tourner en un exemplaire dans un cluster k3s partagé, derrière un proxy d'authentification, sans le saturer.

### Ajouté

- Identité : en-tête de confiance réglable (`TRUSTED_USER_HEADER`), adresse e-mail acceptée comme identité, `REQUIRE_USER=true` pour répondre 401 sans elle, route `GET /api/me`.
- Image sans téléchargement à l'exécution : miroir local des fournisseurs Terraform du catalogue et configuration Terraform qui ferme le registre public (`TF_CLI_CONFIG_FILE`).
- Bornes de ressources : file d'attente bornée (`MAX_QUEUE`, 429), débit par utilisateur (`RATE_LIMIT_PER_MINUTE`, 429), taille du corps réglable (`MAX_BODY_BYTES`, 413), plafond de l'historique (`MAX_REQUESTS`), purge des dossiers de travail (`WORKDIR_TTL_HOURS`), rotation du journal d'audit (`AUDIT_MAX_BYTES`), délai par commande réglable (`COMMAND_TIMEOUT_SECONDS`).
- Exploitation : journaux en JSON sur la sortie standard, `/readyz`, `/version`, arrêt propre sur SIGTERM (`SHUTDOWN_GRACE_SECONDS`), `LOG_LEVEL`.
- Mesures Prometheus : `infra_portal_chain_duration_seconds`, `infra_portal_queue_depth`, `infra_portal_queue_capacity`, `infra_portal_chain_running`, `infra_portal_rejections_total`, `infra_portal_command_timeouts_total`, `infra_portal_purged_total`, `infra_portal_build_info`.
- Manifestes : `deploy/overlays/production-example` (quota, limites par défaut, priorité basse, choix de nœuds, volume persistant, réseau fermé, entrée derrière oauth2-proxy).
- Chaîne logicielle : analyse Trivy, SBOM CycloneDX, `govulncheck`, `npm audit`, Dependabot, workflow de publication sur GHCR avec attestation de provenance, `SECURITY.md`.
- Documentation : `docs/PRODUCTION.md`.

### Modifié

- À l'échéance du délai, une commande est tuée avec tous ses enfants, et sa sortie gardée en mémoire est plafonnée à 8 Mio par flux.
- Une livraison en cours ne s'arrête plus quand le navigateur ferme la connexion.
- Le catalogue rend la raison d'indisponibilité d'un module dans le champ `reason` (auparavant `unavailable_reason`). L'interface grise le module et affiche cette raison.
- Un corps de requête trop gros rend 413 (auparavant 400).
- Le journal d'audit est copié sur la sortie standard (auparavant la sortie d'erreur), avec les autres journaux.
- Manifestes de base : limite CPU ramenée de 1 cœur à 500m, limites de stockage éphémère, sondes `/healthz` et `/readyz` distinctes, délai d'arrêt de 45 s.
- L'image applique les correctifs de sécurité de son image de base à la construction.

### À savoir avant de mettre à jour

- Un client qui lisait `unavailable_reason` dans `GET /api/catalog` doit lire `reason`.
- Les valeurs par défaut gardent le comportement du démonstrateur : en-tête `X-Forwarded-User`, identité facultative. L'image, elle, passe en mode hors ligne par défaut ; mettez `TF_CLI_CONFIG_FILE` à vide pour retrouver le téléchargement depuis le registre.
- Le format du dossier de données n'a pas changé.

## [0.1.0] — 2026-12-10

Démonstrateur : catalogue de trois modules, traduction d'un texte libre en `{module, params}`, plan, analyse (`tfsec`, `conftest`), confirmation en deux temps, livraison par Terraform ou par GitOps avec ArgoCD, retour arrière, journal d'audit, interface web, démo sur k3d. Cette version n'a pas été publiée sous forme d'image.
