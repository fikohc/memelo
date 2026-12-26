# memelo codebase notes

## Project layout

- `services/` — all Go modules (services, shared code, generated code)
  - `services/storage-service/` — main Go service (media storage, extraction, search)
  - `services/telegram-service/` — integration with telegram
  - `services/gen/proto/v1/` — generated Go code, do not edit manually
  - `services/common/` — shared utilities (helper, temp data, config)
- `proto/v1/` — protobuf definitions; regenerate with `buf generate` from repo root

## Service architecture

The service uses [Connect RPC](https://connectrpc.com/) (not raw gRPC). Handler interfaces are in `services/gen/proto/v1/v1connect/` and have plain signatures — no `connect.Request`/`connect.Response` wrappers on the handler side.

Dependency injection is done with `go.uber.org/fx`. New providers go in `services/storage-service/app/module.go`. Do not use one Provide call when create more than one object - try to use Result/Param Tags.

## LLM config (storage-service)

`extractor:`, `embedder:` and `tagger:` each have `provider` (`gemini` | `openrouter`) and a `gemini-config` / `openrouter-config` (`apikey`, `apiendpoint`, models) of the same shape (`conf.ExtractorProviderConfig`, `EmbedderProviderConfig`, `TaggerProviderConfig`); `ProviderConfig()` picks the selected one. The extractor's prompts are one `extractor.prompts` block for both providers. All prompts and tool descriptions live in config (`extractor.prompts`, `tagger.prompts`; Helm: the template and `tagger.prompts` values), none in code; tagging does not start without its prompts (`TaggerPrompts.RequirePrompts`). Env overrides follow the path, e.g. `EXTRACTOR_OPENROUTER_CONFIG_APIKEY`.

## Layering rule

**Proto/API types must not leak into the service layer.** The `api/` package owns all proto↔service mapping. Services define their own input/output structs (e.g. `RecomputeParams`, `RecomputeState`).

**Service/database types must not be returned by the API layer.** The `api/` package defines its own response DTOs (e.g. `MemeResponse`, `SearchResponse`) and maps from service types before serializing. Handlers must never pass service structs directly to `c.JSON`.

## Media jobs (state machine)

Creating a meme, replacing a meme's media and recomputing a meme run as persistent jobs in Postgres (`job`, `job_request`, `job_object` tables; migrations in `storage/pgmigrations/`), driven by the engine in `service/job/`.

- A job's inputs live in a params table of its type, one row per job keyed by `job_id` (`create_meme_params`, `update_media_params`, `recompute_params`, `action_params`; `entity.JobParams`). They are written with the job (children too) and never change; `JobStorage` loads them on every read and rejects a job whose params don't match its type. `job` keeps only what the engine uses (type, media type, status, parent, account, lease/wake/version, data, result); only action jobs have children (see "Actions").

- A job's `status` is its current state. Each (job type, media type, status) has one `job.State` registered with fx group tag `job_states`; `job.NewRegistry` fails at startup if a status of a flow has no state. Flows (`service/job/Registry.go`):
  - `create_meme` / `recompute_item`: NEW → HASHING → ENCODING → PROCESSING → FRAMING → EMBEDDING → DEDUPLICATING → COMPARING → EXTRACTING → TAGGING → AUDIO_EXTRACTING → RECOGNIZING_MUSIC → SAVING → DONE (or DUPLICATE / FAILED)
  - `update_media`: NEW → ENCODING → FRAMING → PROCESSING → SAVING → DONE (replaces the original or the thumbnail in place)
  - Recompute: see "Recompute" below.
  - `action`: NEW → SPAWNING → WAITING_CHILDREN → DONE, see "Actions" below.
  - FRAMING asks ffmpeg for video frames: one per slice when the embedder has no video input (`LlmEmbeddingExtractor.EmbedsVideoAsFrames`, OpenRouter), or one to size a replaced video. Image FRAMING is a skip state.
  - Tagging: TAGGING (EP53, images only; a skip state for videos) scores the tag vocabulary against the image, see "Tagging" below. It runs on create and on recompute with `ComputeTags`.
  - Music: EXTRACTING's LLM tool says per slice whether music plays (`has_music` → `Result.HasMusic`). If any slice has music and `ocr.MusicRecognizer` is enabled (AudD, `audd.api-token`), AUDIO_EXTRACTING asks ffmpeg for the audio (`extract_audio`, mp3) of at most `audd.max-slices` (default 2) of those slices, evenly spaced (`pickEvenly`). RECOGNIZING_MUSIC (EP54) sends them to AudD by presigned URL. The LLM is not asked for an audio track: a match sets the slice's and the meme's `AudioTrack`, which is otherwise empty. A slice without an audio stream gets no output and is skipped. Both are skip states for images.
- `job.LocalState` runs in-process under the job's lease; `job.RemoteState` sends requests to ffmpeg-service over Kafka and the job waits **without a lease** until a response wakes it; nothing ever polls another service. `Applies` skips a status for a job (e.g. recompute options).
- States live in `service/MemeJobStates.go` / `service/UpdateMediaJobStates.go` and reuse the `EP*` pipeline steps through `jobPipeline`, which rebuilds a `MetadataPipelineContext` from the job's persisted `JobData` and stores the outputs back. States hold no DB/Kafka logic.
- Locks: lease (`locked_by`/`locked_until`, heartbeat at lease/3); every state write is fenced by `version` (taking a lease increments it); a waiting job is released only if `wake_seq` didn't change, so a response arriving meanwhile is never missed.
- Requests are an outbox + inbox (`job_request`); their id is `uuidv5(job, status, kind, attempt)` and is ffmpeg-service's job id, so a re-send runs once.
- **Kafka in, Kafka out only.** Jobs are submitted as `StorageJobRequestEvent` (oneof `create_meme` / `update_media` / `recompute`) on `storage.job.request` and answered with `StorageJobResultEvent` on `storage.job.response` (`proto/v1/storage_events.proto`). gRPC `CreateMeme` returns Unimplemented and `UpdateMeme` takes text fields only. ffmpeg-service and youtube-service serve no job RPCs either; their HTTP servers keep only `/health`.
- Kafka is required (no `Enabled` flag; `conf.Validate` fails without brokers). The client setup (TLS, SASL, auto topic creation) is the shared module `services/common/kafka` — a module of its own so services without Kafka don't depend on franz-go / Go 1.26.
- `app.Module()` has no transport; `app.KafkaTransport()` adds the producer, the ffmpeg sender, the result publisher and the consumer. Functional tests provide a local ffmpeg `job.RequestSender` and a recording `job.ResultPublisher` instead, and submit jobs via `testEngine`.

### Recompute

- One meme per job (`recompute_item`; batches were removed): gRPC `StartRecompute(account_ids, meme_id, options)` + `GetRecomputeJobStatus` (the job runs as the meme's own account), or Kafka `StorageJobRequestEvent.recompute` (the webapp). `RecomputeService.NewRecomputeJob` / the Kafka mapping reject a request with no compute option; gRPC answers InvalidArgument / NotFound. Every job has the media job deadline.
- Nothing is re-encoded: NEW copies the stored original to temp (ffmpeg reads the temp bucket only) and uses it as `OriginalPath`; ENCODING doesn't apply, and SAVING never rewrites the stored original. NEW seeds the stored hash, embedding, size and creation time; the hash is computed (and saved) only for a meme without one.
- The edit flag guards every editable field (the extracted text, the thumbnail): for an `Edited` meme without `include_manual_edited` (`JobData.Guarded`), EXTRACTING, music recognition and the thumbnail don't run and SAVING doesn't write them; embedding, tags and duplicates still run. Only editable options → the job is SKIPPED. `Edited` is cleared only when SAVING overwrote an editable field.
- SAVING re-reads the meme, re-checks the edit flag and writes with `SaveIfUnchanged` (fenced by the row's `version`); a concurrent change (`storage.ErrDocumentChanged`) makes the engine re-run SAVING on a fresh read.
- `check_duplicates` without a stored embedding computes and saves one first (`needsEmbedding`).
- Duplicates (`decideDuplicate`, deterministic, so the two memes' recomputes always agree and never delete both): a match by hash (HASHING) → the older meme goes (`olderLoses`: `Created`, then id); a match by embedding (DEDUPLICATING) → COMPARING: the lower resolution goes, equal → the older (`smallerLoses`). Image sizes are read locally (`ImageConveter.GetSize`); videos are sized by ffmpeg `probe` (the duplicate's original is copied to temp at DEDUPLICATING, `DuplicateInputPath`). An edited loser is kept (both stay) unless `include_manual_edited`. `JobData.DuplicateLoser` is `self` (the job jumps to SAVING, which deletes the meme; DUPLICATE with `MemeId` the meme kept) or `other` (SAVING deletes it; `Result.DeletedMemeId`). A deletion removes the meme's row first, then the objects (`DeletingMedia` is checkpointed before, so a retry finishes it).

### Actions

Bulk jobs started by an HTTP call (internal; `kubectl port-forward` to storage-service): `GET /actions` lists them, `POST /actions/{name}` with the action's JSON params answers `202 {job_id}`, `GET /actions/jobs/{id}` shows the status and child counts (`api/ActionHttpApi.go`).

- Generic part, `service/action/`: an action job (`entity.JobTypeAction`, no media type, params in `action_params`, no deadline) runs NEW → SPAWNING → WAITING_CHILDREN → DONE. SPAWNING asks the `action.Action` for as many children as fit in the window (`job.ActionMaxInFlight`, default 10, counted with `JobStorage.CountChildren`) and stores them with its cursor in one `JobContext.Checkpoint(ctx, children...)`. Child ids are `uuidv5(parent, Child.Key)`, so a re-run page creates nothing new. Every finished child wakes its parent (`JobWrite.WakeParent`). WAITING_CHILDREN goes back to SPAWNING when the window has room, and is done when the action is exhausted and no child is unfinished. A failed child doesn't fail the action; it is counted.
- An action is one package under `service/actions/` implementing `action.Action` (`Name`, `Params` validates the body and wraps `action.ErrBadParams`, `Next(params, cursor, limit)` returns the children and the next cursor, "" when none are left), registered by one line in `app.Module` (`action.Provide`). Remove an action by deleting its package and that line.
- `compute-tags` (`service/actions/computetags`): one `recompute_item` with only `ComputeTags` per image (`MetadataStorageService.List`), params `{"account_id"?, "only_untagged"?}`; 400 when tagging is off.

### Pipeline steps

Steps live in `services/storage-service/service/EP*.go` (`EP00` hash, `EP10` dup by hash, `EP20` encode, `EP30` embedding, `EP40` dup by embedding, `EP52` LLM extract, `EP53` tagging, `EP54` music recognition, `EP60` thumbnail). The job flow decides their order; there is no step sequencer. Video encoding, slicing, frame extraction and audio extraction are remote states, not steps; `MediaEncoderService` encodes images only. `MetadataInputContext.SeedImageId` makes duplicate checks skip the meme being recomputed.

### Tagging

- The tag vocabulary is global, in Postgres (`tag`: lowercase unique `name`, `description` for the model, optional per-tag `threshold`), managed by the `TagService` RPCs (`api/TagGrpcApi.go` → `service/TagService.go` → `storage/TagStorage.go`). Renaming or deleting a tag rewrites the memes' `tags` (one `UPDATE`, which bumps their `version`).
- The decision model is Gemini Decision 2: one `noul` (yes/no) question per tag, answered with a calibrated probability. `ocr.LlmTagger` has four implementations, one per provider and mode: `gapi.GapiDecisionTagger` (`POST /v1beta/decisions`), `openrouter.OpenRouterDecisionTagger` (`POST /api/v1/decisions`), `gapi.GapiChatTagger`, `openrouter.OpenRouterChatTagger`. The decision taggers are plain `net/http`: neither Go SDK in use has a Decisions API. Each embeds `decision.Base` (questions from templates, keyed `q%04d`, chunked by `max-questions`, answers mapped back to tags) and only sends one request (`decision.Decide`).
- The image goes by presigned URL when it is S3-backed (`decision.MediaOf`: Gemini `uri`, OpenRouter `image_url.url`), else inline base64; `GapiChatTagger` falls back to the Files API like the extractor (`gapi.mediaPart`, shared with `GeminiExtractor`).
- Chat mode (`tagger.mode: chat`): a chat model stands in for the decision model: `OpenRouterChatTagger` / `GapiChatTagger` put the questions in a prompt (`tagger.prompts.chat-prompt` / `chat-tool-description`, `decision.ChatPrompt`) and get all probabilities from one forced `assign_tags` tool call. Model: `tagger.<provider>-config.model`, or `extractor.<provider>-config.model-image`. They embed `decision.Base` too, so templates, chunking (default 100 per request) and thresholds are the same; the probabilities are the model's estimates, not calibrated.
- Config `tagger:`: `provider` (empty follows `extractor.provider`), `mode` (`decision` | `chat`), `gemini-config` / `openrouter-config` (`apikey`, `apiendpoint`, `model`; `resolution` / `providers`), `prompts`; the key is the provider config's `apikey` (Helm: `secrets.taggingApiKey`, put into the tagger's provider); without it tagging is off (`ocr.DisabledTagger`). With an empty vocabulary no request is sent.
- Tags with probability ≥ their threshold (`tagging.threshold`, default 0.6, or the tag's own) are kept, at most `max-tags`. `ocr.ErrNoTags` (bad request, unknown model, safety block) saves the meme without tags; any other tagger error is retried by the engine.
- `JobData.Tags` is `omitzero`: nil means tagging didn't run (SAVING keeps the meme's tags), empty means none matched.
- Search: `SearchMemeRequest.tags` is an AND filter (`entity.SearchFilter`, applied to BM25, kNN and the all-searcher). The hybrid BM25 query also matches the query against the tags, boosted 2× (a constant in the SQL). `MemeDto.tags` carries the tags.
- Live smoke tests: `OPENROUTER_API_KEY=… GEMINI_API_KEY=… go test ./ocr/decision -run Live -v` (decision and chat mode).

## telegram-service meme jobs

A meme sent to the bot (photo, video, document, YouTube link) is a job in telegram-service's Postgres (`telegram_job`), driven by a small engine in `services/telegram-service/service/job/` — simpler than storage's: one flow for both sources, at most one outstanding request per job (stored on the row: `request_id`, `request_kind`, `response`), no children. Its uploads are in a `job_object` ledger, as in every job service (see "Owned S3 objects").

- Flow: NEW → DOWNLOADING → STORING → REPLYING → DONE (or FAILED). `source` (`telegram_file` | `youtube`) picks the DOWNLOADING state: a local Telegram → temp S3 upload into the job's scope (`jobs/<jobId>/`, in its `job_object` ledger), or a request to youtube-service. STORING asks storage-service for create_meme; REPLYING reads the meme with gRPC `GetMeme` and caches the file id. The scheduler's cleanup step deletes a finished job's objects and marks it `cleaned`; only cleaned jobs are purged. States are in `service/JobStates.go`, registered with fx group `telegram_job_states`.
- The webhook stores the job before answering 200 (id `uuidv5(chat:message)`, so a redelivered update finds it); nothing runs in the request.
- Remote states: the engine writes the request and `waiting = true` and releases the lease in one fenced write, then sends; the consumer stores the response by `request_id` and wakes the job, so no `wake_seq` is needed. Request id is `uuidv5(job, status:attempt)` — the job id at the other service. The scheduler re-sends unsent/unanswered requests and fails jobs past their deadline.
- The progress message (bot's reply to the user's message) shows each state: the engine computes `job.Progress.Text` before every write and queues an edit after it commits when the text changed (`progress_text`). Edits are best-effort; a finished job without a progress message, or whose result edit failed, gets its result as a new reply.
- **All bot messages and edits go through `service.BotSender`** (never `bot.Send` directly): it returns at once and sends from a FIFO queue per chat, at most one request per chat interval (1 s, 3 s for groups) and 25 per second for the whole bot, per pod. A 429 waits `retry_after` and is re-sent (5 times). Requests with the same `Key` replace each other while queued, so a job's edits collapse to its latest state. The reply's message id arrives in a callback: `JobProgress` remembers it for the edits queued meanwhile and stores it with `SetProgressMessage`; state writes keep it (`GREATEST`). Inline query answers and the webhook registration are not queued.
- `app.JobModule()` is the engine and states; `app.Module()` the service; `app.KafkaTransport()` the producer and the consumer of `storage.job.response` / `youtube.download.response`. Functional tests (`tests/functional_test`) run `JobModule` on real Postgres and MinIO with fake Telegram, storage, and services.

## telegram-service inline queries

`service/QueryProcessor.go` picks the processor by prefix (`/delete`, `/recompute`, `/random`, else search); `ParseSearchQuery` (`service/QueryParser.go`) reads the filters of the rest: leading `#image` / `#video` / `#<tag>` words (only at the start), `-tag:<tag>` and `-type:image|video` anywhere; tags are an AND filter (`SearchParams.Tags` → `SearchMemeRequest.tags`). `/random` takes the type only. `/start` and `/help` share `helpMessage` (HTML: commands and examples in `<code>`, so no hashtag links; inline commands filtered by permission); `/tags` lists the vocabulary (search permission, split under 4096 chars); `RegisterWebhook` also sets the command menu (failure only logged).

## webapp-service meme jobs

Uploading a meme, replacing a meme's original or thumbnail, and recomputing a meme in the web app are jobs in webapp-service's Postgres (`webapp_job`), driven by a copy of telegram-service's engine in `services/webapp-service/service/job/` (no progress message, no sources). Text edits, delete, get and search stay gRPC calls to storage-service.

- The browser uploads to the temp bucket with a presigned POST (`get-upload-url`), then posts the token: `parse-by-token` (create) or `:id/update-media/:field` answer `202 {job_id}`, and the browser polls `GET /api/jobs/:id` until `done` or `failed` (`meme` set when done). The job id is `uuidv5(op:path)`, so posting the same token again finds the same job.
- `POST /api/memes/:id/recompute` answers `202 {job_id}` too (a new job each time, type `recompute`); the frontend's `recomputeMeme` waits with `waitForJob`. A recompute that found the meme a duplicate ends `duplicate`: storage-service deleted it and `meme_id` is the meme kept.
- Flow: NEW → STORING → DONE (or FAILED), one flow for all `type`s (`create_meme` | `update_media` | `recompute`). NEW takes the upload over (a recompute has none) in the job scope (`WrapInternalS3Path`, reserved internal in `job_object`); STORING sends `StorageJobRequestEvent` (`create_meme`, `update_media` or `recompute`) and waits for `storage.job.response`. States are in `service/JobStates.go`, fx group `webapp_job_states`.
- `app.JobModule()` is the engine and states; `app.Module()` the service and API; `app.KafkaTransport()` the producer and the consumer. Functional tests (`tests/functional_test`) run `JobModule` on real Postgres and MinIO with a fake storage-service.

## webapp-service logins

- Users sign up and log in with a username and password kept by auth-service (`IntegrationWebappBasicService.Register` / `Authorize`; table `integration_webapp_basic`, usernames lowercase and unique ignoring case, bcrypt). Signup creates the user and its own account, with no permissions.
- The login is an HS256 JWT (`typ: session`, `sub` user, `acc` account; `jwt.Secret`, which also signs upload tokens, kept apart by `typ`) in the HttpOnly, SameSite=Lax cookie `memelo_session` (path = `frontend.BaseUrl`, Secure over https). `service/session_service.go` signs and checks it; `api/auth_middleware.go` reads it into the request (`principalOf`), an invalid one counts as anonymous. Logout clears the cookie; tokens are not revoked. Routes: `api/routes.go`.
- `account.Id` is the **public account** (empty: the nil UUID). `service.Accounts`: an anonymous visitor reads only it; a user reads their own account and the public one, and writes only their own. Every change (upload, edit, media, recompute, delete, job status) is behind `RequireUser` (401) and sends `account_ids = [own]`, so a public meme is NotFound (404). Meme responses carry `editable` (own meme); the frontend shows edit controls only then. Jobs record `account_id` (own) and `user_id`.
- Permission codes (`CREATE`, `DELETE`, …) are not checked by the webapp yet.

## Owned S3 objects (job ledger)

Every service with jobs (storage, telegram, webapp, ffmpeg, youtube) tracks the temp objects its jobs create the same way.

- **Shared** (`services/common/service`): the job scope (`WithJobScope`, `JobObjectPath`), the ledger interfaces (`JobObjectLedger.Reserve`; `JobObjectStore.ListReserved` / `MarkDeleted`), the scoped `TmpDataService` (`NewScopedTmpDataService`) and the cleanup loop (`CleanJobObjects`).
- **Per service**: a `job_object` table (`job_id` → its job table, `ON DELETE CASCADE`), its migration and its ledger implementation (`storage/JobObjectStorage.go`). No job row keeps a list of S3 paths.
- Inside a job scope the scoped service writes data under `jobs/<jobId>/`, reserves it in `job_object` **before** uploading, and never deletes it on `Close`. `WrapInternalS3Path` takes an object over: reserved for the job, deleted by its cleanup. `WrapExternalS3Path` never owns anything. Outside a scope it is the common service.
- **Internal vs export** (`job_object.export`): an object used only by its job is internal, deleted once the job is finished. An object handed to another service, which reads it after the job, is export (`commonservice.WithExport(ctx)` when creating it): ffmpeg's outputs and youtube's download. It is deleted at `finished_at` + the job's TTL, or at once if the job failed. Storage, telegram and webapp jobs wait for the other service's answer, so all their objects are internal. Every cleanup pass deletes all reserved internal objects, and exports only when due.
- **Cleanup** is a scheduler step in every service, the only thing that deletes job objects: `ClaimUncleaned` leases finished, uncleaned jobs whose objects are due (`FOR UPDATE SKIP LOCKED`), `CleanJobObjects` deletes them, `FinishCleanup` releases the lease and sets the job's `cleaned` flag once it owns no reserved object. The status keeps the job's outcome. On an error the lease lapses and a later tick goes on. A `Reserve` on a cleaned job (a late run) makes it uncleaned again, in the same SQL. ffmpeg and youtube answer a cleaned, not-failed job with `CLEANED`.
- **Purge**: storage, telegram and webapp purge only `cleaned` jobs, since the cascade would drop the ledger rows of undeleted objects; ffmpeg and youtube purge no rows.
- Caller inputs and other services' outputs are never in a ledger and never deleted by a job. The exception is webapp: the browser's upload is its own input, so its job takes it over and deletes it. A create job reserves the meme's media objects before saving; DONE releases them to the meme. `update_media` and recompute overwrite media in place and reserve nothing.

## Accounts (storage-service)

Every meme belongs to one account (`AccountId`, `MemeDto.account_id`). The gRPC reads and writes take `account_ids` (search, random, get, update, delete, delete-all, recompute; export: empty = all) and find a meme only in one of them; a meme of another account is NotFound. A job acts as one account: `StorageJobRequestEvent.account_id` is single (create stores the meme in it, update_media / recompute find the meme only in it).

## MetadataStorage (Postgres/ParadeDB)

The meme metadata is in the storage database, on ParadeDB (`pg_search` BM25 + `pgvector`): `storage.MetadataStorageService` (`storage/MetadataStorage.go`), implemented by `storage/PostgresMetadataStorage.go` (migration `0006_memes`). Callers see `entity.MemeMetadata` and the opaque cursor `entity.Cursor`. (Elasticsearch, the earlier backend, is gone; its indices still exist in the clusters, unused.)

- Table `meme`, its embeddings in `meme_embedding` (one row per image / video slice, `vector(1408)`, HNSW; the dimension is checked at startup against `extracting.embedding-dimensions`). Every query is one complete SQL literal; typed params are written `CAST(@x AS type)` (gorm doesn't see `@x::type` as a param) and arrays go as `pgTextArray` / `pgUuidArray` (gorm would expand a slice).
- Hybrid search is RRF of BM25 (`result &&& q` fuzzy, or `tags ||| q` boosted) and kNN. Fuzzy distance 1 and tag boost 2 are constants in the SQL (pg_search type modifiers can't be params). Duplicate scores are on the `(1+cos)/2` scale of the config thresholds; duplicates match memes of the same type only.
- `SaveIfUnchanged` is fenced by the row's `version` (`entity.MemeMetadata.Version`); tag renames bump it. Saving an embedding without its vector is refused (`ErrEmbeddingWithoutVector`).
- **Cursors** are strings each query writes and reads itself; one it can't read starts over. By id (`GetAll`, `List`): the last id. Newest first (`GetByAccountIdOrderByCreated`, the `all` searcher): `<created µs>:<id>`, a keyset. Hybrid search (the `hybrid` searcher): the number of rows already returned, an `OFFSET` (every page computes the whole fused list again, and RRF scores move with the ranks anyway). Duplicate queries take no cursor.
- **Query embedding cache.** Search texts are embedded through `ocr.CachedEmbeddingExtractor` (media embeddings bypass it, `raw_embedder`): in-memory LFU → Postgres `text_embedding` (migration `0007`, `storage/TextEmbeddingStorage.go`) → the embedder, whose result is saved to both. A row is keyed by `(text_id, model, dimensions)`: `text_id` is `uuidv5` of the text (`storage.TextEmbeddingId`), model and dimension are the configured ones (`embedder.<provider>-config.model`, `extracting.embedding-dimensions`), so a change of either misses. Cache errors are logged, never fail a search. `usage_count` counts Postgres hits in the read itself and memory hits in batches (`FlushUsage`). Eviction keeps the `text-embedding-cache.max-rows` (default 10000, negative: no limit) most used rows, the most recently used on a tie.
- **Housekeeping steps.** Periodic work outside jobs runs as `job.HousekeepingStep`s (fx group `scheduler_steps`, `schedulerStep(...)` in `app/module.go`), after the job scheduler's own steps on every tick, on every pod; a step rate-limits itself. `OnStop` steps run once more when the app stops. Now: "flush query embedding usage" (every tick, on stop) and "evict query embeddings" (at most every `evict-interval-seconds`, default 300; idempotent, so pods may overlap).
- The search pipeline's cursor is `PipelinePagination{searcher, cursor}` (proto); clients pass it back unread. Searcher names (`id`, `hybrid`, `all`) are short because telegram-service sends `<searcher>:<cursor>` as the inline query's `next_offset`, at most 64 bytes (`util.MaxOffsetLength`; a longer one is dropped with a warning). The webapp sends `after_searcher` / `after_cursor`.

## Resource closing

Temporary data (`temp.Data`, `temp.S3BackedData`) is backed by S3 objects and **must be closed** after use to avoid leaking storage (inside a job scope, closing only frees local copies; the job's cleanup deletes the objects, see above). Use `helper.QuietClose(x, logger)` instead of `x.Close()` directly — it logs errors without panicking and is safe on nil values.

```go
raw, err := imageStorageService.Read(...)
defer helper.QuietClose(raw, r.slogger)
```

**Ownership rule:** whoever created the S3-backed resource is responsible for closing it. This applies at every level:

- A function or service that **receives** `temp.S3BackedData` as a parameter must **not** close it — the caller owns it and will close it.
- The storage service itself must **not** close data passed in from outside (e.g. raw media arriving via the API) — that data is owned by the caller and lives beyond the storage call.
- Only close resources you explicitly created (e.g. via `tmpDataService.WrapData`, `imageStorageService.Read`).

`MetadataPipelineContext` implements `io.Closer` and closes all its internal temp data — call `helper.QuietClose(pipelineResult, logger)` after you are done reading from it.

## Proto regeneration

```
buf generate   # run from repo root
```