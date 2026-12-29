# Scope et débit

Dit à Voight quels hôtes t'intéressent, comme le scope de Burp. C'est facultatif : sans scope, tout passe et tout est enregistré.

Pour les agents : [Scope](../agents/scope.md).

## Comment ça marche

Un scope est une liste d'hôtes autorisés et une liste d'hôtes exclus. Tu le donnes au lancement, ou à tout moment dans l'UI ou la CLI. L'agent peut le changer aussi. Il est gardé dans le projet, d'un lancement à l'autre.

| Scope donné | Hôtes dans le scope |
| --- | --- |
| Rien | Tous |
| Des hôtes autorisés | Ceux-là seulement |
| Des hôtes exclus | Tous sauf ceux-là |
| Les deux | Les autorisés, moins les exclus |

| Trafic | Dans le scope | Hors scope |
| --- | --- | --- |
| Envoyé par l'agent, la CLI ou le repeater | Part, enregistré | Refusé, avec la raison |
| Navigateur à travers le proxy | Déchiffré et enregistré | Passe sans être déchiffré ni enregistré |

Quand du trafic du navigateur est ignoré, les réglages de l'UI et `voight proxy` listent les hôtes, pour les ajouter. Un changement de scope vaut pour les nouvelles connexions : relance le navigateur s'il en garde d'anciennes, Voight te dit combien.

## Réglages

| Réglage | Par défaut |
| --- | --- |
| Hôtes autorisés | Aucun, donc tous. Un nom exact, ou `*.domaine` pour ses sous-domaines |
| Hôtes exclus | Aucun |
| Débit par hôte | Illimité. S'applique aux envois de l'agent, de la CLI et du repeater, jamais au navigateur |
| Arrêt après des échecs | Jamais. Avec 2, Voight n'envoie plus rien à un hôte qui a échoué deux fois de suite |

Un échec est une connexion impossible, une absence de réponse, ou une réponse 429, 502, 503 ou 504. Une erreur 500 ne compte pas : une valeur de test en provoque souvent une, sur un site qui va bien. Une réponse normale, même un 404, remet le compte à zéro. La réponse qui arrête un hôte le dit, et celle d'avant prévient. Pour reprendre, redonne le nombre : `voight configure --stop-after 2`. L'agent peut le faire aussi, mais Voight lui dit que c'est à toi de décider. Le navigateur n'est ni compté, ni arrêté.

## Ce que Voight ne juge pas

Voight est un outil : il envoie ce qu'on lui demande. Il ne regarde que l'hôte auquel il se connecte. Il ne bloque ni le request smuggling, ni un en-tête `Host` différent, ni une adresse interne, ni un contenu dangereux.

La prudence revient à celui qui l'utilise.
