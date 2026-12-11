# infra-portal-ai

[![CI](https://github.com/doctum-consilium/infra-portal-ai/actions/workflows/ci.yml/badge.svg)](https://github.com/doctum-consilium/infra-portal-ai/actions/workflows/ci.yml)

Un portail où une équipe demande de l'infrastructure en une phrase, sans que l'IA écrive une seule ligne de code.

L'équipe remplit un formulaire ou décrit son besoin en texte libre. Le portail choisit un module dans un catalogue validé, remplit ses paramètres, montre le plan et les constats de sécurité, puis attend qu'un humain approuve. Rien n'est créé avant.

## Le problème

Demander à un modèle de langage d'écrire du Terraform ou du YAML, puis l'appliquer, c'est exécuter du code que personne n'a relu. Le modèle peut inventer une ressource, ouvrir un port, ou glisser une commande dans une chaîne.

À l'inverse, un catalogue de modules sans assistance oblige chaque équipe à connaître les modules, leurs variables et leurs bornes.

`infra-portal-ai` sépare les deux rôles. L'IA traduit une phrase en un choix : **un module du catalogue et des valeurs de paramètres**. Tout le reste est du code déterministe : validation, assemblage, plan, analyse, confirmation, livraison.

## Ce que fait le portail

| Étape | Ce qui se passe | Qui décide |
|---|---|---|
| 1. Demande | Formulaire généré depuis le schéma du module, ou texte libre traduit par l'IA en `{module, params}` | Le demandeur |
| 2. Validation | Chaque paramètre est comparé au schéma : type, bornes, liste de valeurs, format | Le portail |
| 3. Assemblage | Le code est construit par une bibliothèque (`hclwrite`), jamais par collage de texte | Le portail |
| 4. Plan | `terraform fmt`, `init`, `validate`, `plan` ; ou rendu des manifestes et diff avec le dépôt Git | Le portail |
| 5. Analyse | `tfsec` (analyse statique de Terraform) et `conftest` (politiques OPA écrites en Rego) | Le portail |
| 6. Revue | Écran avec le diff, le code assemblé et les constats. Un constat bloquant interdit l'approbation | Un humain |
| 7. Livraison | Voie GitOps : commit Git puis synchronisation ArgoCD. Voie Terraform : `apply` du plan enregistré | Le portail, après approbation |
| 8. Historique | Chaque demande est gardée. La dernière livraison d'un objet peut être annulée | Un humain |

Le catalogue fourni contient trois modules.

| Module | Type | Ce qu'il crée | Besoin d'un cluster |
|---|---|---|---|
| `team-namespace` | Terraform | Namespace d'équipe, quota, limites par défaut, NetworkPolicy fermée | Oui |
| `service-record` | Terraform | Fiche de service dans un inventaire (aucune API externe) | Non |
| `web-app` | Manifestes Kubernetes | Deployment durci et Service interne, livrés par GitOps | Non pour le commit, oui pour ArgoCD |

Aucun module ne demande de compte cloud.

## Architecture

```mermaid
flowchart TD
    U["Interface web<br/>React + TypeScript"] -->|JSON| A
    A["API Go (net/http)<br/>/api /healthz /readyz /version /metrics"] --> S["Service du portail"]
    S -.->|texte libre| L[("LLM<br/>API compatible OpenAI<br/>ou faux modèle")]
    L -.->|"{module, params} seulement"| S
    S --> V["Catalogue<br/>validation par schéma"]
    V --> B["Assemblage<br/>hclwrite / gabarits"]
    B --> P["Plan + analyse<br/>tfsec, conftest"]
    P --> T["Jeton de confirmation<br/>lié à l'empreinte du plan"]
    T -->|approbation humaine| R{"Type de module"}
    R -->|Terraform| X["terraform apply<br/>du plan enregistré"]
    R -->|Manifestes| G["git commit + push"]
    G --> Y["argocd app sync"]
    Y --> K[("Cluster k3s")]
    X --> K
    S --> J[("Journal d'audit JSON<br/>Historique")]

    subgraph E["Exécuteur unique"]
        direction LR
        E1["Liste blanche de commandes<br/>jamais de shell"]
    end
    P --> E
    X --> E
    G --> E
    Y --> E
```

Toutes les commandes externes (`terraform`, `tfsec`, `conftest`, `git`, `argocd`) passent par une seule interface, `runner.Runner`. Elle a deux formes : l'exécuteur réel, qui lance un binaire avec une liste d'arguments, et un exécuteur simulé qui sert aux tests unitaires.

Sur la voie GitOps, le portail ne parle jamais à l'API Kubernetes. Il écrit dans Git et demande une synchronisation. C'est ArgoCD qui applique.

## Les garde-fous, et le test qui prouve chacun

| Garde-fou | Ce qu'il garantit | Test qui le prouve |
|---|---|---|
| 1. Liste blanche de modules et de paramètres | Un module inconnu, un paramètre non déclaré, une valeur hors bornes ou hors format sont refusés avant toute commande | `TestGuardrailUnknownModuleIsRefused`, `TestGuardrailUndeclaredParamIsRefused`, `TestGuardrailOutOfBoundsOrWrongTypeIsRefused` |
| | Les injections (`"; rm -rf`, `${...}`, guillemets, saut de ligne) sont refusées par le schéma et n'atteignent aucune commande | `TestGuardrailInjectionInParamIsRefused`, `TestGuardrailInjectionNeverReachesACommand` |
| | Même si une valeur hostile passait le schéma, elle resterait une donnée dans le code assemblé | `TestGuardrailHostileValueStaysALiteralInHCL`, `TestGuardrailHostileValueStaysALiteralInYAML`, `TestRealTerraformTreatsHostileValuesAsData` |
| | La réponse du modèle n'est lue que si elle contient `module` et `params`, rien d'autre. L'API refuse tout champ inconnu, donc tout code brut | `TestGuardrailModelOutputWithAnythingElseIsRefused`, `TestGuardrailModelOnlyProposesModuleAndParams`, `TestGuardrailAPIRefusesUnknownFieldsAndRawCode` |
| | Les commandes externes sont une liste fermée. Aucun shell, aucun `terraform destroy`, aucun `git push --force` | `TestGuardrailNoShellIsEverAllowed`, `TestGuardrailAllowlistRefusesDangerousCommands`, `TestGuardrailExecPassesArgumentsLiterally` |
| 2. Moindre privilège | La voie GitOps ne lance que `git` et `argocd` : jamais `kubectl`, jamais `terraform` | `TestGuardrailGitOpsRouteNeverTouchesTheCluster`, `TestAuditShowsCommandsAndNeverKubectlNorTokens` (e2e) |
| | Le compte ArgoCD du portail ne peut que lire et synchroniser son projet | `TestGuardrailArgoAccountCanOnlySyncItsProject`, `TestPortalArgoTokenCanOnlySync` (e2e) |
| | Le projet ArgoCD n'accepte ni objet de cluster, ni namespace système | `TestGuardrailAppProjectIsClosed`, `TestArgoProjectRefusesAClusterRoleBindingPushedByHand` (e2e) |
| | Déployé dans k3s, le portail n'a aucun droit sur le cluster, donc aucun accès aux Secrets | `TestGuardrailPortalServiceAccountCannotReadSecrets`, `TestPortalServiceAccountHasNoRightsInTheCluster` (e2e) |
| 3. Confirmation en deux temps | Rien n'est appliqué avant l'approbation | `TestGuardrailNothingIsAppliedBeforeApproval` |
| | Le jeton est aléatoire, à usage unique, et il expire | `TestGuardrailTokenIsSingleUseAndRequired`, `TestGuardrailExpiredTokenIsRefused` |
| | Le jeton est lié à une demande et à l'empreinte exacte de son plan. Si le plan ou le dépôt change, il ne vaut plus rien | `TestGuardrailTokenIsBoundToTheExactPlan`, `TestGuardrailTokenOfAnotherRequestIsRefused`, `TestGuardrailGitOpsTokenIsVoidWhenTheRepositoryMoved`, `TestRealPlanChangedAfterTokenIsNotApplied` |
| | Un constat bloquant interdit l'approbation. Un analyseur en panne aussi | `TestGuardrailBlockingFindingForbidsApproval`, `TestGuardrailScannerFailureForbidsApproval` |
| | Un plan Terraform qui détruit est bloqué par politique. Avec la dérogation `ALLOW_DESTROY`, il redevient approuvable, toujours avec jeton | `TestGuardrailPlanWithDestroyIsBlocked`, `TestGuardrailDestroyWithWaiverStillNeedsTheToken`, `TestRealConftestDeniesARealDestroyPlan` |
| | Chaque ressource du catalogue porte `prevent_destroy`. Terraform lui-même refuse de la détruire | `TestGuardrailCatalogRefusesResourceWithoutPreventDestroy`, `TestEveryResourceOfTheRealCatalogIsProtected`, `TestRealPreventDestroyStopsADestroyPlan` |
| 4. Journal d'audit | Chaque action et chaque commande donnent une ligne JSON. Aucun jeton n'y figure | `TestGuardrailAuditRecordsEveryActionAndNoToken`, `TestGuardrailEveryRecordIsOneJSONLine` |
| 5. Dry-run et retour arrière | Avec `DRY_RUN=true`, le portail planifie et analyse, mais ne livre rien | `TestGuardrailDryRunNeverAppliesNorCommits` |
| | Un retour arrière est une nouvelle demande, avec son plan et son propre jeton | `TestGuardrailTerraformRollbackReappliesPreviousVersionAfterItsOwnConfirmation`, `TestGuardrailGitOpsRollbackIsARevertWithItsOwnConfirmation`, `TestGuardrailRollbackOfFirstTerraformVersionIsRefused` |

| 6. Bornes de ressources | Une commande qui dépasse son délai est tuée, avec ses enfants. Sa sortie gardée en mémoire est plafonnée | `TestExecKillsTheWholeProcessGroupOnTimeout`, `TestExecKillsTheCommandWhenTheContextIsCancelled`, `TestExecCapsTheOutputKeptInMemory` |
| | Une seule chaîne plan/apply tourne à la fois. La file d'attente est bornée : au-delà, 429 | `TestGuardrailOneChainAtATimeAndBoundedQueue`, `TestQueuedRequestLeavesWhenItsCallerIsGone` |
| | Le corps des requêtes est borné (413) et les écritures sont limitées par utilisateur (429) | `TestGuardrailBodyLargerThanTheLimitIsRefused`, `TestGuardrailRateLimitIsPerUser`, `TestLimiterKeepsABoundedTable` |
| | Le dossier de données ne grossit pas sans fin : historique plafonné, dossiers de travail purgés, journal d'audit tournant | `TestGuardrailHistoryIsCappedAndKeepsWhatRollbackNeeds`, `TestGuardrailOldWorkdirsArePurged`, `TestGuardrailAuditFileIsBounded` |
| | Les fournisseurs Terraform viennent de l'image, par un lien. Rien n'est téléchargé ni copié à l'exécution | `TestRealOfflineMirrorServesPlanAndApplyWithoutTheRegistry`, `TestRealOfflineConfigNeverFallsBackToTheRegistry`, `TestTerraformSharesOnePluginCacheAndGetsTheOfflineConfig`, `scripts/smoke-offline.sh` (image, `--network none`) |
| | Déployé avec l'exemple de production, le portail est borné par ses limites, le quota du namespace, une priorité basse et un réseau fermé | `TestGuardrailProductionExampleCannotSaturateTheCluster`, `TestGuardrailBaseIsBoundedAndUnprivileged` |
| 7. Identité et exploitation | L'identité vient du seul en-tête de confiance. Exigée, son absence rend 401. Elle va dans l'historique et l'audit | `TestGuardrailIdentityComesFromTheTrustedHeaderOnly`, `TestActorComesFromTheProxyHeaderOrDefault` |
| | Un module indisponible est annoncé avec sa raison et refusé sans commande | `TestCatalogSaysWhyAModuleIsUnavailableAndTheRequestIsRefused`, `TestClusterModuleIsUnavailableWithoutClusterAccess` |
| | Chaque requête laisse une ligne JSON, sans jeton ni chaîne de requête | `TestGuardrailAccessLogIsOneJSONLinePerRequestAndNeverAToken` |
| | À l'arrêt, la chaîne en cours finit ou est annulée ; la file est refusée | `TestCloseLetsTheRunningChainFinishAndRefusesTheQueue`, `TestDeliveryIgnoresClientDisconnectButStopsOnForcedShutdown`, `TestRealPortalStopsCleanlyOnSigterm` |
| | `/healthz` dit « vivant », `/readyz` dit « prêt », `/version` dit ce qui tourne | `TestReadyzIsDistinctFromHealthz`, `TestReadinessChecksCatalogToolsDataDirAndShutdown`, `TestVersionEndpointReportsTheBuild` |

Les tests marqués « e2e » tournent contre un vrai cluster k3d avec ArgoCD. Les tests `TestReal…` lancent les vrais `terraform`, `tfsec`, `conftest` et `git`. Les autres utilisent l'exécuteur simulé.

La procédure de retour arrière est dans [docs/ROLLBACK.md](docs/ROLLBACK.md). Le déploiement dans un cluster partagé est dans [docs/PRODUCTION.md](docs/PRODUCTION.md).

## Démarrer en une commande

Sans cluster. Il faut Go, Node.js, `git`, `terraform`, `tfsec` et `conftest`.

```bash
./scripts/install-tools.sh "$HOME/.local/bin" terraform tfsec conftest   # si besoin
./scripts/demo.sh local
```

L'interface est sur http://localhost:5183. Le module `service-record` fait la chaîne Terraform complète. Le module `web-app` va jusqu'au commit dans un dépôt Git local.

Avec un cluster k3d et ArgoCD. Il faut en plus `docker`, `k3d`, `kubectl` et `argocd`.

```bash
./scripts/demo.sh up      # cluster, ArgoCD, dépôt GitOps, portail
./scripts/demo.sh down    # supprime tout
```

Le script ne touche pas à votre `~/.kube/config`. L'accès au cluster de démo est rangé dans `.kube/demo.yaml`, ignoré par git.

Le scénario complet, avec les phrases à dire et les sorties réelles, est dans [DEMO.md](DEMO.md).

Par conteneur :

```bash
docker build -t infra-portal-ai .
docker run --rm -p 18082:8080 --read-only --tmpfs /tmp -v portal-data:/data infra-portal-ai
```

L'image embarque `terraform`, `tfsec`, `conftest`, `git` et `argocd` à version épinglée, ainsi qu'un miroir local des fournisseurs Terraform du catalogue. Elle ne télécharge rien à l'exécution et tourne sous un utilisateur non root, racine en lecture seule. La preuve se rejoue en une commande :

```bash
./scripts/smoke-offline.sh infra-portal-ai   # plan + apply avec --network none, sans capacité
```

Pour un cluster k3s partagé, partez de `deploy/overlays/production-example` et lisez [docs/PRODUCTION.md](docs/PRODUCTION.md).

## Ajouter un module au catalogue

Un module est un dossier sous `catalog/`. Le portail le charge au démarrage et refuse de démarrer s'il est mal formé.

1. Créez `catalog/<nom>/module.yaml` : nom, titre, version, `kind` (`terraform` ou `manifests`), `identity` (les paramètres qui nomment l'objet) et la liste des paramètres.
2. Bornez chaque paramètre. Une chaîne doit avoir un `pattern` ou un `enum`. Un entier doit avoir `min` et `max`. Le chargeur refuse une chaîne libre.
3. Pour un module Terraform, écrivez `terraform/*.tf`. Les variables doivent être exactement les paramètres. Chaque ressource doit porter `lifecycle { prevent_destroy = true }`. Le module ne configure aucun fournisseur. Ajoutez le fichier `.terraform.lock.hcl` (`terraform providers lock`) : le portail lance `init` avec `-lockfile=readonly`, et la construction de l'image met dans son miroir exactement les fournisseurs de ce fichier.
4. Pour un module de manifestes, écrivez `templates/*.yaml.tmpl` et déclarez `allowed_kinds`. Chaque valeur passe par `{{ quote .param }}`.
5. Ajoutez les nouveaux types de ressources à `allowed_types` dans `policies/terraform/plan.rego`, avec un test dans `plan_test.rego`.
6. Lancez `go test ./internal/catalog/` : le test `TestSampleParamsAreValidForEveryModule` et les tests de chargement valident le nouveau module.

Le formulaire de l'interface et la consigne donnée au modèle sont générés depuis `module.yaml`. Il n'y a rien d'autre à écrire.

## Réglages

Tous les réglages sont des variables d'environnement.

| Variable | Défaut | Rôle |
|---|---|---|
| `LISTEN_ADDR` | `:8080` | Adresse d'écoute de l'API |
| `DATA_DIR` | `data` | Demandes, états Terraform, journal d'audit, clone GitOps |
| `CATALOG_DIR` | `catalog` | Dossier du catalogue |
| `POLICY_DIR` | `policies` | Dossier des politiques Rego |
| `UI_DIR` | vide | Dossier de l'interface construite, servie par l'API |
| `TRUSTED_USER_HEADER` | `X-Forwarded-User` | En-tête de confiance où le proxy d'authentification pose l'identité (par exemple `X-Auth-Request-Email`) |
| `REQUIRE_USER` | `false` | `true` : sans identité valide dans l'en-tête, l'API répond 401 |
| `DEFAULT_USER` | `anonyme` | Nom retenu quand l'en-tête d'identité est absent et que `REQUIRE_USER` vaut `false` |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` ou `error`. Les sondes ne sont journalisées qu'en `debug` |
| `LLM_MODE` | `mock` | `mock` : faux modèle par mots-clés. `live` : API compatible OpenAI |
| `LLM_BASE_URL` | `http://localhost:11434/v1` | Adresse de l'API du modèle |
| `LLM_MODEL` | `qwen2.5-coder:7b` | Nom du modèle |
| `LLM_API_KEY` | vide | Clé de l'API, si elle en demande une |
| `TF_KUBECONFIG` | vide | Fichier d'accès au cluster pour les modules Terraform qui en ont besoin. Vide : ces modules sont annoncés indisponibles |
| `TF_CLI_CONFIG_FILE` | vide (`/app/terraform/offline.tfrc` dans l'image) | Configuration CLI de Terraform. Celle de l'image n'autorise que le miroir local. Vide : mode en ligne, Terraform télécharge depuis le registre |
| `TF_PLUGIN_CACHE_DIR` | `<DATA_DIR>/plugin-cache` | Cache des fournisseurs, partagé par toutes les demandes |
| `GITOPS_REPO_URL` | vide | Dépôt GitOps. Vide : la voie GitOps est désactivée, ses modules sont annoncés indisponibles |
| `GITOPS_BRANCH` | `main` | Branche du dépôt GitOps |
| `GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL` | `infra-portal` | Auteur des commits du portail |
| `ARGOCD_SERVER` | vide | Serveur ArgoCD. Vide : le portail s'arrête au commit |
| `ARGOCD_APP` | `portal-apps` | Application ArgoCD à synchroniser |
| `ARGOCD_AUTH_TOKEN` | vide | Jeton du compte ArgoCD du portail |
| `ARGOCD_PLAINTEXT` | `false` | `true` si ArgoCD écoute sans TLS (démo locale) |
| `ARGOCD_TIMEOUT_SECONDS` | `180` | Attente maximale d'une synchronisation |
| `DRY_RUN` | `false` | `true` : planifie et analyse, ne livre rien |
| `ALLOW_DESTROY` | `false` | Dérogation : un plan Terraform qui détruit devient approuvable |
| `CONFIRMATION_TTL_SECONDS` | `900` | Durée de vie d'un jeton de confirmation |
| `COMMAND_TIMEOUT_SECONDS` | `300` | Délai d'une commande externe. À l'échéance, le processus et ses enfants sont tués. Doit dépasser `ARGOCD_TIMEOUT_SECONDS` |
| `MAX_QUEUE` | `4` | Demandes qui peuvent attendre derrière la chaîne en cours. Au-delà : 429 |
| `MAX_BODY_BYTES` | `65536` | Taille maximale du corps d'une requête. Au-delà : 413 |
| `RATE_LIMIT_PER_MINUTE` | `60` | Écritures par utilisateur et par minute. Au-delà : 429. `0` : sans plafond |
| `MAX_REQUESTS` | `500` | Demandes gardées dans l'historique. Les plus anciennes sont supprimées, sauf celles dont le retour arrière a besoin |
| `WORKDIR_TTL_HOURS` | `24` | Âge au-delà duquel un dossier de travail est supprimé. Doit dépasser `CONFIRMATION_TTL_SECONDS` |
| `AUDIT_MAX_BYTES` | `10485760` | Taille à laquelle le fichier du journal d'audit tourne (un seul fichier précédent est gardé) |
| `SHUTDOWN_GRACE_SECONDS` | `25` | Temps laissé à la chaîne en cours après SIGTERM, avant annulation |
| `GOMEMLIMIT` | non réglé (`96MiB` dans les manifestes) | Plafond souple du tas Go du portail, lu par le runtime Go. Il ne borne pas les outils lancés : voir [docs/PRODUCTION.md](docs/PRODUCTION.md#gomemlimit) |

Un réglage incohérent arrête le démarrage, avec le nom de la variable en cause.

## Tests

```bash
go test -race ./...                                      # 123 tests, exécuteur simulé (2 demandent kustomize)
opa test policies/                                       # 28 tests des politiques
go test -tags integration -count=1 ./tests/integration/  # 11 tests, vrais terraform, tfsec, conftest, git
cd web && npm run lint && npm test && npm run build      # 22 tests de l'interface
./scripts/demo.sh up && go test -tags e2e -count=1 -v ./tests/e2e/   # 7 tests sur k3d + ArgoCD
docker build -t infra-portal-ai . && ./scripts/smoke-offline.sh infra-portal-ai   # image sans réseau
```

Les tests des manifestes construisent `deploy/` avec `kustomize` (`./scripts/install-tools.sh DOSSIER kustomize`). Sans lui, ils sont sautés sur un poste ; la CI les exige.

Les tests de bout en bout vérifient la chaîne entière. Une demande `web-app` est planifiée, approuvée, commitée, synchronisée, et le Deployment existe dans le cluster. Le retour arrière le supprime. Une demande `team-namespace` est appliquée par Terraform contre le même cluster, modifiée, puis ramenée à sa version précédente.

Un test facultatif, marqué `live`, interroge un vrai modèle :

```bash
LLM_BASE_URL=http://localhost:11434/v1 LLM_MODEL=qwen3:14b \
  go test -tags live -count=1 -v -run TestLiveModel ./tests/integration/
```

La CI (`.github/workflows/ci.yml`) lance les mêmes commandes, dans quatre tâches : backend, interface, bout en bout sur k3d, image. Elle y ajoute `govulncheck`, `npm audit --omit=dev`, l'analyse de l'image par Trivy et un SBOM en artefact. Un tag `v*` déclenche `.github/workflows/release.yml`, qui publie l'image sur GHCR avec une attestation de provenance. La politique de sécurité est dans [SECURITY.md](SECURITY.md), l'historique des versions dans [CHANGELOG.md](CHANGELOG.md).

## Limites et prochaines étapes

Ce dépôt est un début d'industrialisation, pas un produit fini. Il peut tourner en un exemplaire dans un cluster partagé sans le saturer. Voici ce qu'il ne fait pas.

| Limite | Conséquence | Prochaine étape |
|---|---|---|
| Un seul exemplaire | L'historique, les états Terraform et la file d'attente vivent dans un pod et un volume. Deux réplicas se marcheraient dessus. Une mise à jour interrompt le service quelques secondes | Stockage partagé (base de données), verrou par objet, puis plusieurs réplicas |
| Jetons de confirmation en mémoire | Un redémarrage annule les demandes en attente : il faut les replanifier | Jetons gardés hachés dans le stockage partagé, avec expiration |
| Pas de rôles | Le portail reçoit l'identité du proxy, mais ne distingue pas un demandeur d'un approbateur. Une personne peut approuver sa propre demande | Rôles lus dans les groupes du proxy, et règle « quatre yeux » |
| Confiance dans un en-tête | L'identité vaut ce que valent le proxy et la NetworkPolicy qui isole le pod. Sans eux, n'importe qui peut écrire l'en-tête | Vérifier un jeton signé (JWT) transmis par le proxy |
| Une chaîne à la fois | Un `terraform plan` lent fait attendre les autres demandes, quatre au plus ; les suivantes reçoivent 429 | File de travaux persistante et exécuteurs séparés |
| Pas de délai global par chaîne | Chaque commande est bornée (300 s), pas leur somme. Une chaîne de huit commandes lentes peut occuper la place plus longtemps | Délai par chaîne, en plus du délai par commande |
| État Terraform dans un volume local | La sauvegarde de `/data` est à la charge de l'exploitant (voir [docs/PRODUCTION.md](docs/PRODUCTION.md)) | Backend distant avec verrou |
| Outils tiers embarqués en retard de correctifs | L'image porte `terraform`, `tfsec`, `conftest`, `argocd` et deux fournisseurs, à version épinglée. Le 11/12/2026, Trivy y compte 167 failles hautes ou critiques corrigeables en amont. La CI les rapporte sans échouer ; elle n'échoue que sur le système de l'image et sur le portail. Dependabot ne suit pas ces versions | Monter les versions épinglées à chaque version du portail ; remplacer `tfsec`, que ses auteurs ne font plus évoluer |
| `tfsec` ne connaît pas les ressources `kubernetes_*_v1` | Sur le module `team-namespace`, `tfsec` ne trouve rien, par construction. Ce sont les politiques OPA qui couvrent ces ressources | Remplacer `tfsec` par un analyseur qui lit le plan JSON |
| La voie Terraform vers un cluster demande un fichier d'accès | Elle sert à la démonstration. En production, la voie GitOps est la seule qui respecte le moindre privilège | Lancer Terraform dans un exécuteur séparé, avec une identité à durée courte |
| L'exemple de production ferme toutes les sorties | Seul le module hermétique y est utilisable. La voie GitOps demande d'ouvrir une sortie vers le dépôt Git et ArgoCD, à écrire soi-même | Exemple GitOps complet, avec ses règles de sortie |
| Pas de suppression par l'outil | Le portail ne détruit pas un objet Terraform. Le retour arrière d'une première version est refusé | Demande de suppression dédiée, avec dérogation nominative |
| Retour arrière de la dernière livraison seulement | Pour revenir deux versions en arrière, il faut deux retours. La purge garde les deux dernières livraisons de chaque objet | Choix d'une version cible dans l'historique |
| Image de 806 Mo, `amd64` seulement | Les outils d'analyse et les fournisseurs pèsent lourd | Image multi-architecture, outils allégés |
| Consommation mesurée sur un seul module | Le pic mémoire (66 Mio) est mesuré sur `service-record`. Celui de `team-namespace`, dont le fournisseur est plus gros, ne l'est pas en conteneur | Mesure par module, publiée avec chaque version |
| Manifestes non validés contre le schéma Kubernetes | Une erreur de gabarit n'apparaît qu'à la synchronisation | Ajouter `kubeconform` au pipeline |
| Faux modèle par mots-clés | Le mode `mock` ne comprend que des phrases proches des exemples | Sans objet : il sert aux tests et à la démo |
| Vrai modèle peu éprouvé | Le mode `live` a été essayé une fois, sur un modèle local servi par Ollama (`qwen3:14b`, trois phrases). Il ne tourne pas en CI. Dans l'exemple de production, aucune sortie vers un modèle n'est ouverte | Jeu d'évaluation de phrases, mesuré à chaque changement de consigne |
| Déploiement en pod éprouvé à la main seulement | L'exemple de production a été appliqué une fois sur k3d le 11/12/2026 (pod prêt, plan et apply, quota, réseau fermé, redémarrage). Ce parcours n'est pas dans la CI ; l'ingress et oauth2-proxy n'y étaient pas | Test de bout en bout avec le portail en pod, derrière un vrai proxy |
| Workflows récents jamais lancés sur GitHub | `release.yml` et les nouvelles étapes de la CI (Trivy, SBOM, `govulncheck`, essai sans réseau) passent sur un poste. Ils n'ont pas encore tourné sur GitHub | Premier passage au prochain push, premier tag pour la release |
| Démo sans TLS | ArgoCD écoute en clair et le dépôt GitOps est servi par un petit serveur de démo (`cmd/gitserve`), en lecture seule | Sans objet hors démo : utiliser une forge Git et le TLS d'ArgoCD |

## Licence

MIT. Voir [LICENSE](LICENSE).
