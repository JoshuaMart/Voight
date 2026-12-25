# Sitemap

La surface connue d'une cible, calculée à partir de l'historique. Pour un LLM, c'est la réponse à « qu'est-ce qui existe, et qu'est-ce que je n'ai pas encore testé ? ».

Pour les agents : [Store](../agents/store.md#sitemap).

## Une liste de routes

Un arbre d'URL devient vite illisible. Voight regroupe les adresses qui se ressemblent :

| Vu dans le trafic | Dans le sitemap |
| --- | --- |
| `/users/12`, `/users/98` | `/users/{id}` |
| `/orders/7f3c.../items` | `/orders/{uuid}/items` |

| Pour chaque route | Exemple |
| --- | --- |
| Méthodes et types de contenu | `GET`, `POST` en JSON |
| Paramètres, et où ils se trouvent | `page` dans l'URL, `role` dans le corps |
| Identités qui l'ont appelée, et le statut obtenu | alice 200, bob 403, anonyme 401 |
| Rejeux déjà faits, et par qui | 14 par l'agent, sur `id` et `role` |
| Un échange d'exemple | `e412` |

## Ce que « testé » veut dire

Voight compte ce qui a été envoyé : quel paramètre a été modifié, combien de fois, avec quelles identités. Il ne dit pas qu'une route est sûre.

## Limites

- Il ne montre que ce qui est passé par Voight. Il ne crawle pas.
- Le regroupement peut se tromper, par exemple entre `/users/me` et `/users/12`. Tu peux séparer ou fusionner des routes à la main.
