# Architecture

Un seul binaire Go qui tourne sans écran, et une bibliothèque que d'autres projets peuvent importer.

```mermaid
flowchart LR
  B[Navigateur ou outil] --> P[Live proxy]
  A[Agent LLM] --> I[MCP ou CLI]
  U[Interface web] --> API
  I --> API[API locale]
  API --> R[Repeater]
  R --> S{Scope et débit}
  P --> F{Scope}
  F --> E
  S --> E[Moteur brut]
  E --> T[(Cible)]
  E --> H[(Historique)]
```

| Morceau | Rôle |
| --- | --- |
| Moteur | La partie qui parle HTTP aux cibles. Hors scope, le proxy relaie seulement les octets, sans les lire. Il ne connaît ni la base, ni le MCP, ni l'UI |
| Service | Proxy, repeater, historique, identités, scope |
| API locale | La porte unique du service. Le MCP, la CLI et l'UI passent tous par elle |

L'agent et toi utilisez donc les mêmes opérations : ce qu'il fait, tu le vois et tu peux le refaire.

## Lancer Voight

`voight serve` démarre le démon et le proxy, jusqu'à Ctrl-C. Les autres commandes lui parlent : voir [Utiliser Voight](utiliser.md#les-commandes). `voight ui` ouvre l'interface dans ton navigateur. `voight help` les résume, et `--json` donne une réponse pour un script.

Certains fichiers de `~/.voight` n'existent qu'une fois utiles :

| Fichier de `~/.voight` | Contenu | Créé par |
| --- | --- | --- |
| `projects/` | Un fichier par projet | `voight serve` |
| `token` | Ton jeton. Il donne tous les droits : ne le partage pas | `voight serve` |
| `agents/` | Le jeton de chaque agent, et s'il lit les secrets en clair | `voight agents create` |
| `hookd.json` | L'adresse et la clé de ton serveur Hookd | `voight hookd set` |
| `ui.html` | La page que `voight ui` ouvre. Elle contient ton jeton : ne la partage pas non plus | `voight ui` |
| `authority.pem` | L'autorité du proxy, avec sa clé privée. Qui l'a peut lire le HTTPS du navigateur qui l'accepte | `voight serve` |

Tout ce dossier est lisible par toi seul. La variable `VOIGHT_HOME` en choisit un autre.

| Situation | Ce que fait Voight |
| --- | --- |
| Deuxième lancement | Refuse, et dit où tourne le premier |
| Arrêt demandé | Coupe les séquences et les connexions du navigateur, enregistre ce qu'elles ont fait, puis ferme le projet |
| Disque plein | N'envoie plus rien, et garde en mémoire les résultats qui attendent de la place. Le navigateur, lui, continue |
| Arrêt brutal | Au lancement suivant, complète les séquences et les échanges coupés avec tout ce qui avait été vu |

## Vocabulaire

| Mot | Sens |
| --- | --- |
| Projet | Une mission : son scope, son historique, ses identités |
| Envoi | Des octets partis sur une connexion |
| Requête | Une requête HTTP reconnue dans les octets envoyés. Elle peut partir en plusieurs envois |
| Réponse | Ce qui a été lu en retour |
| Échange | Une requête associée à sa réponse. C'est ce que tu vois dans l'historique |
| Séquence | Des envois, des attentes et des lectures, sur une ou plusieurs connexions |
| Auteur | Qui a envoyé : toi, un agent nommé, ou le proxy |

Envoi, requête et réponse sont séparés pour une bonne raison. Une race condition retient le dernier octet : une requête part donc en deux envois. Et en request smuggling, la réponse reçue peut être celle d'une autre requête.

## Utiliser le moteur ailleurs

Un autre programme Go peut importer le moteur seul, sans le proxy, l'historique ni l'UI. Il vérifie alors lui-même ses requêtes et ouvre lui-même les connexions : ses règles restent les siennes. Pour accepter aussi quelques certificats anciens que Go refuse, il doit l'activer dans son propre code.
