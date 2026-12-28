# Identités

Permet de rejouer une requête « en tant que Bob » sans que l'agent manipule ni voie les secrets de Bob. C'est la base des tests de contrôle d'accès.

Pour les agents : [Identities](../agents/identities.md).

## Comment ça marche

Une identité a un nom et des éléments d'authentification : cookies, en-têtes, jetons. Un jeton est un paramètre de l'URL, d'un formulaire ou d'un JSON. Toi ou l'agent la créez à la main, ou à partir d'un échange où le compte était connecté :

```bash
voight configure --identity '{"name":"bob","from":"e12","take":["set-cookie.session"]}'
```

```bash
voight replay e412 --as bob,anonymous
```

| Action | Effet |
| --- | --- |
| Rejouer en tant que Bob | Retire l'authentification d'origine et met celle de Bob |
| Rejouer en anonyme | Retire `Authorization` et ce que tes identités déclarent. Un cookie de session non déclaré part quand même, et la réponse le dit |
| Comparer entre identités | Rejoue la même requête avec chacune, et montre les réponses côte à côte |

La dernière action est le test d'IDOR le plus courant, en un seul appel.

La réponse dit ce qui a été retiré, ajouté et gardé. Elle prévient quand un cookie gardé ressemble à une session, quand un jeton CSRF peut expliquer un refus, et quand la session semble expirée.

## Ce que voit l'agent

Un nom, jamais une valeur. Dans tout ce qu'il lit, le secret est remplacé par une étiquette comme `[secret:bob.cookie.session]`. Dans une requête, il écrit `{{bob.cookie}}` et Voight met la vraie valeur au moment de l'envoi.

Avant même que tu crées une identité, les cookies et l'en-tête `Authorization` sont masqués pour l'agent : il voit le nom du cookie, pas sa valeur. Un jeton placé ailleurs, dans un autre en-tête ou dans un corps, n'est masqué qu'une fois déclaré dans une identité, y compris dans ce qui était déjà enregistré.

Un jeton CSRF reste donc lisible dans une page : sans la session, il ne sert à rien. L'agent peut aussi l'utiliser sans le lire, avec `{{e500.field.csrf}}` : la valeur du champ `csrf` dans la page de `e500`. C'est utile quand le jeton change à chaque page.

Deux sessions différentes ont deux étiquettes, pour que l'agent les distingue. Toi, tu vois toujours tout en clair.

Un cookie n'est pas toujours un secret. Voici ce que l'agent peut lire :

| Cookie | Dans les en-têtes de cookies | Ailleurs |
| --- | --- | --- |
| Valeur de 6 à 11 caractères, seulement des lettres ou seulement des chiffres : `uid=100002` | Masqué | Lisible |
| La même, mais le nom évoque une session ou une clé : `session`, `token`, `auth` | Masqué | Masqué |
| Déclaré dans une identité, 6 caractères ou plus | Masqué | Masqué |
| Moins de 6 caractères | Lisible | Lisible |
| Tout le reste | Masqué | Masqué |

Le masquage évite les accidents. Un agent qui a un terminal sur ta machine peut lire le fichier du projet : pour qu'il ne voie rien, donne-lui seulement les outils de Voight.

## Un agent en clair

Lire un cookie sert parfois : décoder un JWT, repérer une valeur prévisible, retrouver un identifiant ailleurs. Tu peux l'autoriser pour un agent :

| Pour | Commande |
| --- | --- |
| Créer un agent en clair | `voight agents create claude --clear` |
| Passer un agent existant en clair | `voight agents unmask claude` |
| Masquer de nouveau | `voight agents mask claude` |

Le changement vaut dès l'appel suivant, sans refaire la connexion à Claude Code. Ouvre quand même une nouvelle session : c'est là que l'agent apprend ce qu'il voit.

Un agent en clair lit et exporte tout comme toi. Il peut aussi envoyer les secrets d'un site vers un autre, ce que Voight refuse à un agent masqué. Deux risques : ces valeurs partent chez le fournisseur du modèle, et une page piégée peut demander à l'agent de les envoyer ailleurs. Préfère des comptes créés pour le test.

## Garder une session vivante

Au départ, une session expirée est signalée et tu la renouvelles. Rejouer automatiquement une connexion viendra si le besoin se confirme.

## Garde-fous

| Règle | Raison |
| --- | --- |
| Une identité est liée à des hôtes | Son cookie ne doit pas partir vers un autre site. L'agent ne peut pas y mettre un autre site que celui de l'échange, sauf s'il est en clair. Toi, tu peux |
| Une identité retirée laisse ses valeurs masquées | L'historique les contient encore |
| Une copie du projet faite par toi contient ses valeurs, comme les cookies | Un rejeu en a besoin. Celle d'un agent a des étoiles à la place |
| Un secret renvoyé par la cible est masqué aussi | Une page de profil affiche parfois un jeton |
