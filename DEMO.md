# Démo en 4 minutes

Le scénario montre une demande en texte libre, un refus par politique, une livraison par GitOps, un retour arrière et la trace. Chaque étape se fait à l'écran. La même étape est donnée en ligne de commande, avec la sortie réelle relevée le 10 décembre 2026 sur un cluster k3d neuf.

## Avant la démo (5 minutes, une fois)

Il faut Go, Node.js, `git`, `jq`, `docker`, `k3d`, `kubectl`, `terraform`, `tfsec`, `conftest` et `argocd`. Le script `scripts/install-tools.sh` installe `terraform`, `tfsec`, `conftest` et `argocd` à version épinglée.

```bash
./scripts/demo.sh up
export KUBECONFIG=$PWD/.kube/demo.yaml
API=http://localhost:18082
J='Content-Type: application/json'
```

Le script crée un cluster k3d nommé `portal-demo`, y installe ArgoCD, crée un dépôt GitOps de démonstration et lance le portail. Il ne modifie pas votre `~/.kube/config`.

Ouvrez http://localhost:5183. Gardez un terminal à côté pour `kubectl`.

Sans Docker, `./scripts/demo.sh local` donne la même interface. Le module `service-record` remplace alors `team-namespace`, et la voie GitOps s'arrête au commit.

## 1. Le décor (30 s)

**À dire.** « Une équipe a besoin d'un namespace ou d'une application. Elle ne connaît ni Terraform ni nos conventions. Ce portail lui donne un catalogue de trois modules validés. L'IA ne sert qu'à choisir le module et à remplir le formulaire. Elle n'écrit aucun code. »

**À l'écran.** L'onglet « Nouvelle demande » : la zone de texte libre, puis les trois modules du catalogue.

```console
$ curl -s $API/api/catalog | jq -r '.[] | [.name, .kind, .version] | @tsv'
service-record	terraform	1.0.0
team-namespace	terraform	1.0.0
web-app	manifests	1.0.0
```

## 2. Une phrase devient un plan (60 s)

**À l'écran.** Dans le champ « Utilisateur », tapez `lea`. Dans la zone de texte, écrivez : « Crée un namespace pour l'équipe paiement avec 2 CPU et 4 Go ». Cliquez « Proposer un module ». Le formulaire du module `team-namespace` s'affiche, prérempli. Cliquez « Planifier la demande ».

**À dire.** « L'IA a rendu deux choses : un nom de module et des valeurs. Le portail a comparé ces valeurs au schéma, puis il a assemblé le code lui-même. Voici le Terraform obtenu, le plan, et les étapes passées. Rien n'existe encore dans le cluster. »

```console
$ curl -s $API/api/interpret -H "$J" -d '{"text":"Crée un namespace pour l équipe paiement avec 2 CPU et 4 Go"}' | jq -c .
{"module":"team-namespace","params":{"cpu_limit":2,"memory_limit_gi":4,"team":"paiement"},"valid":true}

$ REP=$(curl -s $API/api/requests -H "$J" -H 'X-Forwarded-User: lea' -d '{"module":"team-namespace","params":{"team":"paiement","cpu_limit":2,"memory_limit_gi":4}}')
$ ID=$(jq -r .request.id <<<"$REP"); JETON=$(jq -r .token <<<"$REP")

$ jq -c '.request | {status, summary, blocking, findings}' <<<"$REP"
{"status":"attente_approbation","summary":{"add":4,"change":0,"destroy":0},"blocking":false,"findings":[]}

$ jq -r '.request.code["main.tf"]' <<<"$REP"
terraform {
  backend "local" {
    path = "../../stacks/team-namespace/paiement/terraform.tfstate"
  }
}

module "this" {
  source          = "./modules/team-namespace"
  cpu_limit       = 2
  environment     = "dev"
  max_pods        = 20
  memory_limit_gi = 4
  team            = "paiement"
}

$ jq -r '.request.steps[] | (if .ok then "ok   " else "KO   " end) + .name' <<<"$REP"
ok   assemblage du code
ok   terraform fmt
ok   terraform init
ok   terraform validate
ok   terraform plan
ok   plan en JSON
ok   plan lisible
ok   tfsec
ok   politiques OPA (terraform)

$ kubectl get namespace team-paiement
Error from server (NotFound): namespaces "team-paiement" not found
```

## 3. Un humain approuve (30 s)

**À l'écran.** Changez l'utilisateur en `marc`. Cliquez « Approuver et livrer ».

**À dire.** « L'approbation envoie un jeton. Ce jeton est aléatoire, il sert une seule fois, et il est lié à l'empreinte exacte de ce plan. Le portail applique le plan enregistré, pas un nouveau plan. »

```console
$ curl -s $API/api/requests/$ID/approve -H "$J" -H 'X-Forwarded-User: marc' -d "{\"token\":\"$JETON\"}" | jq -r '.status, (.apply_output | split("\n") | map(select(startswith("Apply")))[])'
appliquee
Apply complete! Resources: 4 added, 0 changed, 0 destroyed.

$ kubectl get namespace team-paiement --show-labels
NAME            STATUS   AGE   LABELS
team-paiement   Active   1s    app.kubernetes.io/managed-by=infra-portal,environment=dev,kubernetes.io/metadata.name=team-paiement,team=paiement

$ kubectl -n team-paiement get resourcequota,limitrange,networkpolicy
NAME                       REQUEST                                                 LIMIT                                   AGE
resourcequota/team-quota   pods: 0/20, requests.cpu: 0/2, requests.memory: 0/4Gi   limits.cpu: 0/2, limits.memory: 0/4Gi   1s

NAME                       CREATED AT
limitrange/team-defaults   2026-12-10T17:51:34Z

NAME                                                  POD-SELECTOR   AGE
networkpolicy.networking.k8s.io/same-namespace-only   <none>         1s
```

Le même jeton, rejoué, est refusé :

```console
$ curl -s -o /dev/null -w '%{http_code}\n' $API/api/requests/$ID/approve -H "$J" -d "{\"token\":\"$JETON\"}"
409
```

## 4. Les refus (45 s)

**À l'écran.** Nouvelle demande, module « Application web » : équipe `paiement`, nom `vitrine`, image `nginx:latest`. L'écran de revue affiche un constat bloquant. Le bouton « Approuver et livrer » est grisé.

**À dire.** « Une politique interdit les images sans version précise. Le constat est bloquant : le portail ne délivre même pas de jeton. Personne ne peut approuver, ni par l'écran ni par l'API. »

```console
$ curl -s $API/api/requests -H "$J" -H 'X-Forwarded-User: lea' -d '{"module":"web-app","params":{"team":"paiement","name":"vitrine","image":"nginx:latest"}}' | jq '{status: .request.status, jeton: (.token != null), findings: .request.findings}'
{
  "status": "bloquee",
  "jeton": false,
  "findings": [
    {
      "source": "conftest",
      "rule": "no-latest-image",
      "severity": "bloquant",
      "message": "Deployment/vitrine : l'image « nginx:latest » n'a pas de version précise (« latest » ou sans étiquette).",
      "resource": "deployment.yaml"
    }
  ]
}
```

**À dire.** « Et si quelqu'un tente une injection, ou envoie du code brut ? Le schéma refuse la valeur. L'API refuse le champ. »

```console
$ curl -s $API/api/requests -H "$J" -d '{"module":"team-namespace","params":{"team":"x\"; rm -rf /","cpu_limit":64}}' | jq -c '.request | {status, errors}'
{"status":"refusee","errors":["team : format refusé (attendu : [a-z][a-z0-9-]{1,20})","cpu_limit : hors bornes (1 à 16)"]}

$ curl -s $API/api/requests -H "$J" -d '{"module":"team-namespace","params":{"team":"paiement"},"hcl":"resource \"x\" \"y\" {}"}'
{"error":"corps JSON invalide ou champ inconnu"}
```

## 5. Une livraison par GitOps (45 s)

**À l'écran.** Même formulaire, avec l'image `nginxinc/nginx-unprivileged:1.29-alpine`. L'écran de revue montre le diff des deux fichiers à écrire dans le dépôt. Passez en `marc` et approuvez.

**À dire.** « Ici, le portail n'a aucun droit sur le cluster. Il écrit un commit dans le dépôt GitOps, puis il demande à ArgoCD de synchroniser. Son compte ArgoCD ne sait faire que cela. »

```console
$ REP=$(curl -s $API/api/requests -H "$J" -H 'X-Forwarded-User: lea' -d '{"module":"web-app","params":{"team":"paiement","name":"vitrine","image":"nginxinc/nginx-unprivileged:1.29-alpine"}}')
$ WEB=$(jq -r .request.id <<<"$REP"); JETON=$(jq -r .token <<<"$REP")

$ jq -c '.request | {status, summary, findings}' <<<"$REP"
{"status":"attente_approbation","summary":{"add":2,"change":0,"destroy":0},"findings":[]}

$ jq -r .request.diff <<<"$REP" | head -12
--- /dev/null
+++ b/apps/web-app/paiement/vitrine/deployment.yaml
@@ -1 +1,45 @@
+apiVersion: apps/v1
+kind: Deployment
+metadata:
+  name: "vitrine"
+  namespace: "team-paiement"
+  labels:
+    app.kubernetes.io/name: "vitrine"
+    app.kubernetes.io/managed-by: infra-portal
+    team: "paiement"

$ kubectl -n team-paiement get deployment vitrine
Error from server (NotFound): deployments.apps "vitrine" not found

$ curl -s $API/api/requests/$WEB/approve -H "$J" -H 'X-Forwarded-User: marc' -d "{\"token\":\"$JETON\"}" | jq -c '{status, commit: .commit[0:12], sync}'
{"status":"appliquee","commit":"17317a21da9b","sync":"synchronisé par ArgoCD (application portal-apps)"}

$ kubectl -n team-paiement rollout status deployment/vitrine --timeout=120s
deployment "vitrine" successfully rolled out

$ kubectl -n team-paiement get deployment,service
NAME                      READY   UP-TO-DATE   AVAILABLE   AGE
deployment.apps/vitrine   2/2     2            2           4s

NAME              TYPE        CLUSTER-IP      EXTERNAL-IP   PORT(S)   AGE
service/vitrine   ClusterIP   10.43.126.203   <none>        80/TCP    5s
```

## 6. Le retour arrière (45 s)

**À l'écran.** Onglet « Historique », ouvrez la demande `web-app` livrée. Cliquez « Préparer le retour arrière ». L'écran montre le diff inverse : deux fichiers supprimés. Cochez « Je confirme la suppression de 2 objet(s). », puis approuvez.

**À dire.** « Un retour arrière n'est pas un bouton magique. C'est une nouvelle demande, avec son diff et son propre jeton. Dans Git, c'est un commit inverse : l'historique n'est jamais réécrit. Et comme l'action supprime, l'écran demande une confirmation de plus. »

```console
$ REP=$(curl -s -X POST $API/api/requests/$WEB/rollback -H 'X-Forwarded-User: lea')
$ RB=$(jq -r .request.id <<<"$REP"); JETON=$(jq -r .token <<<"$REP")

$ jq -c '.request | {status, summary, destructive}' <<<"$REP"
{"status":"attente_approbation","summary":{"add":0,"change":0,"destroy":2},"destructive":true}

$ curl -s $API/api/requests/$RB/approve -H "$J" -H 'X-Forwarded-User: marc' -d '{"token":"jeton-invente"}'
{"error":"jeton inconnu ou déjà utilisé"}

$ curl -s $API/api/requests/$RB/approve -H "$J" -H 'X-Forwarded-User: marc' -d "{\"token\":\"$JETON\"}" | jq -c '{status, commit: .commit[0:12], sync}'
{"status":"appliquee","commit":"88a89f470a86","sync":"synchronisé par ArgoCD (application portal-apps)"}

$ sleep 10; kubectl -n team-paiement get deployment,service
No resources found in team-paiement namespace.

$ git --git-dir data/demo/remote/gitops.git log --oneline main | head -2
88a89f4 Revert "feat(web-app): livre paiement/vitrine (demande 20261210-175207-8d1999)"
17317a2 feat(web-app): livre paiement/vitrine (demande 20261210-175207-8d1999)
```

Le retour arrière d'un module Terraform réapplique la version précédente. Exemple réel : le quota passé de 2 à 4 CPU, puis ramené à 2.

```console
$ jq -c '.request | {status, summary, destructive}' <<<"$REP"
{"status":"attente_approbation","summary":{"add":0,"change":1,"destroy":0},"destructive":false}

$ jq -r .request.diff <<<"$REP" | grep -E 'limits.cpu|^Plan'
              ~ "limits.cpu"      = "4" -> "2"
Plan: 0 to add, 1 to change, 0 to destroy.
```

## 7. La trace (30 s)

**À l'écran.** Onglet « Journal d'audit ».

**À dire.** « Chaque action laisse une ligne JSON : qui, quoi, sur quelle demande, avec quelle issue. Chaque commande externe aussi. On y voit `git`, `terraform`, `argocd`. On n'y voit jamais `kubectl`, ni un shell, ni un jeton. »

```console
$ curl -s "$API/api/audit?limit=500" | jq -c '.[] | select(.action != "commande") | {ts: .ts[11:19], actor, action, outcome}' | tail -4
{"ts":"17:52:10","actor":"marc","action":"demande.livree","outcome":"ok"}
{"ts":"17:52:10","actor":"lea","action":"demande.planifiee","outcome":"ok"}
{"ts":"17:52:10","actor":"marc","action":"demande.approbation","outcome":"refuse"}
{"ts":"17:52:13","actor":"marc","action":"demande.livree","outcome":"ok"}

$ curl -s "$API/api/audit?limit=500" | jq -r '.[] | select(.action == "commande") | .detail.bin' | sort | uniq -c
      8 argocd
      4 conftest
     54 git
      7 terraform
      1 tfsec

$ curl -s "$API/api/audit?limit=500" | jq -c '.[] | select(.action == "commande" and .detail.bin == "argocd") | .detail.args' | tail -2
["app","sync","portal-apps","--prune","--timeout","180","--server","localhost:18084","--plaintext"]
["app","wait","portal-apps","--sync","--health","--timeout","180","--server","localhost:18084","--plaintext"]
```

## Questions probables

| Question | Réponse courte |
|---|---|
| Et si le modèle invente un module ? | Le nom est comparé au catalogue. Un module inconnu est refusé avant toute commande. |
| Et s'il ajoute du texte ou du code à sa réponse ? | La réponse est lue comme un objet JSON à deux champs. Tout autre champ la fait refuser. |
| Qui a le droit d'approuver ? | Dans ce dépôt, tout utilisateur. Il n'y a pas d'authentification : c'est la première limite listée dans le README. |
| Que se passe-t-il si le dépôt Git bouge entre le plan et l'approbation ? | Le jeton est lié au commit de base. Il est refusé, et il faut replanifier. |
| Pourquoi deux voies, Terraform et GitOps ? | Pour montrer les deux. En production, la voie GitOps est celle qui respecte le moindre privilège. |
| Peut-on supprimer un namespace par le portail ? | Non. Chaque ressource porte `prevent_destroy`, et une politique bloque tout plan qui détruit. |

## Après

```bash
./scripts/demo.sh down
```

La commande arrête le portail, supprime le cluster `portal-demo` et efface les données de démo.
