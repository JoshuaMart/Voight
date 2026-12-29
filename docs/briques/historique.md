# Historique

Garde tout ce qui est passé par Voight, octets compris, et permet de le retrouver vite.

Pour les agents : [Store](../agents/store.md).

## Ce qui est gardé

| Élément | Détail |
| --- | --- |
| Octets | Ce qui est parti et ce qui est revenu, exactement comme sur le réseau. En HTTP/2, les champs et le corps |
| Messages WebSocket | Chacun avec son sens et son heure |
| Vue lisible | Méthode, URL, en-têtes, corps décompressé. Recalculable à tout moment |
| Auteur | Toi, un agent nommé, ou le proxy |
| Origine | L'échange de départ quand c'est un rejeu, avec les différences |
| Temps | Connexion, premier octet, fin. Une liste donne le premier octet, et la fin quand elle vient bien plus tard |
| Refus | Les envois hors scope, si tu en as donné un, avec la raison |
| Réglages | Les changements de scope, de débit, d'identités et de règles, avec leur auteur |
| Notes | Une étiquette ou un commentaire, de toi ou de l'agent |
| Appels des agents | Ce que chaque agent a demandé, lectures et échecs compris. Pas les tiens |

Chaque échange a un identifiant court, par exemple `e412`. C'est ce que l'agent cite, et ce que tu tapes pour le retrouver. Une séquence en a un aussi, comme `s7` : elle montre ses étapes et ses échanges. `voight sequences` liste celles qui ont plusieurs connexions, ou plus d'étapes qu'un envoi et sa lecture.

Un envoi est enregistré avant de partir. Si Voight est coupé en pleine séquence, l'historique garde ce qui est parti, ce qui est revenu, et signale ce qui est peut-être parti.

Un échange HTTP/2 est marqué comme tel. Cette version n'a pas de forme texte : Voight montre ses champs, un par ligne, sous une première ligne `HTTP/2`.

Si le navigateur part avant la fin d'une réponse, l'échange est marqué « given up by the browser », même quand le serveur répond ensuite : cette réponse n'a servi à personne.

Si le disque est plein, rien de nouveau ne part, sauf le trafic du [navigateur](proxy.md#garde-fous). Les résultats d'une séquence déjà partie restent en mémoire, l'historique le dit, et ils sont écrits dès qu'il y a de la place. Tu ne peux pas changer de projet avant. Si tu arrêtes Voight sans faire de place, il dit ce qui est perdu.

## Rechercher

Par hôte, chemin, méthode, statut, version HTTP, type, taille, auteur, identité, étiquette, ou texte présent dans la requête, la réponse, un message WebSocket, ou ce que la cible a envoyé en trop. L'agent et l'UI utilisent la même recherche. Le texte est cherché dans les corps décompressés, sans tenir compte des majuscules, sauf si tu le demandes.

L'auteur est qui a envoyé la requête : toi, ton navigateur ou un agent. L'identité est le compte dont elle porte les secrets : `voight search --as bob` trouve toutes les requêtes de bob, ton navigateur compris. `anonymous` et `undeclared` ont le même sens que dans le [sitemap](sitemap.md#demander-ce-qui-reste).

## Projets

Un projet est un fichier unique sur ton disque. Voight en ouvre un seul à la fois.

Pour copier un projet ouvert, utilise `voight projects export COPIE.db`. Ses derniers échanges sont dans un fichier voisin, `-wal` : une copie du seul fichier `.db` les perdrait, et peut même être vide. Une fois Voight arrêté, tu peux copier ou archiver le fichier.

`voight projects delete NOM` supprime un projet sans retour possible : ses échanges, ses réglages et ses comptes. Voight refuse de supprimer le projet ouvert : ouvres-en ou crées-en un autre d'abord. Un agent ne peut pas le faire, car l'historique est la preuve de ce qu'il a envoyé.

L'export au format HAR (`voight projects export FICHIER --har`) ouvre des échanges dans un autre outil. Il accepte les mêmes filtres que la recherche. Ce format décrit des échanges bien formés : Voight dit ce qui manque au fichier, et le note sur chaque échange. Le fichier contient des secrets en clair, et n'est lisible que par toi.

## Garde-fous

| Règle | Raison |
| --- | --- |
| Un échange enregistré n'est jamais modifié | C'est une preuve. Une modification crée un nouvel échange |
| Un corps de plus de 10 Mo est coupé, et c'est signalé | Une vidéo ne doit pas remplir le disque |
| Le fichier contient des secrets en clair | Il le faut pour rejouer. Ne le partage pas tel quel |
