# Faire tourner le portail en production

Ce document décrit comment déployer `infra-portal-ai` dans un cluster k3s partagé, en un seul exemplaire, derrière un proxy d'authentification. Il dit ce qui borne le portail, comment le régler, quoi sauvegarder et quoi surveiller.

L'exemple de départ est `deploy/overlays/production-example`. Il ne contient aucun nom réel : remplacez le registre, le nom d'hôte, l'adresse du proxy et l'étiquette de nœud par les vôtres.

```bash
kustomize build deploy/overlays/production-example | kubectl apply -f -
```

## Vue d'ensemble

```text
 navigateur
     |  HTTPS
     v
 +---------------------+   auth-url    +----------------+
 | contrôleur d'ingress| ------------> |  oauth2-proxy  |
 | (nginx)             | <------------ |  (OIDC)        |
 +---------------------+  e-mail       +----------------+
     |  X-Auth-Request-Email: lea@…
     v
 +-------------------------------------------------------+
 | namespace infra-portal   (quota : 1 pod, 500m, 512Mi) |
 |                                                       |
 |  pod infra-portal  (1 réplica, Recreate, priorité -100)|
 |   - racine en lecture seule, uid 10001, 0 capacité    |
 |   - /data  : volume persistant 1 Gi                   |
 |   - /tmp   : emptyDir 64 Mi                           |
 |   - une seule chaîne terraform à la fois              |
 |                                                       |
 |  réseau : entrée depuis l'ingress, sortie DNS, rien d'autre |
 +-------------------------------------------------------+
```

## Dimensionnement

Mesures faites le 11/12/2026 sur l'image construite par ce dépôt, lancée avec `--memory 512m --cpus 0.5`, puis dans un cluster k3d avec l'exemple de production.

| Mesure | Valeur | Comment |
|---|---|---|
| Mémoire au repos | 5 à 9 Mio | `docker stats`, portail démarré, aucune demande |
| Mémoire pendant un plan (module `service-record`) | 59 Mio vus par `docker stats`, pic de 66 Mio | `docker stats` en boucle pendant la chaîne, et `memory.peak` du cgroup |
| Mémoire pendant plan + apply, dans le pod | pic de 60 Mio | `memory.peak` du cgroup du pod, cluster k3d |
| Durée d'une chaîne plan + analyse, à 0,5 cœur | environ 4 s, dont 2,5 s pour `tfsec` | durées des étapes rendues par l'API |
| Disque après une demande livrée | 64 Kio dans `/data` | `du -sh /data` |
| Taille de l'image | 795 Mo | `docker image inspect` |

Les requests (CPU 50m, mémoire 128Mi) couvrent le repos avec une large marge. Les limits (CPU 500m, mémoire 512Mi) laissent huit fois le pic mesuré.

Ces chiffres valent pour le module hermétique. Le module `team-namespace` charge le fournisseur `kubernetes`, plus gros : sa consommation dans un conteneur n'a pas été mesurée. Mesurez-la avant d'ouvrir la voie Terraform vers un cluster.

## Pourquoi le portail ne peut pas saturer le cluster

Chaque borne est tenue à un niveau différent. Si l'une cède, la suivante tient.

| Niveau | Borne | Ce qu'elle empêche | Preuve |
|---|---|---|---|
| Commande | Délai par commande (`COMMAND_TIMEOUT_SECONDS`, 300 s). À l'échéance, le processus et ses enfants sont tués | Un `terraform` bloqué qui garde CPU et mémoire | `TestExecKillsTheWholeProcessGroupOnTimeout` |
| Commande | Sortie gardée en mémoire plafonnée à 8 Mio par flux | Une commande bavarde qui remplit la mémoire | `TestExecCapsTheOutputKeptInMemory` |
| Portail | Une seule chaîne à la fois | Deux `terraform` en parallèle : la mémoire nécessaire ne dépend pas du nombre de demandeurs | `TestGuardrailOneChainAtATimeAndBoundedQueue` |
| Portail | File d'attente bornée (`MAX_QUEUE`, 4), 429 au-delà | Des requêtes qui s'empilent sans fin | même test |
| Portail | Débit par utilisateur (`RATE_LIMIT_PER_MINUTE`, 60 écritures) | Un script qui boucle sur l'API | `TestGuardrailRateLimitIsPerUser` |
| Portail | Corps de requête borné (`MAX_BODY_BYTES`, 64 Kio), 413 au-delà | Un envoi géant lu en mémoire | `TestGuardrailBodyLargerThanTheLimitIsRefused` |
| Disque | Historique plafonné (`MAX_REQUESTS`, 500), dossiers de travail purgés (`WORKDIR_TTL_HOURS`, 24 h), journal d'audit tournant (`AUDIT_MAX_BYTES`, 10 Mio) | `/data` qui grossit sans fin | `TestGuardrailHistoryIsCappedAndKeepsWhatRollbackNeeds`, `TestGuardrailOldWorkdirsArePurged`, `TestGuardrailAuditFileIsBounded` |
| Disque | Fournisseurs Terraform dans l'image, liés et non copiés | 80 Mo recopiés à chaque demande | `TestRealOfflineMirrorServesPlanAndApplyWithoutTheRegistry` |
| Conteneur | Limits : CPU 500m, mémoire 512Mi, stockage éphémère 1Gi | Le noyau bride le CPU et tue le conteneur avant qu'il prenne plus | `TestGuardrailProductionExampleCannotSaturateTheCluster` |
| Namespace | `ResourceQuota` : 1 pod, 500m, 512Mi, 1 volume de 1 Gi. `LimitRange` : mêmes plafonds par conteneur | Un second pod, par erreur de manifeste ou par mise à l'échelle | même test ; vérifié sur k3d : le second pod est refusé (« exceeded quota ») |
| Ordonnanceur | `PriorityClass` à -100, `preemptionPolicy: Never` | Le portail n'évince personne ; sous pression, c'est lui qui part | même test |
| Réseau | Tout refusé, sauf l'entrée depuis l'ingress et le DNS | Un téléchargement, un appel à l'API Kubernetes | vérifié sur k3d : sortie vers Internet et vers l'API refusées, DNS résolu |

Le portail n'a par ailleurs aucun droit sur le cluster : ni rôle, ni jeton de compte de service monté.

### GOMEMLIMIT

`GOMEMLIMIT` est lu par le runtime Go. C'est un plafond souple pour le tas du processus `portal` : en s'en approchant, le ramasse-miettes travaille plus, au lieu de laisser le tas grossir. L'exemple le règle à `96MiB`.

Il ne borne pas les processus lancés par le portail (`terraform`, `tfsec`, `conftest`, `git`, `argocd`). Eux sont bornés par la limite mémoire du conteneur, et il n'y en a qu'une chaîne à la fois.

Si vous changez la limite mémoire du conteneur, gardez `GOMEMLIMIT` vers 20 % de cette limite : le reste est pour les outils.

## Réglages

La liste complète est dans le [README](../README.md#réglages). Voici ceux qui comptent en production.

| Variable | Valeur de l'exemple | Rôle |
|---|---|---|
| `TRUSTED_USER_HEADER` | `X-Auth-Request-Email` | En-tête où le proxy pose l'identité |
| `REQUIRE_USER` | `true` | Sans identité, l'API répond 401 |
| `TF_CLI_CONFIG_FILE` | `/app/terraform/offline.tfrc` (posé par l'image) | Terraform n'utilise que le miroir de l'image |
| `GOMEMLIMIT` | `96MiB` | Plafond souple du tas Go |
| `MAX_QUEUE` | `4` | Demandes en attente derrière la chaîne en cours |
| `COMMAND_TIMEOUT_SECONDS` | `300` | Délai d'une commande externe |
| `MAX_REQUESTS` | `500` | Demandes gardées dans l'historique |
| `WORKDIR_TTL_HOURS` | `24` | Âge maximal d'un dossier de travail |
| `RATE_LIMIT_PER_MINUTE` | `60` | Écritures par utilisateur et par minute |
| `SHUTDOWN_GRACE_SECONDS` | `25` (défaut) | Temps laissé à la chaîne en cours à l'arrêt |

Chemins inscriptibles : `/data` et `/tmp`, rien d'autre. Port : 8080. Sondes : `/healthz` (vivant), `/readyz` (prêt). Mesures : `/metrics`. Version : `/version`.

## Authentification par proxy

Le portail ne fait pas d'authentification. Il lit l'identité dans un en-tête, et il lui fait confiance. Trois conditions rendent cette confiance légitime.

1. **Le proxy écrase l'en-tête.** Avec ingress-nginx, l'annotation `auth-response-headers: X-Auth-Request-Email` copie la valeur rendue par oauth2-proxy dans la requête transmise. Ce que le client aurait envoyé sous ce nom est remplacé.
2. **Rien d'autre que le proxy ne joint le portail.** La NetworkPolicy de l'exemple n'accepte que les pods du contrôleur d'ingress. Sans elle, n'importe quel pod du cluster pourrait écrire l'en-tête lui-même.
3. **L'identité est exigée.** Avec `REQUIRE_USER=true`, une requête sans en-tête valide reçoit 401. Elle ne passe jamais sous le nom par défaut.

Côté oauth2-proxy, il faut `--set-xauthrequest=true` pour qu'il rende l'en-tête `X-Auth-Request-Email`.

L'identité est écrite dans l'historique (demandeur, approbateur), dans le journal d'audit et dans le message des commits GitOps. Une adresse e-mail est acceptée telle quelle, 254 caractères au plus.

Ce que le portail ne fait pas encore : distinguer un demandeur d'un approbateur. Toute personne authentifiée peut approuver, y compris sa propre demande. Filtrez qui entre au niveau du proxy (groupe, domaine d'adresse).

Les sondes, `/version` et `/metrics` ne demandent pas d'identité : le kubelet et Prometheus ne passent pas par le proxy. Si l'entrée publie tout le chemin `/`, `/metrics` est joignable par un utilisateur authentifié. Il ne contient ni jeton ni paramètre de demande.

## Réseau et voies de livraison

L'exemple ferme toutes les sorties, sauf le DNS. Dans cette forme, un seul module du catalogue est utilisable : `service-record`. Les deux autres apparaissent grisés dans l'interface, avec la raison.

| Voie | Ce qu'il faut ouvrir | Réglage |
|---|---|---|
| Terraform hermétique | Rien | Aucun |
| GitOps (`web-app`) | Sortie vers le dépôt Git et vers ArgoCD, et rien d'autre | `GITOPS_REPO_URL`, `ARGOCD_SERVER`, `ARGOCD_AUTH_TOKEN` |
| Terraform vers un cluster (`team-namespace`) | Sortie vers l'API du cluster visé, et un fichier d'accès | `TF_KUBECONFIG`. Déconseillé en production : voir les limites du README |

Pour que Prometheus lise `/metrics`, ajoutez une règle d'entrée depuis son namespace dans `patches/networkpolicy.yaml` :

```yaml
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: monitoring
      ports:
        - port: 8080
          protocol: TCP
```

## Sauvegarde de /data

| Dossier | Contenu | À sauvegarder |
|---|---|---|
| `stacks/` | États Terraform, un par objet livré | **Oui.** Sans eux, Terraform ne sait plus ce qu'il a créé |
| `history/` | Une fiche JSON par demande | Oui : le retour arrière s'appuie dessus |
| `audit.jsonl`, `audit.jsonl.1` | Journal d'audit | Oui, ou collectez la sortie standard du pod, qui en porte la copie complète |
| `requests/` | Dossiers de travail, purgés après 24 h | Non |
| `gitops/` | Clone du dépôt GitOps | Non : il se reclone |
| `plugin-cache/` | Liens vers les fournisseurs de l'image | Non |

Sauvegardez quand aucune chaîne ne tourne (`infra_portal_chain_running == 0`), ou portail arrêté. L'ensemble pèse quelques Mio.

```bash
# Copie à chaud, hors chaîne en cours. Adaptez le namespace à votre cluster.
kubectl -n infra-portal exec deploy/infra-portal -- \
  tar -C /data -czf - stacks history audit.jsonl > portail-data-$(date +%F).tgz
```

Pour restaurer : arrêtez le portail (`kubectl -n infra-portal scale deployment/infra-portal --replicas=0`), dépliez l'archive dans le volume depuis un pod de maintenance, puis remettez un réplica.

Un instantané du volume (snapshot du pilote de stockage) fait aussi l'affaire, portail arrêté.

## Mise à jour

1. Lisez le [CHANGELOG](../CHANGELOG.md) de la version visée.
2. Changez l'étiquette de l'image dans `kustomization.yaml` (ou son empreinte), puis appliquez.
3. La stratégie est `Recreate` : l'ancien pod s'arrête, puis le nouveau démarre. Comptez quelques secondes d'interruption.

À l'arrêt, le portail reçoit SIGTERM. La sonde `/readyz` passe à 503, plus aucune chaîne ne démarre, et celle qui tourne a 25 s pour finir. Passé ce délai, elle est annulée : ses processus sont tués et la demande est enregistrée en échec.

Ce qui se perd à chaque redémarrage : les jetons de confirmation, qui vivent en mémoire. Une demande « en attente d'approbation » doit être replanifiée. Rien de livré n'est perdu.

Après la mise à jour, vérifiez :

```bash
kubectl -n infra-portal rollout status deployment/infra-portal
kubectl -n infra-portal exec deploy/infra-portal -- wget -qO- localhost:8080/version
kubectl -n infra-portal exec deploy/infra-portal -- wget -qO- localhost:8080/readyz
```

## Retour arrière

Remettez l'étiquette précédente de l'image et appliquez, ou :

```bash
kubectl -n infra-portal rollout undo deployment/infra-portal
```

Le format de `/data` n'a pas changé entre le démonstrateur et cette version : une version plus ancienne relit les mêmes fichiers. Si une future version change ce format, le CHANGELOG le dira, et une sauvegarde de `/data` avant la mise à jour sera le chemin de retour.

Le retour arrière d'une **demande livrée** (et non du portail) est décrit dans [ROLLBACK.md](ROLLBACK.md).

## Que surveiller

| Signal | Mesure | Ce qu'il dit |
|---|---|---|
| Le portail répond | `up`, sonde `/readyz` | 503 sur `/readyz` : outil absent, `/data` non inscriptible, ou arrêt en cours. Le corps de la réponse dit lequel |
| File d'attente | `infra_portal_queue_depth`, `infra_portal_queue_capacity` | La file reste pleine : les chaînes sont trop lentes, ou trop demandées |
| Refus | `infra_portal_rejections_total{reason}` | `file_pleine`, `debit`, `corps_trop_gros`, `identite_absente`, `arret_en_cours` |
| Durée des chaînes | `infra_portal_chain_duration_seconds{chain,outcome}` | Une dérive vers le délai par commande annonce des échecs |
| Délais dépassés | `infra_portal_command_timeouts_total{bin}` | Une commande a été tuée à l'échéance |
| Livraisons en échec | `infra_portal_decisions_total{action="approbation",outcome="erreur"}` | Un apply ou une synchronisation a échoué après approbation |
| Purge | `infra_portal_purged_total{kind}` | La purge travaille ; si elle ne bouge jamais alors que `/data` grossit, regardez les journaux |
| Mémoire et redémarrages | mesures du kubelet et de kube-state-metrics | Un redémarrage pour dépassement mémoire (OOMKilled) interrompt la chaîne en cours |
| Version | `infra_portal_build_info{version,commit}` | Ce qui tourne vraiment |

Les journaux sont en JSON sur la sortie standard. Une ligne `"msg":"requete"` par requête (méthode, chemin, code, durée, utilisateur), une ligne par action d'audit. Aucun jeton n'y figure. Passez `LOG_LEVEL=debug` pour voir aussi les sondes.

### Alertes Prometheus d'exemple

Les trois dernières supposent kube-state-metrics et les mesures du kubelet.

```yaml
groups:
  - name: infra-portal
    rules:
      - alert: PortailInjoignable
        expr: up{job="infra-portal"} == 0
        for: 5m
        labels: {severity: warning}
        annotations:
          summary: Le portail d'infrastructure ne répond plus à Prometheus.

      - alert: PortailFilePleine
        expr: infra_portal_queue_depth >= infra_portal_queue_capacity
        for: 5m
        labels: {severity: warning}
        annotations:
          summary: La file d'attente du portail est pleine depuis 5 minutes. Les nouvelles demandes reçoivent 429.

      - alert: PortailDemandesRefusees
        expr: sum by (reason) (increase(infra_portal_rejections_total{reason=~"file_pleine|debit"}[15m])) > 10
        labels: {severity: info}
        annotations:
          summary: "Le portail refuse des demandes ({{ $labels.reason }})."

      - alert: PortailCommandeTuee
        expr: sum by (bin) (increase(infra_portal_command_timeouts_total[30m])) > 0
        labels: {severity: warning}
        annotations:
          summary: "Une commande {{ $labels.bin }} a dépassé son délai et a été tuée."

      - alert: PortailChaineLente
        expr: histogram_quantile(0.95, sum by (le, chain) (rate(infra_portal_chain_duration_seconds_bucket[30m]))) > 120
        for: 15m
        labels: {severity: info}
        annotations:
          summary: "Les chaînes {{ $labels.chain }} durent plus de 2 minutes (95e centile)."

      - alert: PortailLivraisonEnEchec
        expr: increase(infra_portal_decisions_total{action="approbation",outcome="erreur"}[1h]) > 0
        labels: {severity: warning}
        annotations:
          summary: Une demande approuvée n'a pas pu être livrée. Voir l'historique du portail.

      - alert: PortailMemoireProcheDeLaLimite
        expr: |
          max(container_memory_working_set_bytes{namespace="infra-portal", container="portal"})
            / max(kube_pod_container_resource_limits{namespace="infra-portal", container="portal", resource="memory"}) > 0.85
        for: 10m
        labels: {severity: warning}
        annotations:
          summary: Le portail utilise plus de 85 % de sa limite mémoire.

      - alert: PortailRedemarre
        expr: increase(kube_pod_container_status_restarts_total{namespace="infra-portal", container="portal"}[1h]) > 0
        labels: {severity: warning}
        annotations:
          summary: Le conteneur du portail a redémarré. Une chaîne en cours a pu être interrompue.

      - alert: PortailVolumePresquePlein
        expr: |
          kubelet_volume_stats_used_bytes{namespace="infra-portal", persistentvolumeclaim="infra-portal-data"}
            / kubelet_volume_stats_capacity_bytes{namespace="infra-portal", persistentvolumeclaim="infra-portal-data"} > 0.8
        for: 30m
        labels: {severity: warning}
        annotations:
          summary: Le volume /data du portail est rempli à plus de 80 %.
```

## Si le conteneur est tué en pleine livraison

Un dépassement mémoire ou la perte du nœud peut tuer le portail pendant un `terraform apply`. La demande n'est alors pas enregistrée comme livrée.

1. Regardez l'historique : la demande est restée « en attente d'approbation ».
2. Replanifiez-la. Terraform compare l'état enregistré à la demande : le nouveau plan ne montre que ce qui reste à faire.
3. Le verrou de l'état local tombe avec le processus tué : il n'y a rien à déverrouiller. Si Terraform annonce malgré tout un état verrouillé, attendez la fin de la chaîne en cours, puis replanifiez.

Sur la voie GitOps, un commit poussé sans synchronisation est rattrapé par la synchronisation suivante.

## Ce qui reste hors de ce document

Le portail reste un exemplaire unique. Les limites connues, et ce qui manque pour aller plus loin, sont dans le [README](../README.md#limites-et-prochaines-étapes).
