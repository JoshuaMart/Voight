# Interface web

Ta fenêtre sur le travail de l'agent, et ton poste de commande quand tu reprends la main. Elle est servie par le binaire de Voight, dans ton navigateur.

Pour les agents : [Structure](../agents/structure.md#web-interface).

## Les écrans

| Écran | Contenu |
| --- | --- |
| Historique | Le trafic en direct, filtrable par auteur, hôte, statut ou texte |
| Repeater | Requête et réponse côte à côte, modes structuré et brut, conversions, diff |
| Séquences | Les étapes, puis une frise de ce qui est parti et revenu |
| Sitemap | Les routes et leur couverture |
| Agent | Ce que fait l'agent en ce moment, ses notes, ses refus |
| Réglages | Scope, débit, identités, règles, certificat, Hookd |

Sur chaque échange, on voit qui l'a envoyé. Un clic ouvre dans le repeater une requête de l'agent, et tu continues à partir de là.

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
