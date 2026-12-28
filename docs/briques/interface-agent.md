# Interface agent

La façon dont un LLM utilise Voight : une dizaine d'outils, des réponses courtes, et le détail à la demande.

Pour les agents : [Agent interface](../agents/agent-interface.md).

## Comment ça marche

L'agent passe par le MCP (Claude Code, Pi) ou par la ligne de commande. Les outils du tableau existent des deux côtés. La ligne de commande a en plus les projets, leur export, l'état du proxy, et l'essai d'un rejeu sans l'envoyer.

| Outil | Sert à |
| --- | --- |
| Rechercher | Trouver des échanges dans l'historique |
| Lire | Voir une partie d'un échange : en-têtes, extrait, champ JSON, liens d'une page ou d'un script, formulaires, ou les endroits où se trouve un texte ou une expression régulière |
| Rejouer | Reprendre un échange en changeant quelque chose, ou en essayant une [série de valeurs](repeater.md#une-serie-de-valeurs) |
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

Un premier envoi montre aussi les en-têtes qui décrivent le serveur, comme `Server` ou `X-Powered-By`.

Après un rejeu, l'agent ne reçoit pas la page entière. Il reçoit l'identifiant, le statut, la taille, le temps, un court extrait, et ce qui a changé par rapport à l'original. S'il a besoin du reste, il le lit par morceaux ou y cherche un texte.

```text
e413  GET https://exemple.test/invoices/13  403  application/json  43 B  84 ms  replays e412  by agent:claude
body, 43 bytes:
--- target data 5sn7vomute ---
{"error": "forbidden", "code": "not_owner"}
--- end 5sn7vomute ---
diff with e412: status 200 -> 403, size 39 B -> 43 B, time 96 ms -> 84 ms
--- target data wyd3ecymj4 ---
id: removed 12
total: removed 80
error: added "forbidden"
code: added "not_owner"
--- end wyd3ecymj4 ---
```

## Pas de restriction

L'agent peut faire tout ce que tu peux faire, y compris changer le scope. Chaque agent a son jeton, qui sert seulement à savoir qui a envoyé quoi. Un changement de réglage est noté dans l'historique, avec son auteur.

`voight activity claude` montre ce que l'agent fait et tout ce qu'il a demandé, lectures et échecs compris. Ces appels sont gardés dans le projet ouvert : s'il ouvre un autre projet, c'est noté dans le nouveau. L'[interface](ui.md#le-suivi-d-un-agent) le montre en direct.

## Garde-fous

| Règle | Raison |
| --- | --- |
| Ce qui vient de la cible est présenté comme une donnée | Une page peut contenir « ignore tes instructions » |
| Les secrets sont masqués, exports compris, sauf pour un [agent en clair](identites.md#un-agent-en-clair) | Voir [Identités](identites.md) |
| Un refus dit pourquoi | L'agent s'adapte au lieu d'insister |
