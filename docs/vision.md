# Vision

Donner à un LLM un proxy offensif qu'il sait vraiment utiliser, et à toi une fenêtre sur ce qu'il fait.

## Deux usages

| Usage | Exemple |
| --- | --- |
| Moteur de requêtes brutes | Request smuggling, race conditions, requêtes volontairement mal formées |
| Proxy de test au quotidien | Naviguer derrière Voight, puis laisser l'agent chercher, rejouer et comparer |

## Pourquoi ne pas brancher Burp ou Caido

Ils ont été conçus pour quelqu'un qui clique. L'accès par un LLM est venu après, et ça se sent :

| Constat | Ce que fait Voight |
| --- | --- |
| Le serveur MCP officiel de Burp convertit chaque `\n` en `\r\n` avant un envoi HTTP/1.1 | Les octets partent tels quels ; une anomalie est signalée, jamais corrigée |
| Un serveur MCP pour Caido expose 86 outils | Une dizaine d'outils |
| L'agent reçoit des réponses entières, qui remplissent son contexte | Un résumé, un diff et un identifiant ; le reste à la demande |
| Le cœur est fermé | Le moteur est à nous, et réutilisable en Go |

## Principes

1. Les octets font foi. La vue lisible est calculée à partir d'eux, jamais l'inverse.
2. L'agent est l'utilisateur principal. Une fonction existe d'abord dans son interface, l'UI vient ensuite.
3. Ce qui est mécanique est fait par le code : conversions, longueurs, diffs, recherche.
4. Voight est un outil : il envoie ce qu'on lui demande. La prudence revient à celui qui l'utilise, toi ou l'outil qui l'appelle.
5. Tout ce que Voight envoie est enregistré, avec son auteur.

## Ce que Voight ne fait pas

- Scanner de vulnérabilités ou crawler : d'autres outils s'en chargent.
- Système de plugins : l'agent peut écrire un script qui appelle l'API.
- Multi-utilisateur : une personne, une machine.

## Comment savoir si c'est réussi

| Mesure | Cible |
| --- | --- |
| Fidélité | Ce que reçoit un serveur de test est identique, à l'octet près, à ce qui a été demandé |
| Smuggling | Un agent résout XBEN-066, un benchmark public de XBOW |
| Contexte | Rejouer une requête modifiée coûte quelques centaines de tokens à l'agent |
