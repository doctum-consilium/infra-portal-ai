# Politique de sécurité

## Signaler une faille

N'ouvrez pas de ticket public pour une faille. Utilisez le signalement privé de GitHub : onglet **Security** du dépôt, puis **Report a vulnerability**.

Dites ce que vous avez observé, la version ou le commit concerné, et comment le reproduire. Le dépôt est maintenu au mieux : aucun délai de réponse n.est garanti. Une faille confirmée est corrigée sur la branche `main`, puis dans une version publiée ; le correctif est annoncé dans le [CHANGELOG](CHANGELOG.md).

## Versions suivies

Seule la dernière version publiée reçoit des correctifs. Avant la première publication, c'est la branche `main`.

## Modèle de confiance

Ce que le portail suppose, et qu'il faut tenir pour que ses garde-fous valent quelque chose.

| Hypothèse | Pourquoi elle compte |
|---|---|
| Un proxy d'authentification est placé devant, et lui seul peut joindre le portail | L'identité est lue dans un en-tête (`TRUSTED_USER_HEADER`). Qui peut écrire cet en-tête peut se dire n'importe qui |
| Le catalogue et les politiques sont relus comme du code | Un module du catalogue est exécuté tel quel. La liste blanche ne protège pas d'un module malveillant ajouté au dépôt |
| Le dossier de données n'est accessible qu'au portail | Il contient les états Terraform et le journal d'audit |
| Les personnes authentifiées sont de confiance pour approuver | Le portail ne sépare pas encore les rôles demandeur et approbateur |

Les garde-fous eux-mêmes, et le test qui prouve chacun, sont dans le [README](README.md#les-garde-fous-et-le-test-qui-prouve-chacun). Le déploiement durci est décrit dans [docs/PRODUCTION.md](docs/PRODUCTION.md).

## Ce que la CI vérifie

| Contrôle | Outil | Échec si |
|---|---|---|
| Failles des dépendances Go réellement appelées | `govulncheck` | Une faille connue touche du code atteint |
| Failles des dépendances livrées de l'interface | `npm audit --omit=dev` | Une faille connue, quelle que soit sa gravité |
| Analyse statique du code Go | `golangci-lint` avec `gosec` | Un constat |
| Failles de l'image : paquets du système et binaire du portail | Trivy | Une faille HIGH ou CRITICAL pour laquelle un correctif existe |
| Inventaire de l'image | Trivy, format CycloneDX | Jamais : le SBOM est joint en artefact |
| Image sans réseau ni privilège | `scripts/smoke-offline.sh` | Plan ou apply en échec avec `--network none`, une capacité restante, un dossier inscriptible hors `/data` et `/tmp` |

À la publication (`release.yml`), l'image poussée sur GHCR reçoit une attestation de provenance, signée par l'identité du workflow. Elle se vérifie avec `gh attestation verify`.

## Outils tiers embarqués

L'image embarque des binaires publiés par d'autres projets : `terraform`, `tfsec`, `conftest`, `argocd`, et les fournisseurs Terraform `random` et `kubernetes`. Leurs versions sont épinglées, avec leur empreinte, dans `scripts/install-tools.sh` et dans les fichiers `.terraform.lock.hcl` du catalogue.

Trivy trouve dans ces binaires des failles que ce dépôt ne peut pas corriger lui-même : le correctif est une version plus récente de l'outil. Le contrôle bloquant de la CI les laisse donc de côté, et un rapport complet est joint à chaque exécution (`outils-embarques.txt`).

État au 11/12/2026 : 167 failles HIGH ou CRITICAL corrigeables en amont, dont 4 CRITICAL.

| Binaire | Version | Failles HIGH ou CRITICAL |
|---|---|---|
| `argocd` | 3.4.4 | 59, dont 1 CRITICAL |
| `tfsec` | 1.28.14 | 61, dont 2 CRITICAL |
| fournisseur `kubernetes` | 3.6.0 | 25, dont 1 CRITICAL |
| `terraform` | 1.16.4 | 8 |
| `conftest` | 0.71.1 | 8 |
| fournisseur `random` | 3.9.1 | 6 |

Ce qui limite leur portée : ces outils ne sont jamais exposés au réseau par le portail, ils sont lancés sans shell avec des arguments de liste blanche, sur des fichiers que le portail a lui-même assemblés, dans un conteneur sans privilège ; dans l'exemple de production, le pod n'a aucune sortie réseau. Cela réduit le risque, cela ne le supprime pas.

Ce qu'il reste à faire : monter ces versions à chaque version du portail, rejouer les tests d'intégration et de bout en bout, et mettre à jour ce tableau. Dependabot ne suit pas ces fichiers.

## Ce que le portail ne journalise jamais

Les jetons de confirmation et le jeton ArgoCD ne figurent ni dans les journaux, ni dans le journal d'audit, ni dans l'historique. Deux tests le vérifient : `TestGuardrailAuditRecordsEveryActionAndNoToken` et `TestGuardrailAccessLogIsOneJSONLinePerRequestAndNeverAToken`.
