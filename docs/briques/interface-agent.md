# Interface agent

La façon dont un LLM utilise Voight : une dizaine d'outils, des réponses courtes, et le détail à la demande.

Pour les agents : [Agent interface](../agents/agent-interface.md).

## Comment ça marche

L'agent passe par le MCP (Claude Code, Pi) ou par la ligne de commande. Les deux offrent les mêmes opérations.

| Outil | Sert à |
| --- | --- |
| Rechercher | Trouver des échanges dans l'historique |
| Lire | Voir une partie d'un échange : en-têtes, extrait, champ JSON |
| Rejouer | Reprendre un échange en changeant quelque chose |
| Envoyer | Partir d'une requête écrite à la main |
| Séquence | Smuggling, race conditions |
| Comparer | Voir ce qui diffère entre deux échanges |
| Sitemap | Connaître la surface et ce qui reste à tester |
| OOB | Lire ou attendre un callback, créer un hook seul |
| Régler | Scope, débit, identités, règles du proxy |
| Noter | Étiqueter un échange, garder une observation |

## Connecter un agent

```bash
go install ./cmd/voight
```

```bash
voight agents create claude
```

La commande crée le jeton de l'agent et affiche la ligne à lancer pour Claude Code. Elle ne montre pas le jeton, et ne touche pas à ta configuration. `voight agents` liste les agents, et `voight agents remove claude` en retire un, tout de suite.

Un agent qui passe par le terminal règle `VOIGHT_AGENT=claude` : ses commandes portent alors son nom, et les secrets y sont masqués. Sans ce réglage, il est toi, et il voit tout. Un agent peut aussi [lire les secrets en clair](identites.md#un-agent-en-clair), si tu le choisis.

## Des réponses courtes

Après un rejeu, l'agent ne reçoit pas la page entière. Il reçoit l'identifiant, le statut, la taille, le temps, un court extrait, et ce qui a changé par rapport à l'original. S'il a besoin du reste, il le lit par morceaux ou y cherche un texte.

```text
e413  403  application/json  1,8 Ko  84 ms
diff avec e412 : statut 200 -> 403, corps -12 Ko
extrait : {"error":"forbidden","code":"not_owner"}
```

## Pas de restriction

L'agent peut faire tout ce que tu peux faire, y compris changer le scope. Chaque agent a son jeton, qui sert seulement à savoir qui a envoyé quoi. Un changement de réglage est noté dans l'historique, avec son auteur.

`voight activity claude` montre ce que l'agent fait et tout ce qu'il a demandé, lectures et échecs compris. L'[interface](ui.md#le-suivi-d-un-agent) le montre en direct.

## Garde-fous

| Règle | Raison |
| --- | --- |
| Ce qui vient de la cible est présenté comme une donnée | Une page peut contenir « ignore tes instructions » |
| Les secrets sont masqués, exports compris, sauf pour un [agent en clair](identites.md#un-agent-en-clair) | Voir [Identités](identites.md) |
| Un refus dit pourquoi | L'agent s'adapte au lieu d'insister |
