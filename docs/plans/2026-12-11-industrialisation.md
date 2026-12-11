# Plan — Début d'industrialisation de `infra-portal-ai`

## Contexte

Le démonstrateur du 10/12/2026 prouve la chaîne : demande, plan, analyse, approbation, livraison, retour arrière. Il tourne sur un poste. Il n'est pas prêt pour un cluster partagé : il télécharge des fournisseurs à chaque demande, ne refuse jamais rien, ne supprime jamais rien, et prend son identité dans un en-tête fixe.

But de ce lot : que le portail puisse tourner **en un seul exemplaire, dans un pod d'un cluster k3s de production partagé, sans jamais le saturer**, derrière un proxy d'authentification (oauth2-proxy et nginx, identité dans `X-Auth-Request-Email`).

Ce lot ne cherche pas la haute disponibilité, ni la séparation des rôles. Il reste petit.

## Ce qui change, en un schéma

```text
        avant                                   après
 ---------------------------          ------------------------------------------
 identité : X-Forwarded-User          en-tête réglable, e-mail accepté, 401 si exigée
 terraform init -> registre public    miroir dans l'image, registre fermé
 verrou sans limite                   1 chaîne, file de 4, puis 429
 délai : tue 1 processus              tue le groupe de processus
 /data grossit sans fin               historique plafonné, purge, audit tournant
 /healthz seulement                   /healthz, /readyz, /version
 journaux texte                       JSON sur la sortie standard
 arrêt : 10 s puis coupure            SIGTERM : finir (25 s) ou annuler proprement
 deploy/portal : ébauche              base saine + exemple de production borné
 CI : build de l'image                essai sans réseau, Trivy, SBOM, govulncheck
```

## Découpage en lots

| Lot | Contenu | Preuve |
|---|---|---|
| 1. Identité | `TRUSTED_USER_HEADER`, `REQUIRE_USER`, adresse e-mail acceptée, identité dans l'audit et l'historique, `GET /api/me` | `TestGuardrailIdentityComesFromTheTrustedHeaderOnly` |
| 2. Hors ligne | `scripts/mirror-providers.sh`, `image/offline.tfrc`, `TF_CLI_CONFIG_FILE` | Tests d'intégration `TestRealOffline…`, `scripts/smoke-offline.sh` avec `--network none` |
| 3. Modules indisponibles | Champ `reason` du catalogue, refus clair, carte grisée dans l'interface | `TestCatalogSaysWhyAModuleIsUnavailableAndTheRequestIsRefused`, deux tests Vitest |
| 4. Bornes de ressources | Délai et groupe de processus, file bornée, corps borné, débit par utilisateur, plafond de l'historique, purge, rotation de l'audit, cache partagé | `internal/portal/limits_test.go`, `internal/api/limits_test.go`, `internal/runner/runner_test.go`, `internal/audit/audit_test.go` |
| 5. Exploitation | Journaux JSON, `/readyz`, `/version`, arrêt propre, mesures | `TestGuardrailAccessLogIsOneJSONLinePerRequestAndNeverAToken`, `TestRealPortalStopsCleanlyOnSigterm`, `TestReadinessChecksCatalogToolsDataDirAndShutdown` |
| 6. Manifestes | Base complétée, `deploy/overlays/production-example` | `TestGuardrailProductionExampleCannotSaturateTheCluster` (construit par kustomize) |
| 7. Chaîne logicielle | Trivy, SBOM, `govulncheck`, `npm audit`, Dependabot, `release.yml`, `SECURITY.md`, `CHANGELOG.md` | Commandes jouées sur le poste |
| 8. Documentation | `docs/PRODUCTION.md`, README, ce plan | Relecture |

## Choix structurants

| Sujet | Choix | Raison |
|---|---|---|
| File d'attente | Un sémaphore à une place et un compteur d'attente, en mémoire. Au-delà de `MAX_QUEUE`, 429 immédiat | Le besoin est de borner, pas d'ordonnancer. Une file persistante irait avec plusieurs exemplaires |
| Demandeur parti | Une demande en file dont le client a fermé la connexion quitte la file. Un plan en cours est annulé. Une livraison en cours continue | Libérer la place vite, sans jamais couper un apply pour un onglet fermé |
| Arrêt | SIGTERM : `/readyz` à 503, la file est refusée, la chaîne en cours a 25 s, puis elle est annulée et enregistrée en échec | Le kubelet attend 45 s : le portail a toujours le temps d'écrire l'issue |
| Délai | Un groupe de processus par commande, tué par SIGKILL | Terraform lance ses fournisseurs : tuer le parent seul laisse des orphelins |
| Purge | À chaque demande enregistrée, au démarrage et toutes les heures. Elle garde les demandes en attente et les deux dernières livraisons de chaque objet | Le retour arrière Terraform relit la version précédente dans l'historique |
| Âge d'un dossier de travail | Lu dans l'identifiant de la demande, qui commence par sa date | Aucune lecture de fichier pour décider |
| Journal d'audit | Rotation à un seul fichier précédent | Le disque porte au plus deux fois la borne ; la copie complète part sur la sortie standard |
| Miroir des fournisseurs | Forme dépliée (« unpacked »), dans l'image | `terraform init` pose un lien, sans copie ni écriture : 64 Kio dans `/data` après une demande |
| Mode en ligne | `TF_CLI_CONFIG_FILE` vide | Le développement et la démo gardent le registre public, sans option de plus |
| Identité | Jeu de caractères d'une adresse e-mail, 254 au plus, lu dans un seul en-tête | L'identité finit dans un message de commit et dans l'audit : ni espace, ni guillemet, ni chevron |
| Débit | Seau par utilisateur, sur les écritures seulement | Les lectures de l'interface ne coûtent rien ; les écritures lancent une chaîne ou un appel au modèle |
| Analyse de l'image | Contrôle bloquant sur le système et le portail ; rapport non bloquant sur les outils tiers | Un contrôle rouge en permanence, pour des binaires qu'on ne peut pas corriger ici, ne serait plus lu |
| Manifestes | Test Go qui construit l'exemple avec `kustomize`, épinglé comme les autres outils | Le test juge ce qui serait vraiment appliqué, patchs compris |
| Quota | Exactement la place d'un pod | Avec `Recreate`, il n'y a jamais deux pods : le quota peut être strict |

## Vérification

Commandes jouées le 11/12/2026, toutes vertes.

```bash
gofmt -l . ; go vet ./... ; golangci-lint run ./...
go test -race ./...                                       # 123 tests
opa test policies/                                        # 28 tests
go test -tags integration -count=1 ./tests/integration/   # 11 tests
cd web && npm run lint && npm test && npm run build       # 22 tests
docker build -t infra-portal-ai . && ./scripts/smoke-offline.sh infra-portal-ai
./scripts/scan-image.sh infra-portal-ai scan              # Trivy + SBOM
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./... ; (cd web && npm audit --omit=dev)
./scripts/demo.sh up && go test -tags e2e -count=1 ./tests/e2e/ && ./scripts/demo.sh down
```

En plus, l'exemple de production a été appliqué une fois, à la main, sur le cluster k3d de la démo, avec l'image construite ici. Constaté : pod prêt sous la politique « restricted », plan et apply du module hermétique dans le pod, 401 sans en-tête d'identité, sortie vers Internet et vers l'API Kubernetes refusées, DNS résolu, entrée refusée depuis un autre namespace, second pod refusé par le quota, historique conservé après un redémarrage.

## Écarts constatés à la réalisation

- **Analyse de l'image.** La demande était : échec sur toute faille HIGH ou CRITICAL corrigeable. Appliquée à l'image entière, elle échoue sur 167 failles, toutes dans les outils tiers embarqués (`argocd`, `tfsec`, `terraform`, `conftest`, fournisseurs). Le contrôle bloquant couvre donc le système de l'image et le binaire du portail ; les outils tiers ont un rapport non bloquant. Monter leurs versions est un chantier à part : il touche les fichiers de verrou du catalogue et demande de rejouer la démo. Détail dans `SECURITY.md`.
- **Failles de l'image de base.** Trivy a trouvé 7 failles HIGH corrigeables dans les paquets Alpine. L'image applique maintenant `apk upgrade` à la construction : il n'en reste aucune.
- **Modules indisponibles.** Le portail refusait déjà ces modules et l'interface affichait déjà une pastille. Ce lot renomme le champ en `reason`, grise la carte, affiche la raison sans ouvrir le formulaire, et ajoute les tests côté API. Le refus reste une demande « refusée » dans l'historique (HTTP 201), comme les autres refus de validation, et non une erreur HTTP.
- **Corps trop gros.** Le code rendu passe de 400 à 413.
- **Exclusion de la voie directe.** La configuration Terraform exclut `*/*/*` et non `*/*` : le motif à trois segments ferme aussi les registres autres que le registre public.
- **Cache des fournisseurs.** Le portail passait déjà un cache partagé à Terraform. Avec le miroir déplié, ce cache ne contient plus que des liens. Un test le verrouille.
- **Journal d'audit.** Sa copie passe de la sortie d'erreur à la sortie standard, avec les autres journaux. Sa rotation n'était pas demandée ; sans elle, `/data` grossissait quand même.
- **Sortie des commandes.** Le plafond de 8 Mio par flux n'était pas demandé. Sans lui, la borne mémoire dépendait de ce qu'une commande écrit.
- **Livraison et navigateur.** Une livraison s'arrêtait si le navigateur fermait la connexion. Elle continue maintenant jusqu'au bout ; seul l'arrêt forcé du portail l'annule.
- **Délai par chaîne.** Seul le délai par commande existe. Une chaîne de plusieurs commandes lentes peut durer plus de 300 s. C'est noté dans les limites du README.
- **Réseau de l'exemple.** « Tout refusé sauf l'ingress et le DNS » ferme aussi la voie GitOps et la lecture de `/metrics` par Prometheus. Les règles à ajouter sont décrites dans `docs/PRODUCTION.md`, pas fournies en fichiers.
- **Consommation mémoire.** Mesurée sur le module hermétique seulement (pic de 66 Mio). Le module `team-namespace` n'a pas été mesuré en conteneur.
- **Essai en pod.** Fait à la main sur k3d, sans contrôleur d'ingress ni oauth2-proxy. Il n'est pas dans la CI.
- **Workflows.** `release.yml` et les nouvelles étapes de `ci.yml` n'ont pas tourné sur GitHub : rien n'a été poussé. Seule leur syntaxe YAML est vérifiée, et leurs commandes jouées sur le poste.
- **Version.** Aucun tag n'a été créé. Le CHANGELOG range ce lot sous « Non publié ».
