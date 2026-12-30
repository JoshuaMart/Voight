# Sitemap

La surface connue d'une cible, calculée à partir de l'historique. Pour un LLM, c'est la réponse à « qu'est-ce qui existe, et qu'est-ce que je n'ai pas encore testé ? ».

Pour les agents : [Sitemap](../agents/sitemap.md).

## Une liste de routes

Un arbre d'URL devient vite illisible. Voight regroupe les adresses qui se ressemblent :

| Vu dans le trafic | Dans le sitemap |
| --- | --- |
| `/users/12`, `/users/98` | `/users/{id}` |
| `/orders/7f3c.../items` | `/orders/{uuid}/items` |
| 40 articles ou plus sous `/blog/` | `/blog/{slug}` |

En cas de doute, il sépare : une route regroupée à tort semblerait testée alors qu'une de ses adresses ne l'a jamais été.

| Pour chaque route | Exemple |
| --- | --- |
| Méthodes et types de contenu | `GET`, `POST` en JSON |
| Paramètres, et où ils se trouvent | `page` dans l'URL, `role` dans le corps |
| Identités qui l'ont appelée, et le statut obtenu | alice 200, bob 403, anonyme 401 |
| Rejeux déjà faits, et par qui | 14 par l'agent, sur `id` et `role` |
| Un échange d'exemple | `e412` |

## Ce que « testé » veut dire

Un paramètre est essayé quand un rejeu a envoyé une autre valeur que l'original, ou quand une requête écrite à la main en a envoyé une autre que la première connue. Cette deuxième règle ne vaut pas pour un identifiant du chemin : passer d'une page à l'autre n'est pas un test. Voight compte ces essais par paramètre et par identité. Il ne dit pas qu'une route est sûre.

Une requête qui n'est pas partie ne compte pas : refusée par le scope, ou cible injoignable. Une requête écrite à la main non plus, puisqu'elle n'a pas d'original. Elle est signalée à part.

Un chemin ou une méthode que seuls des essais ont inventés, et qui n'a répondu que 404 ou 405, est mis à part, tout comme une page « introuvable » qui répond 200 : il ne compte pas dans ce qui reste à tester. Il revient dans la liste dès que quelque chose y répond.

Une route qui renvoie toujours vers un autre hôte est signalée avec le nom de cet hôte : c'est une page de connexion, ou un site qui a déménagé.

Une route que seuls des essais ont trouvée, et qui n'a donné qu'un succès sans contenu, est notée `EMPTY` : certains serveurs répondent ainsi à n'importe quelle adresse. Elle reste dans la liste, car un programme à qui il manque un paramètre peut répondre pareil.

Les styles, scripts, images et polices sont aussi mis à part, sauf si on filtre par chemin ou par type.

## Demander ce qui reste

| Question | Commande |
| --- | --- |
| Quelles routes n'ont aucun rejeu ? | `voight sitemap --not-tried route` |
| Où reste-t-il un paramètre jamais modifié ? | `voight sitemap --not-tried parameter` |
| Quelles routes une identité n'a-t-elle jamais appelées ? | `voight sitemap --not-tried identity` |
| Qu'est-ce que bob n'a pas essayé ? | `voight sitemap --not-tried parameter --as bob` |
| Qu'est-ce que les essais ont cherché sans rien trouver ? | `voight sitemap --probed` |
| Qu'est-ce que les pages de cet hôte citent, et que personne n'a demandé ? | `voight sitemap --named --host lab.test` |
| Que sait-on de la route de `e412` ? | `voight sitemap e412` |

L'agent pose les mêmes questions avec son outil. Dans l'[interface](ui.md), l'écran « Sitemap » mène d'une route à ses échanges et au repeater.

Une requête signée par un compte que tu n'as pas déclaré est notée `undeclared`. Déclare l'[identité](identites.md), et tout l'historique est recalculé. Une identité est reconnue à sa session ou à sa clé quand elle en a une, pas à un cookie ordinaire comme la langue.

Un cookie de mesure d'audience, de Google Analytics ou de Parsely, ne compte pas comme une session.

## Ce que les pages citent

`voight read e12 --links` liste les liens et les formulaires d'une page HTML, avec leurs champs. `NEVER` marque ce que personne n'a encore demandé, et ces adresses viennent en premier. Une route déjà vue est signalée aussi quand le lien a un paramètre qu'elle n'a jamais reçu.

Voight cherche aussi dans le JavaScript, celui de la page ou un fichier à part. Ces adresses sont listées séparément, car elles sont seulement probables. La méthode est donnée quand elle est écrite, comme `POST /login`. `...` remplace ce que le script ajoute. Le début est donné quand le script le garde dans une variable, et tous les paramètres sont là, comme dans `/api/fichiers/.../...?produit=...`. Quand un script complète une adresse connue, comme `PAGE + "&c=liste"`, Voight compare aussi les valeurs : une page déjà vue avec un autre `c` ne cache pas celle-là.

`voight sitemap --named` fait le même travail pour toutes les pages d'un hôte à la fois. Les formulaires et les programmes viennent d'abord, puis les liens morts, puis les fichiers, regroupés par dossier. Un lien mort compte : il montre qu'il y avait peut-être un programme. Pour les autres hôtes du scope, Voight montre seulement quelques programmes : un serveur de test a souvent les mêmes que le vrai.

Une adresse interne, comme `http://localhost:3002/api/images`, est listée même hors du scope : son auteur l'a oubliée, et le même chemin existe souvent sur le site. Hors du scope, rien ne part vers elle.

Les liens d'une réponse XML, comme un `sitemap.xml` ou la description d'un service de cartes, et ceux d'un texte Markdown sont lus aussi. Dans une réponse JSON, Voight lit les adresses qu'elle contient : une configuration ou la description d'une API en a souvent.

Voight n'envoie rien pour ça : il lit les réponses déjà enregistrées.

## Corriger une route

`voight sitemap merge e12 e15` réunit deux routes. `voight sitemap split e12` donne sa propre route à une adresse, et `--all` en donne une à chacune. `voight sitemap undo e12` annule.

Une correction reste après un redémarrage, dans l'export de ton projet et avec le trafic suivant. L'agent peut en faire aussi. Les réglages gardent leur auteur.

## Limites

- La liste des routes ne montre que ce qui est passé par Voight. Il ne crawle pas.
- Un en-tête ou un cookie modifié est listé avec les rejeux, pas comme un paramètre.
- L'export d'un agent n'a pas les corrections : une adresse peut contenir un secret.
