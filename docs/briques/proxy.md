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

Au premier lancement, Voight crée une autorité de certification à installer dans le navigateur de test. Sa clé ne quitte pas ta machine.

| Protocole | Prise en charge |
| --- | --- |
| HTTP/1.1, HTTPS | Oui |
| HTTP/2 | Oui, à l'étape 5 |
| WebSocket | Oui, message par message |
| Flux continus (SSE) | Oui, transmis au fil de l'eau |
| HTTP/3 | Non. Le navigateur revient seul à HTTP/2 |

## Modifier le trafic

| Moyen | Pour qui | Effet |
| --- | --- | --- |
| Règle | Toi et l'agent | Remplace, ajoute ou retire un élément de chaque requête ou réponse qui correspond |
| Point d'arrêt | Toi, dans l'UI | Retient un échange le temps de le modifier. Il repart seul après un délai |

L'agent n'a pas de point d'arrêt : une requête retenue bloque la page, et l'agent attend une page qui l'attend. S'il veut modifier une requête, il la rejoue avec le [Repeater](repeater.md).

## Réglages

| Réglage | Par défaut |
| --- | --- |
| Adresse d'écoute | `127.0.0.1:8080` |
| Hôtes jamais déchiffrés | Aucun. Utile pour une application qui vérifie son certificat |
| Délai d'un point d'arrêt | 60 secondes |

## Garde-fous

- Il n'écoute que sur ta machine, sauf réglage contraire.
- Si une règle échoue, la requête passe sans modification et l'erreur est visible.
- L'historique garde la requête du navigateur et celle qui est vraiment partie quand elles diffèrent.
