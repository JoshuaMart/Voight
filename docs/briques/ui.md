# Interface web

Ta fenêtre sur le travail de l'agent, et ton poste de commande quand tu reprends la main. Elle est servie par le binaire de Voight, dans ton navigateur.

Pour les agents : [Web interface](../agents/web.md).

## L'ouvrir

`voight ui`, pendant que `voight serve` tourne. Ton navigateur garde l'accès : ensuite, l'adresse seule suffit. S'il le perd, la page te dit de relancer la commande.

## Les écrans

| Écran | Contenu |
| --- | --- |
| Historique | Le trafic en direct, filtrable par auteur, hôte, statut ou texte |
| Repeater | Requête et réponse côte à côte, en onglets, modes structuré et brut, conversions, diff |
| Séquences | Les étapes, puis une frise de ce qui est parti et revenu |
| Sitemap | Les routes et leur couverture |
| Agent | Ce que fait l'agent en ce moment, ses notes, ses refus |
| Réglages | Scope, débit, identités, règles, certificat, Hookd |

## L'historique

Une ligne par échange, avec son auteur. Un rejeu dit de quel échange il vient et ce qu'il a changé, par exemple `path → 1040`. Les échanges d'une même séquence sont repliés en une ligne.

Un clic ouvre l'échange sous la liste : requête et réponse, différences avec l'original, callbacks, messages WebSocket, notes et tags. Le mode « Pretty » indente le JSON sans toucher aux valeurs, et « Raw » montre les octets reçus.

| Touche | Effet |
| --- | --- |
| Flèches haut et bas | Échange voisin |
| Espace | Agrandir ou réduire l'échange |
| Échap | Le fermer |
| `/` | Chercher dans les octets |
| ⌘K ou Ctrl+K | Aller à un échange, chercher, changer de projet |

## Le repeater {#le-repeater}

« Open in Repeater », ou `r`, ouvre l'échange dans un onglet. Tu modifies la requête à gauche, champ par champ ou en [octets bruts](repeater.md#dans-l-interface), et tu lis le résultat à droite. ⌘Entrée ou Ctrl+Entrée envoie.

Les onglets restent quand tu recharges la page, pas quand tu fermes celle du navigateur. Les envois, eux, sont dans l'historique.

## Principes

- Elle utilise la même API que l'agent : elle n'a pas de fonction cachée.
- Les écrans de données prennent toute la largeur, sans cartes ni encarts.
- La couleur signale un état, rien d'autre.
- Une maquette est validée avant le code.

## Garde-fous

| Règle | Raison |
| --- | --- |
| Accessible depuis ta machine seulement, avec un jeton | Un site malveillant ouvert dans ton navigateur ne doit pas pouvoir la piloter |
| Le HTML d'une cible n'est jamais exécuté | Il s'affiche en texte, ou dans un cadre isolé sans script |
| Un corps très long est coupé à l'écran, et c'est signalé | La page resterait bloquée. La commande qui donne tout est indiquée |
| Tes secrets y sont lisibles | C'est ta vue, pas celle de l'agent. Attention à un partage d'écran |
