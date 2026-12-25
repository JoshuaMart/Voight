# À trancher

Une question tranchée passe dans [Décisions](decisions.md).

| Question | Quand | Proposition |
| --- | --- | --- |
| Un cookie peut avoir pour valeur un mot courant ou un petit nombre, comme `theme=default` ou `uid=100002`. Dès 6 caractères, ce mot est masqué partout dans ce que lit l'agent, même là où il n'est pas un secret. Faut-il l'éviter ? | Quand un agent s'en trouve gêné | Ne masquer que dans l'en-tête les valeurs faites seulement de lettres ou seulement de chiffres, si elles ont moins de 12 caractères. Le risque : un code court renvoyé dans une page serait lisible |
