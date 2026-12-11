# Plan — Projet 3 : `infra-portal-ai`, portail d'infrastructure assisté par IA

## Contexte

Faire écrire du Terraform ou du YAML par un modèle de langage, puis l'appliquer, revient à exécuter du code que personne n'a relu. Un catalogue de modules sans assistance, lui, demande à chaque équipe de connaître les modules et leurs variables.

Ce projet sépare les deux rôles. L'IA choisit un module validé et remplit ses paramètres. Du code déterministe fait tout le reste.

Résultat attendu : un dépôt public, testé, avec une démo de 3 à 5 minutes, où chaque garde-fou annoncé est prouvé par un test nommé.

## Versant fonctionnel : ce que le portail fait

Parcours d'une demande, vu par l'équipe :

1. Elle choisit un module dans le catalogue et remplit un formulaire. Ou elle écrit une phrase, et l'IA propose le module et les valeurs.
2. Le portail valide les valeurs, assemble le code, lance le plan et les analyses de sécurité.
3. Un écran de revue montre le diff, le code assemblé et les constats. Un constat bloquant interdit l'approbation.
4. Un humain approuve. Le portail livre : commit Git puis synchronisation ArgoCD, ou `terraform apply` du plan enregistré.
5. La demande reste dans l'historique. La dernière livraison d'un objet peut être annulée, par une nouvelle demande confirmée.

| Module du catalogue | Type | Contenu | Rôle dans la démo |
|---|---|---|---|
| `team-namespace` | Terraform | Namespace, quota, limites par défaut, NetworkPolicy | Terraform contre un vrai cluster |
| `service-record` | Terraform | Fiche de service, sans API externe | Chaîne Terraform complète sans cluster |
| `web-app` | Manifestes | Deployment durci, Service | Voie GitOps |

Ce que le portail ne fait jamais : exécuter du code venu de l'IA ou de l'utilisateur, lancer un shell, détruire une ressource Terraform, parler à l'API Kubernetes sur la voie GitOps.

## Versant architectural

```text
   Interface web (React + TypeScript, Vite)
        |  JSON
        v
   +---------------------------+        texte libre        +------------------------+
   |  API Go (net/http)        | ------------------------> |  LLM                   |
   |  /api  /healthz  /metrics | <------------------------ |  API compatible OpenAI |
   +-------------+-------------+   {module, params} seul   |  ou faux modèle        |
                 |                                         +------------------------+
                 v
   +---------------------------+
   |  Service du portail       |----> Historique (un fichier JSON par demande)
   |  (orchestration)          |----> Journal d'audit (une ligne JSON par action)
   +-------------+-------------+
                 |
     1. Catalogue : validation par schéma (liste blanche de modules et de paramètres)
     2. Assemblage : hclwrite (Terraform) ou gabarits à valeurs citées (manifestes)
     3. Plan : terraform fmt / init / validate / plan, ou diff avec le dépôt Git
     4. Analyse : tfsec + conftest (politiques OPA)
     5. Jeton de confirmation lié à l'empreinte du plan
                 |
                 |   approbation humaine
                 v
        +--------+---------+
        |                  |
   Terraform           Manifestes
   apply du plan       git commit + push
   enregistré          puis argocd app sync
        |                  |
        |                  v
        |             ArgoCD (projet fermé, compte limité à « sync »)
        |                  |
        v                  v
   +---------------------------+
   |        Cluster k3s        |
   +---------------------------+

   Toutes les commandes externes passent par un exécuteur unique :
   liste blanche (binaire + forme des arguments), jamais de shell,
   environnement minimal, une ligne d'audit par commande.
```

### Choix structurants

| Sujet | Choix | Raison |
|---|---|---|
| Langue | Identifiants en anglais ; README, DEMO, libellés de l'interface et messages en français | Usage courant pour un dépôt public francophone |
| Backend | Go, bibliothèque standard `net/http`, JSON | Peu de dépendances, binaire unique |
| Catalogue | Un dossier par module, décrit par `module.yaml`. Le chargeur refuse une chaîne sans format, un entier sans bornes, une ressource sans `prevent_destroy`, un fournisseur configuré dans le module | Un module mal borné n'entre pas au catalogue |
| Rôle de l'IA | Elle rend `{module, params}`. La réponse est lue strictement : tout autre champ la fait refuser. Puis elle passe par la même validation que le formulaire | L'IA n'a aucun chemin qui évite le schéma |
| Assemblage | `hclwrite` pour Terraform : les valeurs sont des littéraux typés. Gabarits avec valeurs citées pour les manifestes, puis contrôle des `kind` rendus | Aucune concaténation de texte, donc aucune injection de code |
| Exécution | Interface `Runner` : exécuteur réel (binaire + arguments, sans shell) derrière une liste blanche, et exécuteur simulé | Un seul point à tester, un seul point à auditer |
| Confirmation | Jeton aléatoire de 256 bits, gardé haché côté serveur, usage unique, durée de vie réglable, lié à la demande et à l'empreinte SHA-256 du plan | Le jeton ne peut servir qu'à ce qui a été montré |
| Empreinte | Terraform : contenu du dossier de travail, plan compris. GitOps : fichiers rendus et commit de base. Retour GitOps : commit visé et tête du dépôt | Tout changement entre le plan et l'approbation annule le jeton |
| Analyse | `tfsec` : CRITICAL et HIGH sont bloquants. `conftest` : `deny` bloque, `warn` avertit. Un analyseur en panne fait échouer la demande | Échec fermé |
| Destruction | Trois barrières : `prevent_destroy` dans chaque ressource, règle OPA `no-destroy`, absence de `destroy` dans la liste blanche. Dérogation `ALLOW_DESTROY` pour la règle OPA seulement | Une barrière qui tombe n'ouvre pas la porte |
| Voie GitOps | Clone local, commit, `push` vers une seule branche, puis `argocd app sync` et `app wait`. Le jeton ArgoCD passe par l'environnement | Le portail n'a aucun droit sur le cluster |
| Droits ArgoCD | Projet `portal` : un dépôt, des namespaces `team-*`, aucun objet de cluster. Compte `portal` : `get` et `sync` sur ce projet, rien par défaut | Moindre privilège, vérifié en statique et sur le cluster |
| État Terraform | Backend local, un fichier d'état par objet (`stacks/<module>/<identité>/`) | Pas de compte cloud, pas de service de plus |
| Stockage | Interface `Store` ; mise en œuvre par fichiers JSON | Simple, remplaçable |
| Retour arrière | GitOps : `git revert` puis synchronisation. Terraform : nouveau plan avec les paramètres précédents. Toujours une demande confirmée | Même chaîne de contrôle que l'aller |
| Interface | React + TypeScript, formulaire généré depuis le schéma, bouton d'approbation désactivé si un constat est bloquant | Le catalogue est la seule source de vérité |
| Démo | `scripts/demo.sh` : mode sans cluster, et mode k3d avec ArgoCD installé depuis un manifeste épinglé | Démarrage en une commande |

### Arborescence

```text
infra-portal-ai/
  catalog/
    team-namespace/   module.yaml, terraform/
    service-record/   module.yaml, terraform/
    web-app/          module.yaml, templates/
  policies/
    terraform/        plan.rego, plan_test.rego
    kubernetes/       workload.rego, workload_test.rego
  cmd/
    portal/           le serveur
    gitserve/         serveur Git en lecture seule, pour la démo
  internal/
    catalog/          chargement et validation par schéma
    runner/           exécuteur, liste blanche, exécuteur simulé
    assemble/         code Terraform et manifestes, empreintes
    pipeline/         terraform, tfsec, conftest
    gitops/           dépôt Git et ArgoCD
    confirm/          jetons de confirmation
    audit/            journal JSON
    store/            historique
    llm/              client compatible OpenAI, faux modèle
    portal/           orchestration
    api/              routes HTTP
    config/  model/
  web/                interface React
  deploy/
    argocd/           ArgoCD épinglé, projet, application, compte et droits
    portal/           portail dans k3s : ServiceAccount sans droit, NetworkPolicy
  tests/
    integration/      vrais terraform, tfsec, conftest, git
    e2e/              k3d + ArgoCD
  scripts/            demo.sh, install-tools.sh
  docs/ROLLBACK.md  docs/plans/
  .github/workflows/ci.yml   Dockerfile   README.md   DEMO.md   LICENSE (MIT)
```

Le dépôt ne dépend d'aucun autre dépôt.

## Découpage en lots

Un lot = un ou quelques commits lisibles, tests verts avant de passer au suivant.

| Lot | Contenu | Preuve |
|---|---|---|
| 0. Squelette | Module Go, licence, `.gitignore`, lint | `go vet` et `golangci-lint` passent |
| 1. Catalogue | Trois modules, schéma, chargeur strict | Tests : paramètre non déclaré, hors bornes, injection, ressource sans `prevent_destroy` : tous refusés |
| 2. Exécution | `Runner`, liste blanche, exécuteur simulé | Tests : aucun shell permis, 38 commandes dangereuses refusées |
| 3. Assemblage | `hclwrite`, gabarits, empreintes | Tests : une valeur hostile reste un littéral dans le HCL et dans le YAML |
| 4. Garde-fous | Jetons de confirmation, journal d'audit | Tests : jeton rejoué, expiré, d'une autre demande, d'un autre plan : tous refusés |
| 5. Analyse | Terraform, `tfsec`, `conftest`, politiques Rego | `opa test` : 28 tests |
| 6. GitOps | Dépôt Git, ArgoCD | Tests avec un vrai `git` local |
| 7. IA | Client, lecture stricte, faux modèle | Tests : réponse avec un champ de trop refusée |
| 8. Portail et API | Orchestration, routes, historique, retour arrière | 32 tests du service, dont un par garde-fou |
| 9. Déploiement | Manifestes ArgoCD et portail | Tests statiques des droits |
| 10. Intégration | Vrais outils, sans cluster | 8 tests marqués `integration` |
| 11. Interface | React, formulaire généré, revue, historique | 20 tests Vitest, lint, build |
| 12. Démo et bout en bout | `demo.sh`, tests e2e sur k3d | 7 tests marqués `e2e` |
| 13. Image et CI | Dockerfile, workflow | Image construite et lancée ; commandes de la CI jouées sur le poste |
| 14. Vitrine | README, DEMO, ROLLBACK, ce plan | DEMO.md déroulé de bout en bout sur un cluster neuf |

## Outils nécessaires

Go, Node.js, `git`, `terraform`, `tfsec`, `conftest`, `opa`, `golangci-lint`. Pour le bout en bout : `docker`, `k3d`, `kubectl`, `argocd`. Les versions sont épinglées dans `scripts/install-tools.sh`, avec l'empreinte SHA-256 de chaque téléchargement.

## Vérification de bout en bout

1. `gofmt -l .`, `go vet ./...`, `golangci-lint run ./...` : rien à signaler.
2. `go test -race ./...` : tests unitaires verts.
3. `opa test policies/` : politiques vertes.
4. `go test -tags integration ./tests/integration/` : vrais outils, sans cluster.
5. Dans `web/` : `npm run lint`, `npm test`, `npm run build`.
6. `./scripts/demo.sh up`, puis `go test -tags e2e ./tests/e2e/` contre ce cluster.
7. Déroulé de DEMO.md, à l'écran et en ligne de commande.

## Écarts constatés à la réalisation

- `tfsec` ne reconnaît pas les ressources `kubernetes_*_v1` du fournisseur Kubernetes. Sur `team-namespace`, il passe sans rien analyser d'utile. Les politiques OPA couvrent ces ressources. Le test d'intégration prouve `tfsec` sur une ressource sans suffixe `_v1`.
- La démo demande deux ports de plus que prévu : 18083 pour le serveur Git lu par ArgoCD, 18084 pour l'API d'ArgoCD.
- Un petit binaire `cmd/gitserve` a été ajouté. ArgoCD, dans le cluster, doit lire le dépôt GitOps qui vit sur le poste. Ce serveur le sert en lecture seule. Il ne sert qu'à la démo.
- ArgoCD est piloté par sa ligne de commande (`argocd app sync`, `app wait`), pas par son API HTTP. Cela garde un seul mécanisme d'exécution, la liste blanche de commandes.
- La dérogation de destruction (`ALLOW_DESTROY`) est un réglage global, pas une dérogation par demande. Elle ne lève pas `prevent_destroy`.
- Le portail refuse le retour arrière d'une première version Terraform, au lieu de proposer une destruction. Le retrait est une procédure manuelle, décrite dans `docs/ROLLBACK.md`.
- Le retour arrière ne porte que sur la dernière livraison d'un objet.
- Le portail n'a pas été lancé en pod dans le cluster. Les manifestes de `deploy/portal` sont prouvés par des tests statiques. La démo lance le portail sur le poste.
- Le pipeline est synchrone : la demande HTTP attend la fin du plan. Une file de travaux était hors du périmètre.
- Un test facultatif contre un vrai modèle a été ajouté (marqué `live`). Il a passé une fois sur un modèle local. Il ne tourne pas en CI.
- La CI n'a pas tourné sur GitHub : le dépôt n'est pas publié. Ses commandes ont été jouées une à une sur le poste.
