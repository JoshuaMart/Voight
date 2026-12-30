# Décisions

Une décision ne change pas sans ton accord. Une question encore ouverte est dans [À trancher](a-trancher.md).

| Décision | Raison | Détail |
| --- | --- | --- |
| Partir de zéro | hetty et mitmproxy réécrivent une partie des requêtes ; yorishiro-proxy est trop lourd pour le besoin | |
| Backend en Go | Ta préférence, et le moteur devient importable par d'autres projets Go | |
| L'agent d'abord, l'UI ensuite | C'est ce qui manque à Burp et Caido | |
| Fonctionne sans écran, avec une interface web | Utilisable par un agent seul, lisible par toi | |
| OOB avec Hookd | Il existe déjà et il est à toi | |
| Pas de version provisoire : chaque étape livre du code propre, robuste et prêt pour la production | Une base jetable coûte deux fois | |
| Voight n'est pas un garde-fou : il ne bloque ni une technique, ni un contenu | C'est un outil. Les règles de prudence sont celles de l'appelant | |
| Le scope est facultatif, avec des hôtes autorisés et exclus, comme dans Burp | Il sert à trier, pas à protéger. Le trafic du navigateur hors scope passe sans être enregistré, et Voight le signale | |
| L'agent peut tout faire, y compris changer le scope, le débit et les identités | Pas de droits à gérer. Les jetons servent à savoir qui a envoyé quoi | |
| Cookies et `Authorization` sont masqués dès que l'agent a accès à Voight | Il s'en sert sans les lire, même avant qu'une identité existe | |
| Tu peux laisser un agent lire les secrets en clair. Lui ne peut pas se l'accorder par les outils de Voight. Avec un terminal, il le pourrait | Décoder un JWT ou repérer un cookie prévisible demande de le lire. Par défaut ils restent masqués : ce que l'agent lit part chez le fournisseur du modèle, et une page peut lui demander de les envoyer | [Identités](briques/identites.md#un-agent-en-clair) |
| Un mot courant ou un petit nombre dans un cookie, comme `theme=default` ou `uid=100002`, n'est masqué que dans les en-têtes de cookies | Sinon il disparaît des pages et des adresses, alors que l'agent a besoin de l'identifiant pour tester l'accès. Un code court dans un cookie au nom banal reste lisible ailleurs | [Identités](briques/identites.md#ce-que-voit-l-agent) |
| Un jeton CSRF reste lisible dans une page, tant qu'une identité ne le déclare pas | Sans la session, qui est masquée, il ne sert à rien. Le cacher empêcherait l'agent d'envoyer un formulaire | [Identités](briques/identites.md#ce-que-voit-l-agent) |
| Voight lit les liens d'une page déjà reçue, et n'en demande aucun | Ce n'est pas un crawler : l'agent ou toi choisissez quoi demander | [Sitemap](briques/sitemap.md#ce-que-les-pages-citent) |
| Dans le JavaScript, une recherche simple et intégrée, sans analyse du code | Sur les scripts d'un vrai programme, elle trouve plus d'adresses qu'un outil d'analyse, en une fraction de seconde. Elle ne dit pas ce qu'un appel envoie : un outil à part peut le faire | [Sitemap](briques/sitemap.md#ce-que-les-pages-citent) |
| Voight peut s'arrêter sur un hôte qui échoue plusieurs fois de suite, si tu donnes le nombre. Rien par défaut | Dans une série, l'agent ne voit le premier refus qu'après avoir envoyé les suivants. C'est un frein que tu règles, comme le débit, pas un jugement sur la requête | [Scope](briques/scope.md#reglages) |
| Une autre valeur envoyée sans rejeu compte comme un essai, sauf dans le chemin | L'agent teste aussi avec de simples envois. Mais aller de `/orders/1` à `/orders/2` peut n'être qu'une visite | [Sitemap](briques/sitemap.md) |
| Le moteur est une bibliothèque publique, sans dépendance au reste | Un autre programme peut l'importer sans le proxy, la base ou l'UI, et garder ses propres règles | [Moteur brut](briques/moteur.md) |
| Une requête faite à partir d'une simple adresse reçoit les en-têtes de Chrome (`User-Agent`, `Accept`, `Accept-Encoding`, `Accept-Language`), que le projet peut changer ou enlever. Une requête brute, un rejeu et une séquence n'en reçoivent aucun | Avec `Host` seul, un vrai site a refusé une page qu'il donne à tout le monde. L'historique montre la requête telle qu'elle est partie | [Moteur brut](briques/moteur.md#ce-qui-se-regle) |
| Aucune correction silencieuse d'une requête brute | Une correction invisible fausse le test | [Moteur brut](briques/moteur.md) |
| Tout ce que Voight envoie de lui-même est une séquence ; une requête simple en est une à deux étapes, envoyer puis lire | Smuggling et race conditions utilisent le même mécanisme | [Moteur brut](briques/moteur.md) |
| Une dizaine d'outils pour l'agent, des réponses résumées | Le contexte du LLM est la ressource rare | [Interface agent](briques/interface-agent.md) |
| Pas d'interception bloquante pour l'agent, des règles à la place | Une requête bloquée fige le navigateur et l'agent | [Live proxy](briques/proxy.md) |
| Un fichier SQLite par projet | Rien à installer, facile à archiver ou supprimer | [Historique](briques/historique.md) |
| Les secrets d'une identité sont masqués dans ce que lit l'agent, sauf un agent en clair | Il s'en sert sans pouvoir les divulguer | [Identités](briques/identites.md) |
| HTTP/3 est exclu | Un proxy classique ne le voit pas, et peu de tests en ont besoin | [Live proxy](briques/proxy.md) |
| Voight ouvre un seul projet à la fois | Plus simple, et on change de projet quand on veut | [Historique](briques/historique.md#projets) |
| Interface web en SvelteKit, compilée en fichiers statiques | Le binaire Go la sert telle quelle, sans serveur Node | [Interface web](briques/ui.md) |
| Composants de l'interface : shadcn-svelte, copiés dans le dépôt | Menus, onglets et clavier déjà au point, et leur code reste modifiable | [Interface web](briques/ui.md) |
| L'interface est en anglais | Ton choix. Cette documentation reste en français | |
| Essayer une série de valeurs est une option du rejeu, dès la version 1. La série s'arrête à la première absence de réponse, ou à un 429, 502, 503 ou 504, sauf demande contraire | Sur un vrai programme, la moitié des requêtes changeaient un seul paramètre, et l'agent écrivait son propre script. Un hôte en difficulté ne doit pas recevoir la suite | [Repeater](briques/repeater.md#une-serie-de-valeurs) |
| Projet public, sous licence MIT | Ton choix | |
| Un corps est gardé en entier jusqu'à 10 Mo, puis coupé et signalé | Assez pour une page ou un script, sans remplir le disque | [Historique](briques/historique.md) |
| Imiter l'empreinte TLS d'un navigateur sera une option, ajoutée si un WAF bloque | Inutile tant que rien ne bloque | |
