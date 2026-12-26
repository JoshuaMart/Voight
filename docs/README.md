# Documentation

Voight est un proxy HTTP offensif pensé d'abord pour être piloté par un LLM. Il intercepte, enregistre, modifie et rejoue du trafic, et il sait envoyer une requête octet par octet. Cette documentation sert de spécification.

| Partie | Pour | Contenu |
| --- | --- | --- |
| Ces pages | Toi | Ce que fait chaque brique, pourquoi, ses réglages et ses garde-fous |
| [Pour les agents](agents/README.md) | Un agent de code | Contrats, règles et pièges, en anglais |

## À lire dans l'ordre

1. [Utiliser Voight](utiliser.md) : installer, faire un premier test, et la liste des commandes.
2. [Vision](vision.md) : à quoi sert Voight, et ce qu'il ne fait pas.
3. [Architecture](architecture.md) : les morceaux et le trajet d'une requête.
4. [Décisions](decisions.md) : ce qui est acté, et pourquoi.
5. [À trancher](a-trancher.md) : les questions encore ouvertes, s'il y en a.
6. [Roadmap](roadmap.md) : l'ordre de construction, et où on en est.

## Les briques

| Brique | Rôle |
| --- | --- |
| [Moteur brut](briques/moteur.md) | Envoyer des octets exacts, en une ou plusieurs étapes, sur une ou plusieurs connexions |
| [Scope et débit](briques/scope.md) | Choisir les hôtes qui t'intéressent, et limiter le rythme si tu veux. Facultatif |
| [Live proxy](briques/proxy.md) | Voir et modifier le trafic d'un navigateur ou d'un outil |
| [Historique](briques/historique.md) | Garder chaque échange, le retrouver, savoir qui l'a envoyé |
| [Interface agent](briques/interface-agent.md) | Une dizaine d'outils pour un LLM, avec des réponses courtes |
| [Repeater](briques/repeater.md) | Rejouer, modifier et convertir une requête |
| [Identités](briques/identites.md) | Rejouer en tant qu'un compte, sans montrer ses secrets |
| [OOB avec Hookd](briques/oob.md) | Relier un callback DNS, HTTP ou SMTP à la requête qui l'a causé |
| [Sitemap](briques/sitemap.md) | La surface connue, avec ce qui a été testé ou non |
| [Interface web](briques/ui.md) | Suivre l'agent et reprendre la main |

Pour lire en local : `pnpm run docs:install` la première fois, puis `pnpm run docs:dev`. Le menu suit l'ordre des liens de cette page.
