# memelo

A meme management system with multi-modal search. Upload images/videos via Telegram or a web app, extract text and captions with an LLM, generate semantic embeddings, and search your collection by text, fuzzy match, or meaning.

### Integrations

Telegram - as inline bot [@memelobot](https://t.me/memelobot)  
WebUI - create, search, manage. Non-public. Still ugly, i am not a designer at all.

### Quick start

```bash
cp .env.example .env

# edit .env — at minimum set OPENROUTER_API_KEY
# (get one at https://openrouter.ai/settings/keys)

docker compose up -d --build
```

This starts everything locally: MinIO, Postgres, Kafka, and all services below. No Google Cloud account needed by default.

Two services need extra credentials to actually do anything (both start fine without them, they just won't work):
- `telegram-service` needs a real `TELEGRAM_TOKEN` and a **public** `TELEGRAM_WEBHOOK_EXTERNALURL` (see [Telegram webhook](#telegram-webhook))
- `youtube-service` needs a real `YOUTUBE_PROVIDER_APIKEY` (see [YouTube downloads](#youtube-downloads))

| Service | Port | Purpose |
|---|---|---|
| `storage-service` | 7001 | Core service — media processing, extraction, search |
| `telegram-service` | 7002 | Telegram bot frontend |
| `webapp-service` | 7003 | Web UI (upload/search/browse) |
| `youtube-service` | 7004 | YouTube link → video download |
| `ffmpeg-service` | 7005 | Video conversion/thumbnail/slicing worker |
| `auth-service` | 7006 | User/permission/integration-identity authorization |
| `minio` | 9000 | S3-compatible media storage |
| `postgres` | 5432 | ParadeDB (Postgres with pg_search + pgvector), one database per service: `storage` (meme metadata, BM25 + vector search, jobs, tags), `telegram` (bot jobs), `webapp` (upload jobs), `auth` (users, permissions), `youtube` (download jobs), `ffmpeg` (conversion jobs) |
| `kafka` | 9094 | Job requests and results between services (containers use `kafka:9092`) |

### Modules

| Path | Description |
|---|---|
| `services/storage-service` | Core service — media processing, OCR/captioning, embeddings, tagging, duplicates, search |
| `services/telegram-service` | Telegram bot frontend |
| `services/webapp-service` | Web UI backend + frontend (Vite/React) |
| `services/youtube-service` | Downloads YouTube videos for ingestion |
| `services/ffmpeg-service` | Ffmpeg-backed video conversion worker |
| `services/auth-service` | Users, permissions, and per-integration identities (Telegram, webapp login) |
| `services/common` | Shared config, logging, S3/temp data, job-object ledger and helper utilities |
| `services/common/kafka` | Shared Kafka client setup (TLS, SASL, topics) |
| `services/gen` | Generated protobuf/Connect RPC code (do not edit; regenerate with `buf generate` from the repo root) |
| `proto` | Protocol buffer source definitions |
| `deploy/helm` | Helm chart and per-environment values/secrets |

Uploads, media replacements and recomputes run as persistent jobs: services send each other requests over Kafka and keep each job's state in their own Postgres database.

### Gemini vs OpenRouter

`storage-service` picks its LLM backend per config — `extractor.provider` (captions/OCR), `embedder.provider` (search vectors) and `tagger.provider` (image tags) can each independently be `gemini` or `openrouter`. Each block has a `gemini-config` and an `openrouter-config` (API key, endpoint, models); the extractor's and tagger's prompts are shared by both providers (`prompts`).

- **Video embeddings**: Gemini embeds the whole video natively in one call. OpenRouter has no video embedding API — it grabs one frame per video slice (via `ffmpeg-service`) and embeds those images instead. Gemini gives better video search quality; OpenRouter is simpler to set up.
- **API keys**: env vars `GEMINI_API_KEY` / `OPENROUTER_API_KEY` (root `.env`) feed the extractor, embedder and tagger for that provider. No Vertex AI project or Google ADC file is required — both providers authenticate with a plain API key.
- Default is `openrouter` for local startup, since it needs nothing but a key.

### YouTube downloads

`youtube-service` doesn't use `yt-dlp` — it calls a third-party download API (default host `p.savenow.to`): submits a download job, polls until ready, then streams the result into MinIO.

Unfortunately, yt-dlp is quite unusable without JS runtime, cookies and other desktop-style stuff. Calling third-party api is simplier than export cookies from my PC to VM every day.

Config: `YOUTUBE_PROVIDER_APIKEY` (API key, root `.env`), `YOUTUBE_MAX_CONCURRENT_DOWNLOADS` (default 4). Video format/max duration are set in `youtube-service/config.yaml` (`youtube.VideoFormat`, `youtube.MaxDuration`).

## FFmpeg conversion

`ffmpeg-service` runs jobs that other services request over Kafka: convert to MP4, extract a thumbnail frame, slice a video with overlap (`ffprobe` for the duration, then stream-copied segments — no re-encode), extract the audio as mp3 (for music recognition), and probe a file's size and duration.

Config (root `.env`): `FFMPEG_BINARY` / `FFMPEG_CPULIMIT` / `FFMPEG_THREADSLIMIT`. If `CPULIMIT` > 0, ffmpeg runs wrapped in the `cpulimit` binary (caps CPU % - vps provider often shutdown VM on CPU peak); `THREADSLIMIT` > 0 adds ffmpeg's `-threads N`. Both are optional — 0 means unlimited.

### Telegram webhook

`telegram-service` is webhook-only (no long-polling mode) — it registers `TELEGRAM_WEBHOOK_EXTERNALURL/webhook` with Telegram on startup (and leaves it registered on shutdown so a rolling update does not unregister the new pod's webhook), so that URL must be a real, publicly reachable HTTPS endpoint pointing at the container's `/webhook` path. Without one, the bot never receives updates (this is also why the local compose stack can't fully run Telegram out of the box).

This is unrelated to the OpenRouter/Gemini choice above — the bot just forwards uploads to `storage-service`, which does the actual LLM work regardless of which provider is configured there.

### Local Go development (without Docker)

Start just the infra:
```sh
docker compose up minio postgres kafka -d
```

Then run a service directly, e.g.:
```sh
cd services/storage-service
cp .env.example .env   # edit as needed
go run .
```

**Prerequisite for `storage-service`/`telegram-service`:** libvips must be installed (`vips-dev` / `vips` package).

### Tests

Unit tests run with `go test ./...` in each module. Functional tests run each service against real Postgres/ParadeDB and MinIO started with testcontainers (Docker needed), with LLMs and other services faked:

```sh
cd services/storage-service && go test ./tests/functional_test/
```

See [docs/functional-tests.md](docs/functional-tests.md) for the list per service.

### Deployment

The services run on Kubernetes, deployed with the Helm chart in `deploy/helm/memelo` into `memelo-test` and `memelo-production`. Each environment has its own values (`values-<env>.yaml`) and SOPS-encrypted secrets (`secrets/<env>.enc.yaml`). One-time cluster setup (ingress-nginx, cert-manager) is in [deploy/helm/cluster](deploy/helm/cluster/README.md).

- Pushing a `v*` tag makes CI build the images (`ghcr.io/fikohc/<service>-service:<tag>`).
- The `CD Helm` workflow (run by hand with a `TAG`) deploys that tag: a tag ending in `-dev` goes to test only, any other to test and then production.
