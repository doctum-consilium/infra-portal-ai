# Retour arrière

Deux voies : par le portail, ou à la main. La voie manuelle marche même si le portail est arrêté.

## Le principe

Un retour arrière est une demande comme une autre. Il passe par le même plan, la même analyse, le même jeton de confirmation et le même journal d'audit. Le portail ne garde aucun raccourci.

| Type de module | Ce que fait le retour arrière | Ce qu'il ne fait pas |
|---|---|---|
| Manifestes (voie GitOps) | Un `git revert` du commit de la demande, poussé, puis une synchronisation ArgoCD avec élagage (`--prune`) | Il ne réécrit jamais l'historique Git |
| Terraform | Un nouveau plan avec les paramètres de la version précédente, puis son `apply` | Il ne détruit jamais une ressource |

## Par le portail

1. Ouvrir l'onglet « Historique », puis la demande livrée.
2. Cliquer « Préparer le retour arrière ». Le portail crée une nouvelle demande et montre son diff.
3. Lire le diff. Si le retour supprime des objets, cocher la case de confirmation.
4. Cliquer « Approuver et livrer ».

Par l'API :

```bash
REP=$(curl -s -X POST $API/api/requests/$ID/rollback -H 'X-Forwarded-User: lea')
RB=$(jq -r .request.id <<<"$REP"); JETON=$(jq -r .token <<<"$REP")
jq -r .request.diff <<<"$REP"          # lire avant d'approuver
curl -s $API/api/requests/$RB/approve -H 'Content-Type: application/json' \
  -H 'X-Forwarded-User: marc' -d "{\"token\":\"$JETON\"}"
```

Le jeton d'un retour GitOps est lié au commit à annuler et à la tête du dépôt. Si un autre commit arrive entre-temps, le jeton est refusé : il faut préparer le retour à nouveau.

## Ce que le portail refuse, et pourquoi

| Cas | Réponse du portail | Raison |
|---|---|---|
| La demande n'a pas été livrée | « seule une demande livrée peut être annulée » | Il n'y a rien à annuler |
| La demande a déjà été annulée | « cette demande a déjà été annulée par … » | Un retour ne se joue pas deux fois |
| Une livraison plus récente existe sur le même objet | « seule la dernière livraison d'un objet peut être annulée : annulez d'abord les suivantes » | Annuler une version ancienne écraserait les suivantes sans le dire |
| Première version d'un objet Terraform | « pas de version précédente : le portail ne détruit jamais une ressource Terraform » | Revenir en arrière voudrait dire détruire. Voir plus bas |
| Les anciens paramètres ne respectent plus le schéma | « les paramètres de la version précédente ne respectent plus le schéma » | Le catalogue a changé. L'ancienne version n'est plus permise |

Pour revenir deux versions en arrière, il faut deux retours successifs : le retour est lui-même la dernière livraison, et il s'annule comme une autre.

## À la main

### Voie GitOps

Le dépôt Git fait foi. Un commit inverse suffit, ArgoCD fait le reste.

```bash
git clone <dépôt GitOps> && cd <dépôt>
git log --oneline -- apps/web-app/<équipe>/<nom>/     # trouver le commit du portail
git revert --no-edit <commit>
git push origin HEAD:main
argocd app sync portal-apps --prune                  # ou attendre la synchronisation automatique, si elle est activée
```

Dans la démo, l'application ArgoCD n'a pas de synchronisation automatique. Sans la commande `argocd app sync`, le cluster garde l'ancien état.

### Voie Terraform

L'état de chaque objet est un fichier local : `DATA_DIR/stacks/<module>/<identité>/terraform.tfstate`. Le dossier de travail de chaque demande est gardé dans `DATA_DIR/requests/<id>/`, avec son `main.tf`.

Pour réappliquer une version précédente :

```bash
cd $DATA_DIR/requests/<id de la version précédente>
terraform init -input=false -lockfile=readonly
terraform plan -out=tfplan          # lire le plan
terraform apply tfplan
```

Ce sont les commandes que le portail lance lui-même. Pour un module qui parle au cluster, posez d'abord la variable `KUBE_CONFIG_PATH` vers le fichier d'accès.

### Retirer un objet Terraform

Le portail ne le fait pas. Chaque ressource du catalogue porte `prevent_destroy` : `terraform destroy` échoue, et c'est voulu. Le retrait est un geste d'administrateur, hors du portail.

1. Supprimer l'objet avec l'outil de la plateforme. Pour un namespace d'équipe : `kubectl delete namespace team-<équipe>`.
2. Archiver le dossier d'état `DATA_DIR/stacks/<module>/<identité>/` hors de `stacks/`. Sans cela, la prochaine demande sur le même objet planifierait une recréation à partir d'un état périmé.
3. Noter le retrait dans le suivi de l'équipe : le journal d'audit du portail ne voit pas ce geste.

Les deux procédures manuelles de la voie Terraform sont décrites, pas répétées : elles n'ont pas été jouées à la main pendant la validation du dépôt.

## La dérogation `ALLOW_DESTROY`

Par défaut, un plan Terraform qui détruit une ressource est bloqué par la règle `no-destroy` (`policies/terraform/plan.rego`). Personne ne peut l'approuver.

Avec `ALLOW_DESTROY=true`, le constat devient un avertissement. Le plan redevient approuvable, toujours avec un jeton, et l'interface demande une confirmation de plus. Le réglage est global au portail : il se pose le temps d'une opération, puis se retire.

La dérogation ne lève pas `prevent_destroy`. Avec le catalogue fourni, Terraform refuse donc toujours de détruire, même avec la dérogation. Elle sert aux modules futurs dont un changement de paramètre force un remplacement.

## Mode dry-run

Avec `DRY_RUN=true`, le portail planifie et analyse, mais ne délivre aucun jeton. L'approbation répond :

```console
409 {"error":"mode dry-run : le portail planifie et analyse, il ne livre rien"}
```

Ce mode sert à essayer un nouveau module ou une nouvelle politique sans risque.

## Ce qui a été vérifié

| Vérification | Où |
|---|---|
| Retour GitOps : commit inverse, synchronisation, objets supprimés du cluster | `TestGitOpsRouteDeploysThenRollsBackAWebApp` (k3d + ArgoCD) |
| Retour Terraform : quota ramené à sa valeur précédente dans le cluster | `TestTerraformRouteCreatesUpdatesAndRollsBackATeamNamespace` (k3d) |
| Retour Terraform sans cluster, avec le vrai `terraform` | `TestRealTerraformPlanApplyUpdateAndRollback` |
| `prevent_destroy` arrête un plan qui détruit | `TestRealPreventDestroyStopsADestroyPlan` |
| Refus du retour d'une première version | `TestGuardrailRollbackOfFirstTerraformVersionIsRefused` |
| Jeton refusé si le dépôt a bougé | `TestGuardrailGitOpsTokenIsVoidWhenTheRepositoryMoved` |
| Mode dry-run | `TestGuardrailDryRunNeverAppliesNorCommits`, et un essai manuel sur la démo sans cluster |
