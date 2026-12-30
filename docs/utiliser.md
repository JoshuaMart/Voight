# Utiliser Voight

De l'installation au premier test, puis la liste des commandes.

## Installer

Il faut Go 1.27, Node.js et pnpm. Depuis le dossier du dépôt :

```bash
pnpm run web:install && pnpm run web:build
```

```bash
go install ./cmd/voight
```

La commande arrive dans `$(go env GOPATH)/bin`, qui doit être dans ton `PATH`. Pour mettre à jour, relance les deux, puis redémarre Voight.

## Démarrer

```bash
voight serve --project demo --allow exemple.test
```

Voight affiche alors l'état de chaque partie :

| Signe | Sens |
| --- | --- |
| `✓` vert | En marche |
| `-` gris | Pas réglé ou éteint, sans que ce soit un problème. L'OOB le reste tant que tu n'as pas donné de serveur [Hookd](briques/oob.md) |
| `!` jaune | À regarder : Hookd ne répond pas, un arrêt brutal a coupé des échanges, ou d'autres machines peuvent utiliser le proxy |

Laisse ce terminal ouvert : les autres commandes parlent à ce processus. Le projet est créé s'il n'existe pas. `--allow` limite Voight à un hôte. Ce [scope](briques/scope.md) reste dans le projet : au lancement suivant, il vaut encore sans l'option. `voight configure --allow ''` le retire, et tous les hôtes passent, comme dans un projet neuf. Sans `--project`, il reprend le dernier projet ouvert.

Dans un second terminal, ouvre l'interface :

```bash
voight ui
```

## Un premier test

| Étape | Ce que tu fais |
| --- | --- |
| 1. Brancher un navigateur | `voight proxy certificate` donne la commande qui lance un Chrome à part, sans rien installer |
| 2. Naviguer | Utilise le site normalement. Les échanges arrivent dans l'historique, avec un numéro comme `e12` |
| 3. Déclarer tes comptes | Dans l'historique, « Save its account » sur un échange où tu es connecté. Voir [Identités](briques/identites.md) |
| 4. Rejouer | `voight replay e12 --set query:id=2`, ou `r` dans l'interface |
| 5. Comparer les accès | `voight replay e12 --as bob,anonymous` |
| 6. Voir ce qui reste | `voight sitemap --not-tried parameter` |

## Brancher un agent

```bash
voight agents create claude
```

La commande affiche la ligne à lancer pour Claude Code. Lance-la dans le dossier où tu ouvriras `claude` : l'outil n'est disponible que là. Ensuite, demande-lui par exemple :

> Avec les outils voight, dis ce qui n'a pas encore été testé sur exemple.test, puis teste-le. Prouve chaque faille avec le numéro de l'échange.

`voight activity claude` et sa page dans l'interface montrent ce qu'il fait. Il ne voit pas les cookies, [sauf si tu le choisis](briques/identites.md#un-agent-en-clair).

## Les commandes

`voight help` les liste, et `voight COMMANDE --help` donne toutes les options.

### Lancer et régler

| Commande | Effet |
| --- | --- |
| `voight serve` | Lance Voight, jusqu'à Ctrl+C |
| `voight ui` | Ouvre l'interface dans ton navigateur |
| `voight configure` | Montre les réglages. Avec des options, change le [scope, le débit](briques/scope.md), les [règles du proxy](briques/proxy.md#modifier-le-trafic) et les [comptes](briques/identites.md) |
| `voight proxy` | Montre les hôtes ignorés et les problèmes du proxy |
| `voight proxy certificate` | Montre le certificat, et comment brancher un navigateur |

### Chercher et lire

| Commande | Effet |
| --- | --- |
| `voight search admin --status 4xx` | Cherche un texte dans les échanges, avec des filtres, et dit combien correspondent |
| `voight read e12` | Montre un échange. `--body`, `--grep TEXTE` ou `--json-path user.role` pour une partie, `--raw` pour les octets exacts. `--body --out FICHIER` enregistre le corps décodé en entier |
| `voight read e12 --links` | Liste les liens d'une page, d'un script, d'un JSON, d'un XML ou d'un texte Markdown et les formulaires, [ceux que personne n'a demandés](briques/sitemap.md#ce-que-les-pages-citent) d'abord |
| `voight compare e12 e15` | Dit ce qui diffère entre deux réponses |
| `voight sitemap` | Liste les [routes](briques/sitemap.md) et ce qui n'a pas été essayé |
| `voight sitemap --named --host lab.test` | Liste ce que les pages d'un hôte [citent](briques/sitemap.md#ce-que-les-pages-citent) et que personne n'a demandé |
| `voight note e12 "à revoir" --tag idor` | Commente ou étiquette un échange |

### Envoyer

| Commande | Effet |
| --- | --- |
| `voight send https://exemple.test/` | Envoie une requête bien formée, avec les [en-têtes d'un navigateur](briques/moteur.md#ce-qui-se-regle). `-X`, `-H` et `-d` comme dans curl |
| `voight send --to https://exemple.test --raw requete.txt` | Envoie les octets d'un fichier, tels quels |
| `voight replay e12 --set json:role=admin` | [Rejoue](briques/repeater.md) avec un changement. `--dry-run` montre la requête sans l'envoyer |
| `voight replay e12 --try query:id=2 --try query:id={}zq` | Essaie des [valeurs une par une](briques/repeater.md#une-serie-de-valeurs) et regroupe les réponses |
| `voight sequence course.json` | Joue une [séquence](briques/moteur.md#les-sequences) : smuggling, race condition |
| `voight sequences` | Liste les séquences de plusieurs connexions, ou de plus de deux étapes |

### Suivre les callbacks

| Commande | Effet |
| --- | --- |
| `voight hookd set ADRESSE` | Donne ton serveur [Hookd](briques/oob.md) |
| `voight oob e12 --wait` | Attend ce que la requête a déclenché |

### Gérer les agents

| Commande | Effet |
| --- | --- |
| `voight agents` | Liste les agents |
| `voight agents create claude` | En crée un. `remove` le retire |
| `voight agents unmask claude` | Le laisse lire les secrets. `mask` les cache de nouveau |
| `voight activity claude` | Montre ce qu'il a demandé, lectures et échecs compris |
| `voight mcp --agent claude` | Donne les outils à l'agent. C'est Claude Code qui la lance, pas toi |

### Gérer les projets

| Commande | Effet |
| --- | --- |
| `voight projects` | Liste les projets |
| `voight projects create demo-2` | En crée un et l'ouvre. C'est la façon de repartir de zéro : le scope, les limites et les comptes sont à redonner |
| `voight projects open demo` | Revient à un autre projet |
| `voight projects delete demo` | Supprime un projet fermé, [pour de bon](briques/historique.md#projets) |
| `voight projects export demo.har --har` | Exporte en HAR. Sans `--har`, copie le projet entier |
| `voight rebuild` | Recalcule l'historique à partir des octets. Utile après une mise à jour qui lit mieux certains échanges |

## Bon à savoir

| Sujet | Détail |
| --- | --- |
| Numéros | `e12` est un échange, `s7` une séquence, `h3` un hook, `i5` un callback. Ils n'ont de sens que dans leur projet |
| Scripts | `--json` répond en JSON, sauf pour `serve`, `ui`, `mcp` et `hookd`. Le code de sortie est 0 pour une réponse, 1 pour un échec, 2 pour une commande mal écrite |
| Fichiers | Tout est dans `~/.voight`, ou dans le dossier de `VOIGHT_HOME`. Il contient des secrets en clair : ne le partage pas |
| Identité dans le terminal | `VOIGHT_AGENT=claude` fait passer une commande pour celle de l'agent |
| « not sent » | Rien n'est parti : l'hôte est hors scope, ou la cible est injoignable. La raison suit |
