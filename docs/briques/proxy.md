# Live proxy

Se place entre un navigateur (ou un outil) et la cible, déchiffre le HTTPS, enregistre le trafic et applique des règles de modification.

Pour les agents : [Proxy](../agents/proxy.md).

## Comment ça marche

```mermaid
flowchart LR
  B[Navigateur] -- certificat Voight --> P[Live proxy]
  P --> Q{Dans le scope ?}
  Q -- oui --> R[Règles] --> T[(Cible)]
  R --> H[(Historique)]
  Q -- non --> N[Passe sans être lu]
```

Au premier lancement, Voight crée une autorité de certification, à faire accepter par le navigateur de test. Sa clé ne quitte pas ta machine, et Voight n'installe rien lui-même.

| Pour | Commande |
| --- | --- |
| Lancer le proxy | `voight serve` |
| Avoir le certificat, et savoir quoi en faire | `voight proxy certificate` |
| Voir les hôtes ignorés et les problèmes | `voight proxy` |

| Protocole | Prise en charge |
| --- | --- |
| HTTP/1.1, HTTPS | Oui |
| HTTP/2 | Oui, gRPC compris. Le navigateur parle la version que la cible a choisie |
| WebSocket | Oui, message par message, toujours en HTTP/1.1 |
| Flux continus (SSE) | Oui, transmis au fil de l'eau |
| HTTP/3 | Non. Le navigateur revient seul à HTTP/2 |

## Modifier le trafic

| Moyen | Pour qui | Effet |
| --- | --- | --- |
| Règle | Toi et l'agent | Remplace, ajoute ou retire un élément de chaque requête ou réponse qui correspond |
| [Point d'arrêt](ui.md#les-requetes-retenues) | Toi, dans l'UI | Retient une requête le temps de la lire et de la modifier. Elle part seule après un délai |

Une règle vise la première ligne, un en-tête ou le corps. Elle peut se limiter à un hôte, une méthode, un chemin, un statut ou un type. Par exemple, pour ajouter un en-tête :

```bash
voight configure --add-rule '{"on":"request","part":"header","action":"add","name":"X-Role","with":"admin","if":{"host":"lab.test"}}'
```

`voight configure --remove-rule r1` la retire. Une règle sur un corps retient le message jusqu'à ce qu'il soit entier.

L'agent n'a pas de point d'arrêt : une requête retenue bloque la page, et l'agent attend une page qui l'attend. Pour modifier une requête, il la rejoue avec le [Repeater](repeater.md).

## Réglages

| Réglage | Par défaut |
| --- | --- |
| Adresse d'écoute | `127.0.0.1:8080`. `voight serve --proxy off` s'en passe |
| Hôtes jamais déchiffrés | Aucun. Utile pour une application qui vérifie son certificat |
| Délai d'un point d'arrêt | 1 minute, réglable à 2 ou 5 |

## Garde-fous

- Il n'écoute que sur ta machine, sauf réglage contraire.
- Si une règle échoue, la requête passe sans modification et l'erreur est visible.
- Si le disque est plein, la page continue de marcher. Voight annonce que l'enregistrement s'arrête, puis combien d'échanges manquent et quand.
- L'historique garde la requête du navigateur et celle qui est vraiment partie quand elles diffèrent.
