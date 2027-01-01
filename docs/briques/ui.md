# Interface web

Ta fenêtre sur le travail de l'agent, et ton poste de commande. Le binaire de Voight la sert à ton navigateur.

Pour les agents : [Web interface](../agents/web.md).

## L'ouvrir

`voight ui`, pendant que `voight serve` tourne. Ensuite, l'adresse seule suffit : ton navigateur garde l'accès.

## Les écrans

| Écran | Contenu |
| --- | --- |
| Historique | Le trafic en direct, filtrable par auteur, hôte, statut ou texte |
| Requêtes retenues | Ce que le navigateur envoie, arrêté avant la cible |
| Repeater | Requête et réponse côte à côte, en onglets, modes structuré et brut, conversions, diff |
| Séquences | Pour chacune, ses étapes et ses réponses sur une même frise. Celles d'une course se comparent d'un coup d'œil |
| Sitemap | Les [routes](sitemap.md), qui les a appelées, et ce qui reste à essayer |
| Agents | Ce que fait chaque agent en ce moment, et tout ce qu'il a demandé |
| Réglages | Scope, débit, comptes, règles et certificat du proxy, état de Hookd, derniers changements |

## La barre latérale

Le projet, les écrans, et ce que fait chaque agent. En bas, l'adresse du proxy, en rouge si l'enregistrement s'arrête ou si Voight ne répond plus. Elle se replie en icônes, et le logo la rouvre.

## L'historique

Un rejeu dit ce qu'il a changé, par exemple `path → 1040`. Une séquence est repliée en une ligne. Un clic ouvre l'échange : « Pretty » indente le JSON sans toucher aux valeurs, « Raw » montre les octets reçus.

| Touche | Effet |
| --- | --- |
| Flèches haut et bas | Échange voisin |
| Espace | Agrandir ou réduire l'échange |
| Échap | Le fermer |
| `/` | Chercher dans les octets |
| ⌘K ou Ctrl+K | Aller à un échange, chercher, changer de projet |

## Le repeater {#le-repeater}

« Open in Repeater », ou `r`, ouvre l'échange dans un onglet. Tu modifies la requête champ par champ ou en [octets bruts](repeater.md#dans-l-interface). ⌘Entrée ou Ctrl+Entrée envoie. Une modification refusée arrête l'envoi une fois.

Les onglets restent quand tu recharges la page, pas quand tu la fermes.

## Les requêtes retenues {#les-requetes-retenues}

« Hold requests » arrête les requêtes du navigateur selon leur méthode, leur hôte ou leur chemin. Tu envoies chacune modifiée ou telle quelle. Passé le délai, ou si tu fermes ou recharges la page, elle part telle quelle.

Pour changer une réponse, ajoute une [règle](proxy.md#modifier-le-trafic).

## Le suivi d'un agent

Chaque agent a sa page : l'appel en cours, puis les autres, avec la raison des échecs et les callbacks à leur heure.

## Les réglages {#les-reglages}

Un champ est enregistré avec Entrée ou quand tu le quittes. Échap rend sa valeur.

Dans l'historique, « Save its account » crée une [identité](identites.md) à partir d'un échange : tu coches ce qui prouve la connexion.

Une règle modifiée prend un nouveau numéro et passe après les autres. L'adresse et la clé de Hookd se donnent [dans un terminal](oob.md#donner-ton-serveur).

## Principes

- Elle utilise la même API que l'agent. Une seule fonction n'est qu'à toi : retenir les requêtes du navigateur.
- Les écrans de données prennent toute la largeur, sans cartes ni encarts.
- Des gris, des angles droits, et peu de couleurs : chacune a un sens.
- Une maquette est validée avant le code.

| Couleur | Sens |
| --- | --- |
| Vert d'eau | Où tu es, ce qui se lance, un agent au travail, le proxy qui écoute |
| Sable | Un texte dans un JSON, et ce qu'un rejeu a changé |
| Ambre | Retenu, ou à regarder |
| Rouge | Pas parti, ou en panne |
| Violet | Un callback |

Le statut d'une réponse a ses propres couleurs :

| Statut | Couleur |
| --- | --- |
| 2xx | Vert |
| 3xx | Bleu |
| 401, 403 et 5xx | Rouge |
| 404 et les autres 4xx | Ambre |

## Garde-fous

| Règle | Raison |
| --- | --- |
| Accessible depuis ta machine seulement, avec un jeton | Un site malveillant ouvert dans ton navigateur ne doit pas pouvoir la piloter |
| Le HTML d'une cible n'est jamais exécuté | Il s'affiche en texte |
| Un corps très long est coupé à l'écran, et c'est signalé | La page resterait bloquée |
| Tes secrets y sont lisibles | C'est ta vue, pas celle de l'agent. Attention à un partage d'écran |
