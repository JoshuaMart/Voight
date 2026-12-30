# Moteur brut

La seule partie de Voight qui parle à une cible. Il envoie exactement les octets demandés, dans l'ordre et au rythme voulus, et raconte ce qui s'est passé.

Pour les agents : [Wire format](../agents/wire.md), [Sequences](../agents/sequences.md), [HTTP/2](../agents/http2.md).

## Pourquoi un moteur à part

Un client HTTP ordinaire corrige ce qu'on lui donne : il change la casse des en-têtes, recalcule les longueurs, refuse les requêtes ambiguës. Pour du request smuggling, c'est justement l'ambiguïté qu'on teste.

## Les séquences

Une séquence décrit une ou plusieurs connexions, et pour chacune une suite d'étapes.

| Étape | Effet |
| --- | --- |
| Envoyer | Des octets, en un bloc ou découpés avec une pause entre les morceaux |
| Lire | Un nombre de réponses, avec un délai maximum |
| Patienter | Une durée |
| Signaler, attendre un signal | Une connexion en prévient une autre |
| Se synchroniser | Chaque connexion attend les autres, puis toutes repartent ensemble |
| Fermer | La connexion |

Une requête simple tient en deux étapes : envoyer, lire. Le même mécanisme couvre les cas avancés :

| Technique | Séquence |
| --- | --- |
| Smuggling CL.TE ou TE.CL | Une connexion pour l'attaque, une autre pour la requête « victime » |
| Détection par délai | Envoyer une requête incomplète, lire, mesurer l'attente |
| Race condition HTTP/1.1 | Plusieurs connexions, dernier octet retenu, puis envoyé partout en même temps |
| Race condition HTTP/2 | Une connexion, toutes les fins de requête dans un seul paquet |

En HTTP/2, une étape ouvre une requête et peut retenir sa fin, une autre libère toutes les fins retenues, une troisième envoie des trames mal formées. Voight dit si les fins n'ont pas tenu dans un seul paquet, ou si la cible a répondu avant elles : la course n'a alors rien prouvé.

Le [live proxy](proxy.md) utilise le même moteur, mais en continu : il ne connaît pas à l'avance ce que le navigateur va envoyer.

## Ce qui se règle {#ce-qui-se-regle}

| Réglage | Par défaut |
| --- | --- |
| Envoi simple ou rejeu | 10 secondes pour ouvrir la connexion, puis 10 pour la réponse, et Voight rend ce qu'il a reçu. `--timeout` change les deux, avec au moins une seconde pour l'ouverture |
| En-têtes d'une simple adresse | Quatre de ceux de Chrome : `User-Agent`, `Accept`, `Accept-Encoding`, `Accept-Language`. Un en-tête que tu donnes remplace le sien. Une requête brute, un rejeu et une séquence n'en reçoivent aucun |
| Lecture ou attente dans une séquence | Le délai de la séquence |
| Séquence entière, ouverture comprise | 30 secondes |
| Octets gardés par connexion | 64 Mo, puis la lecture s'arrête et le dit |
| En-têtes détaillés | 2 000 par message. Le reste est compté, et ses octets sont gardés |
| TLS | Tout est accepté, même un certificat invalide. Il est dans le résultat |

Les en-têtes se changent par projet, dans les réglages ou avec `voight configure --header default --header 'User-Agent: moi'`. La liste donnée remplace l'autre, `default` y reprend ceux de Chrome, et `--header ''` les enlève tous. `Cookie` et `Authorization` y sont refusés : c'est le rôle d'une [identité](identites.md).

Voight n'imite pas pour autant Chrome : la connexion chiffrée garde sa propre empreinte.

## Ce qu'il renvoie

- Chaque réponse, avec son heure d'arrivée.
- Les octets reçus en trop, qui sont souvent l'indice d'un smuggling.
- La fin de la connexion : fermée, coupée ou délai dépassé. Un délai dépassé est un résultat, pas une erreur. La réponse dit combien de temps Voight a attendu et en combien de temps la connexion s'est ouverte : une page lente ne se confond plus avec un hôte qui ne laisse rien passer.
- L'association entre requête et réponse, signalée quand elle n'est pas sûre.
- Des remarques sur la requête, par exemple « saut de ligne sans `\r` » ou « longueur annoncée différente du corps ».

## Garde-fous

| Règle | Raison |
| --- | --- |
| Une course HTTP/2 est refusée si la cible n'accepte pas autant de requêtes à la fois | Une partie serait rejetée sans que tu le saches |
| Rien n'est corrigé en silence | Tu sais toujours ce qui est parti |
| Aucun renvoi automatique | Un doublon fausse un test, et peut agir deux fois sur la cible |
| Les connexions ne sont pas partagées entre séquences | Un test ne pollue pas le suivant |

Le smuggling peut atteindre d'autres utilisateurs de la cible. C'est à toi, ou à l'outil appelant, d'en décider.
