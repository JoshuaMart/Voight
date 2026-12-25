# OOB avec Hookd

Détecte les failles qui ne se voient pas dans la réponse (SSRF aveugle, XXE, injection de commande) grâce à un callback vers [Hookd](https://github.com/JoshuaMart/Hookd).

Pour les agents : [Out-of-band](../agents/oob.md).

## Comment ça marche

```mermaid
sequenceDiagram
  participant A as Agent
  participant V as Voight
  participant C as Cible
  participant H as Hookd
  A->>V: Rejoue e412 avec un hook dans "url"
  V->>H: Crée un hook
  V->>C: Requête avec l'adresse du hook
  C->>H: Requête DNS ou HTTP
  A->>V: Attends un callback
  V->>H: Lit les interactions
  V-->>A: e413 a déclenché un callback DNS
```

Chaque requête reçoit son propre hook. Un callback désigne donc une seule requête, même s'il arrive des heures plus tard.

L'agent écrit `{{oob}}` à l'endroit voulu. Voight crée le hook, met l'adresse et garde le lien.

## Réglages

| Réglage | Par défaut |
| --- | --- |
| Adresse et clé de Hookd | Aucune. Sans elles, l'OOB est désactivé et l'agent sait pourquoi |
| Attente d'un callback | 30 secondes par appel |
| Durée de vie d'un hook | Celle de Hookd, 24 heures. Plus longue sur demande |

## Lire un callback

| Reçu | Ce que ça veut dire |
| --- | --- |
| DNS seul | Le nom a été résolu. Un antivirus ou un proxy peut l'avoir fait : c'est un indice, pas une preuve |
| HTTP | La requête est sortie. L'adresse IP source aide à savoir de qui elle vient |
| SMTP | Un e-mail est parti vers l'adresse du hook |

## Garde-fous

- Un callback est enregistré dans le projet avant d'être effacé de Hookd : une coupure ne perd rien.
- La clé de Hookd n'est jamais montrée à l'agent.
