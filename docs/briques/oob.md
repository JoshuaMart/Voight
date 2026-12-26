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

L'agent écrit un nom à l'endroit voulu. Voight crée le hook, met l'adresse et garde le lien, jusqu'au paramètre.

| Nom | Devient |
| --- | --- |
| `{{oob}}` | Le nom d'hôte du hook |
| `{{oob.http}}`, `{{oob.https}}` | Son URL |
| `{{oob.smtp}}` | Son adresse e-mail |
| `{{oob.http.7d}}` | L'URL d'un hook qui vit 7 jours |

Rejouer la requête crée un nouveau hook.

## Donner ton serveur

```bash
voight hookd set https://hookd.example.com
```

La commande demande la clé, l'écrit dans un fichier privé du dossier de Voight et essaie le serveur. Le démon s'en sert tout de suite, sans redémarrer. `voight hookd` dit si le serveur répond, et `voight hookd remove` l'oublie. Il faut Hookd 1.5 ou plus récent.

## Réglages

| Réglage | Par défaut |
| --- | --- |
| Adresse et clé de Hookd | Aucune. Sans elles, l'OOB est désactivé et l'agent sait pourquoi |
| Attente d'un callback | 30 secondes par appel |
| Durée de vie d'un hook | Celle de Hookd, 24 heures. Plus longue sur demande |
| Lecture en arrière-plan | Toutes les 5 secondes pour un hook récent, puis toutes les 30, même après un redémarrage |

## Lire un callback

| Reçu | Ce que ça veut dire |
| --- | --- |
| DNS seul | Le nom a été résolu. Un antivirus ou un proxy peut l'avoir fait : c'est un indice, pas une preuve |
| HTTP | La requête est sortie. L'adresse IP source aide à savoir de qui elle vient |
| SMTP | Un e-mail est parti vers l'adresse du hook |

## Garde-fous

- Un callback est enregistré dans le projet avant d'être effacé de Hookd : une coupure ne perd rien.
- « Rien reçu », « Hookd ne répond pas » et « des callbacks ont été perdus » sont trois réponses différentes.
- La clé de Hookd et l'adresse de son API ne sont ni dans un projet, ni dans un journal, ni dans une réponse. Le domaine des hooks, lui, est visible : il fait partie de chaque adresse envoyée.
- La copie d'un projet garde les callbacks reçus, mais ne lit plus ses hooks : ils restent au projet d'origine.
