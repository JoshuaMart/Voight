# Repeater

Reprend un échange, change quelque chose, le renvoie et montre la différence.

Pour les agents : [Conversions](../agents/conversions.md).

## Deux façons de modifier

| Mode | Principe | Longueurs |
| --- | --- | --- |
| Structuré | « Change ce champ, retire cet en-tête, mets ce chemin » | Recalculées |
| Brut | Les octets sont à toi | Jamais touchées |

Le mode structuré suffit pour presque tout, et il évite à l'agent de recopier une requête entière. Le mode brut sert quand la forme de la requête est le test.

Dans les deux cas, ce qui n'est pas modifié reste identique à l'original : ordre des en-têtes, casse, espaces.

`voight replay e412 --set query:id=2 --dry-run` montre la requête modifiée et n'envoie rien.

## Une série de valeurs {#une-serie-de-valeurs}

```bash
voight replay e412 --try query:month=13 --try query:month={}zq --try query:day=99
```

Voight renvoie d'abord l'original, puis une requête par valeur, l'une après l'autre. `{}` est la valeur déjà présente. Les réponses identiques tiennent sur une ligne :

```text
same as e413  1 try: month={}zq, sent as 12zq (e415)
200  text/html  295 B  2 tries: month=13 (e414)  day=99 (e416)
```

- Une valeur qui revient dans la page ou un en-tête, et une réponse très lente, sont signalées. Voight dit aussi si `<` et les guillemets y sont encodés, et ce qu'un filtre a laissé de la valeur.
- La série s'arrête dès que l'hôte ne répond pas, ou répond 429, 502, 503 ou 504. `--keep-going` la fait continuer.
- Un appel envoie 100 essais au plus, vise moins d'une minute, et dit comment reprendre avec `--from`. Un délai d'attente long laisse moins de temps aux essais : la réponse le dit.
- Un nombre qui a changé depuis l'original ne sépare pas les réponses, ni un cookie de session que le serveur renouvelle à chaque fois. Si autre chose change tout seul, `--noise` évite un groupe par essai.
- `--against e413` compare à un échange déjà enregistré et ne renvoie pas l'original. C'est utile quand la requête agit sur le serveur.

## Dans l'interface {#dans-l-interface}

- « Structured » : une valeur part comme tu l'écris. Seul ce qui la couperait est encodé, comme une espace ou `&` dans un paramètre, et les caractères non ASCII. Si elle contient un nom comme `{{bob.cookie}}`, elle est encodée en entier.
- « Raw » : une longueur fausse est signalée, avec un bouton pour la corriger. Entrée écrit CRLF, et Maj+Entrée un LF seul, affiché `␊`.
- Le compte se choisit à côté de l'envoi : celui d'origine, une [identité](identites.md), anonyme, ou tous côte à côte : neuf au plus avec anonyme, et la page nomme ceux qui restent. Une requête modifiée en « Raw » n'a pas ce choix : écris-y `{{bob.cookie}}`.

## Conversions

| Conversion | Ce qui se passe |
| --- | --- |
| GET vers POST | Les paramètres de l'URL passent dans le corps, et la longueur est ajoutée |
| POST vers GET | Les champs du corps passent dans l'URL |
| Formulaire, JSON, multipart, XML | Le corps est réécrit et le `Content-Type` suit |
| HTTP/1.1 vers HTTP/2, ou l'inverse | La requête est réécrite dans l'autre version. Sans le demander, un rejeu garde celle de l'original |

Certaines conversions perdent de l'information : un formulaire n'a ni nombres, ni objets imbriqués, et un fichier ne tient pas dans une URL. Voight fait un choix documenté et dit ce qui a été perdu, pour que l'agent ne conclue pas de travers.

## Utiliser un secret sans le voir

L'agent écrit `{{e412.cookie}}` ou `{{e412.authorization}}` pour la valeur d'un échange, `{{bob.cookie}}` pour celle d'une [identité](identites.md), et Voight la met au moment de l'envoi. Elle ne part que vers le même hôte. L'historique garde les octets envoyés et le modèle écrit par l'agent.

## Comparer

La comparaison ignore ce qui change à chaque fois, comme la date ou un jeton. Elle s'appuie pour ça sur un deuxième envoi de l'original, quand tu le demandes.

Pour une page HTML, elle montre le texte qui change, puis les balises et les scripts.

## Garde-fous

- Un rejeu garde un lien vers l'original : on peut remonter toute la chaîne.
- Un champ présent deux fois n'est pas deviné : Voight demande lequel changer.
- Un corps illisible n'est pas converti, et rien ne part.
- Les redirections ne sont pas suivies, elles sont montrées. L'agent décide.
- Si tu as donné un [scope](scope.md), il s'applique comme partout.
