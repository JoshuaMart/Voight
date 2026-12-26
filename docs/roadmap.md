# Roadmap

Le plus difficile d'abord : si le moteur n'est pas fidèle, le reste ne sert à rien.

Les étapes 1, 2, 4, 5 et 6 sont terminées. Le code de l'étape 3 est là, et il lui reste son critère de fin : une heure de navigation, à faire par toi.

L'étape 7 est commencée. L'historique, le panneau d'un échange et le repeater sont là. Il reste le suivi de l'agent, les points d'arrêt, les séquences et les réglages.

| Étape | Contenu | Terminée quand |
| --- | --- | --- |
| 1. Moteur | Bibliothèque Go : HTTP/1.1 brut, connexion en continu, séquences | Les octets reçus par un serveur de test sont identiques à ceux demandés, et un test automatique résout XBEN-066 avec une séquence |
| 2. Socle | Démon, API locale, projets, scope facultatif, historique, recherche, et la CLI pour s'en servir | Un envoi fait en CLI se retrouve par la recherche, un envoi hors scope est refusé et enregistré, et un arrêt brutal ne perd rien |
| 3. Live proxy | HTTP/1.1 et HTTPS, WebSocket, flux continus, règles | On navigue une heure sur une vraie application sans rien casser |
| 4. Agent | MCP, repeater, conversions, diff, cookies et `Authorization` masqués | Un agent trouve et exploite une IDOR sur un labo, sans aide, sans saturer son contexte et sans voir un cookie |
| 5. HTTP/2 | Proxy et envoi HTTP/2, trames mal formées, single-packet attack | Une race condition de labo est gagnée de façon répétable |
| 6. OOB et identités | Hookd, comptes, tous leurs secrets masqués | Une SSRF aveugle est reliée à sa requête, et un échange se rejoue avec deux comptes |
| 7. Interface web | Historique, repeater, suivi de l'agent en direct, points d'arrêt | Tu suis une session d'agent et tu reprends une requête sans toucher à la CLI |
| 8. Sitemap | Routes regroupées, paramètres, couverture | L'agent sait dire ce qu'il n'a pas testé |

Chaque étape livre du code définitif, avec ses tests. L'étape 1 n'a pas de commande à elle : une commande sans scope ni historique serait à refaire à l'étape 2.

L'ordre des étapes 7 et 8 peut changer selon ce qui te manque le plus. La version 1 est prête quand les huit étapes sont terminées.

## Après la version 1 {#apres-la-version-1}

| Idée | Forme envisagée |
| --- | --- |
| Fuzzer | L'agent donne un échange, les endroits à modifier et les valeurs. Voight envoie tout, puis ne renvoie que les groupes de réponses et celles qui sortent du lot, pas une ligne par requête |
