# Meme tags dataset

The tag vocabulary in use in production, read from the `tag` table with
`TagService/ListTags`. Every tag is one yes/no question to the decision model,
so the description says what the tag means: the model reads it, and it decides
ambiguous cases. Names are stored lowercase. `threshold` is empty where the
global `tagging.threshold` (0.6) applies; tags that are easy to over-apply have
a higher one, rare ones a lower one.

## Topics

| name | description | threshold |
|---|---|---|
| it | about programming, software developers, IT work, servers, bugs, code or tech support |  |
| linux | about linux, arch linux, nerds related to linux |  |
| ai | about artificial intelligence, chatbots, neural networks, robots replacing people |  |
| gaming | about video games, gamers, consoles or game characters |  |
| anime | anime or manga: drawn in that style or about anime characters and fans |  |
| touhou | about touhou (とうほう) game or touhou characters |  |
| movies | references a film, TV series or their characters |  |
| politics | about politicians, elections, governments or political events | 0.7 |
| war | about war conflicts |  |
| history | about historical events, eras or historical figures |  |
| school | about school, university, students, teachers, exams or homework |  |
| job | about jobs, offices, bosses, coworkers, salaries or Mondays |  |
| job-search | about struggles at job-search process, job applications, job interviews |  |
| emigration | about emigration, expats problems |  |
| money | primary topic of media is money, prices, salaries, being broke, crypto or investing |  |
| relationships | primary topic of media is dating, couples, crushes, exes or marriage |  |
| lgbt | about lgbt persons, crossdressers, or picture of such persons or stuff related to such persons |  |
| everyday | about an everyday situation many people know from their own life | 0.7 |
| trolley-problem | about trolley problem |  |
| 4-problem | about 'private key is 4' problem or directly related to number 4 | 0.5 |

## Characters and subjects

| name | description | threshold |
|---|---|---|
| cat | a cat is shown or is the subject |  |
| dog | a dog is shown or is the subject |  |
| animals | animals other than cats and dogs are shown |  |
| furry | content related to furry topic. furry is someone who is into anthropomorphic animal characters—animals with human traits like talking, walking upright, or expressive faces |  |
| catgirl | about catgirls, contains catgirls |  |
| nya | about 'nya', everything related to 'nya', often related to anime, japan or cosplay |  |
| celebrity | a well-known real person is shown | 0.7 |
| huang | about CEO of NVIDIA Jensen Huang, Huang's spy girlfriend or jokes about spy sex or jokes about spy girlfriends or spy china girls | 0.6 |
| wojak | the drawn bald "feels guy" (wojak) or one of its variants (doomer, soyjak, NPC) | 0.8 |
| pepe | Pepe the frog or one of its variants | 0.8 |
| gachi | about gachimuchi, contains or cosplays characters of gachimuchi movies, brutal gay-like males |  |
| cartoon | a drawn cartoon or animation that is not anime |  |

## Format

| name | description | threshold |
|---|---|---|
| reaction | a reaction media, that can be used as sticker pic in conversation |  |
| comic | several panels telling a short story |  |
| screenshot | a screenshot of a chat, post, comments or an app |  |
| twitter | twitter (x) screenshots |  |
| text-only | the joke is almost all text on a plain background |  |
| old | media from 2000-2010x or earlier, often in low quality (not including movies) | 0.8 |
| russian-agitation | about army recruitment agitation or offers like 'fast well-paid job', or like 'need people for ... not assault', or like 'need people for ... (not ...)' | 0.45 |

## Mood

| name | description | threshold |
|---|---|---|
| cute | warm, kind or cute, with no mockery |  |
| sad | the mood is sad, lonely or depressing |  |
| dark-humor | jokes about death, illness, tragedy or other grim topics | 0.7 |
| cringe | awkward or embarrassing on purpose | 0.7 |

## Language

| name | description | threshold |
|---|---|---|
| lang-arabic | most part of media is in arabic language |  |
| lang-chinese | most part of media is in chinese language |  |
| lang-english | most part of media is in english language |  |
| lang-german | most part of media is in german language |  |
| lang-japanese | most part of media is in japanese language |  |
| lang-russian | most part of media is in russian language |  |
| lang-serbian | most part of media is in serbian/bosnian/croatian language |  |
| lang-spainish | most part of media is in spainish language |  |

`lang-spainish` is the tag's actual name (sic); renaming it with `TagService.UpdateTag`
rewrites the memes' tags too.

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
