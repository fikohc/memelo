# Meme tags dataset

A starting vocabulary for image tagging. Every tag is one yes/no question to
the decision model, so the description says what the tag means. The model
reads it, and it decides ambiguous cases. Names are stored lowercase.
`threshold` is left empty (global `tagging.threshold`, 0.6) except for tags
that are easy to over-apply.

## Topics

| name | description | threshold |
|---|---|---|
| it | about programming, software developers, IT work, servers, bugs, code or tech support | |
| ai | about artificial intelligence, chatbots, neural networks, generated images or robots replacing people | |
| gaming | about video games, gamers, consoles or game characters | |
| anime | anime or manga: drawn in that style or about anime characters and fans | |
| movies | references a film, TV series or their characters | |
| politics | about politicians, elections, governments or political events | 0.7 |
| school | about school, university, students, teachers, exams or homework | |
| work | about jobs, offices, bosses, coworkers, salaries or Mondays | |
| money | about money, prices, salaries, being broke, crypto or investing | |
| relationships | about dating, couples, crushes, exes or marriage | |
| family | about parents, children, siblings or relatives | |
| food | food or drinks are shown or are the topic | |
| sports | about a sport, athletes, teams or fans | |
| music | about songs, musicians, bands or listening to music | |
| science | about science, math, physics, chemistry or space | |
| history | about historical events, eras or historical figures | |
| holidays | about a holiday or season: New Year, Christmas, birthdays, summer vacation | |
| internet | about social networks, online culture, streamers, comments or memes themselves | |

## Characters and subjects

| name | description | threshold |
|---|---|---|
| cat | a cat is shown or is the subject | |
| dog | a dog is shown or is the subject | |
| animals | animals other than cats and dogs are shown | |
| kids | children or babies are shown | |
| celebrity | a well-known real person is shown | 0.7 |
| wojak | the drawn bald "feels guy" (wojak) or one of its variants (doomer, soyjak, NPC) | 0.8 |
| pepe | Pepe the frog or one of its variants | 0.8 |
| cartoon | a drawn cartoon or animation that is not anime | |

## Format

| name | description | threshold |
|---|---|---|
| reaction | a reaction image or face meant to answer something, with little or no text | |
| comic | several panels telling a short story | |
| screenshot | a screenshot of a chat, post, comments or an app | |
| text-only | the joke is almost all text on a plain background | |
| template | a known meme template (Drake, distracted boyfriend, two buttons, etc.) | 0.7 |
| photo | a real photo, not drawn | |

## Mood

| name | description | threshold |
|---|---|---|
| wholesome | warm, kind or cute, with no mockery | |
| sad | the mood is sad, lonely or depressing | |
| dark-humor | jokes about death, illness, tragedy or other grim topics | 0.7 |
| sarcasm | ironic or sarcastic: says the opposite of what it means | 0.7 |
| relatable | about an everyday situation many people know from their own life | 0.7 |
| cringe | awkward or embarrassing on purpose | 0.7 |

## Loading

Tags are created with `TagService.CreateTag`. Connect serves JSON over plain
HTTP, so `curl` is enough, e.g. against a port-forwarded storage-service:

```bash
kubectl -n memelo-test port-forward svc/storage-service 7001:7001

curl -s http://localhost:7001/proto.memelo.v1.TagService/CreateTag \
  -H 'Content-Type: application/json' \
  -d '{"name": "it", "description": "about programming, software developers, IT work, servers, bugs, code or tech support"}'

curl -s http://localhost:7001/proto.memelo.v1.TagService/CreateTag \
  -H 'Content-Type: application/json' \
  -d '{"name": "wojak", "description": "the drawn bald \"feels guy\" (wojak) or one of its variants (doomer, soyjak, NPC)", "threshold": 0.8}'

curl -s http://localhost:7001/proto.memelo.v1.TagService/ListTags \
  -H 'Content-Type: application/json' -d '{}'
```

Existing memes are tagged by a recompute with `compute_tags: true`.
