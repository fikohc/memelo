---
name: storage-e2e
description: Run a simple end-to-end test of storage-service on a deployed test environment - upload an image to the environment's temp bucket, send a create_meme request over Kafka, follow the job in logs and Postgres, check the result event. Use when asked to e2e-test, smoke-test or check that a deploy of the storage/Kafka job flow works.
---

# Storage e2e test

Sends one image (or video) from `samples/` through storage-service's real job flow on a deployed environment:
temp bucket → storage request topic → job states → storage response topic.

**Test environments only.** It creates a real meme. If the environment is production, or you can't tell, stop and ask.

## Inputs

Nothing environment-specific is written here. Take each value from the user, the repo's config, or the already configured tools, and confirm the environment with the user before producing anything.

| value | where it comes from |
|---|---|
| environment `<env>` | the user; if they don't say, ask. The namespace is `memelo-<env>` (convention of `scripts/deploy-helm.sh`) |
| kube context | the current `kubectl` context; show it to the user and confirm it is `<env>`'s cluster |
| Kafka access | an already configured `kafkactl` context for `<env>`; ask which one if it isn't obvious, use `--context <name>` |
| temp / media buckets | `s3.tempBucket` / `s3.mediaBucket` in `deploy/helm/memelo/values-<env>.yaml` |
| auth / storage DB names | `postgres.authDb` / `postgres.storageDb` in the same file |
| DB access | an already configured connection to those DBs (e.g. GoLand MCP `mcp__goland__list_database_connections`); read-only queries only |
| topics | `kafka.RequestTopic` / `kafka.ResponseTopic` of storage-service in `deploy/helm/memelo/templates/_configs.tpl` |
| account id | the user, or the oldest row of `users` in the auth DB |
| test media | `samples/` in the repo: a few sample images and videos |

If a tool isn't configured for `<env>` (no kubectl context, no kafkactl context, no DB connection, `gcloud`/S3 CLI without access to the bucket), stop and tell the user what's missing; don't set it up with credentials yourself.

Rules:
- Never print secrets: don't `cat` tool configs with credentials, `.env`, or decrypted `secrets/*.enc.yaml`.
- Put temporary files (codec binary, encoded value) in the session scratchpad, not the repo.
- kafkactl in kubernetes mode prints kubectl noise (`If you don't see a command prompt…`, `pod … deleted`); filter it out.

## Steps

```bash
JOB=$(uuidgen | tr A-Z a-z)   # the storage job id and the Kafka key
NS=memelo-<env>
TEMP=<tempBucket>; MEDIA=<mediaBucket>; REQ=<request topic>; RES=<response topic>
KCTX="--context <kafkactl context>"
FILTER="command prompt|recorded in container|couldn't attach|deleted from"
```

1. **Account.** From the user, or in the auth DB: `select account_id from users order by created_at limit 1`.

2. **Media.** The repo's `samples/` folder has a few sample images (`.jpg`) and videos (`.mp4`) for this; `ls samples/` and pick one (a small one is faster), or use a file the user gives. Upload under a `claude-e2e/` prefix so it's easy to find and clean:
   ```bash
   gcloud storage cp samples/<image>.jpg gs://$TEMP/claude-e2e/$JOB.jpeg --content-type=image/jpeg
   ```
   For a video, upload with `--content-type=video/mp4` as `$JOB.mp4` and pass `video` to `codec encode` below. A video job also goes through ffmpeg-service (encoding, slicing, frames), so it takes longer and tests that service too.

3. **Encode the request.** The topic carries binary protobuf (`StorageJobRequestEvent`, `proto/v1/storage_events.proto`):
   ```bash
   .claude/skills/storage-e2e/build-codec.sh $SP/codec
   $SP/codec encode $JOB <account> claude-e2e/$JOB.jpeg image > $SP/e2e_value
   ```
   `build-codec.sh` compiles `codec.go` inside storage-service's module in a temporary `.e2e-codec/` dir and removes it.

4. **Produce.**
   ```bash
   kafkactl $KCTX produce $REQ --key=$JOB --value="$(cat $SP/e2e_value)" --value-encoding=base64 2>&1 | grep -vE "$FILTER"
   ```

5. **Follow the job** (an image normally takes seconds):
   ```bash
   kubectl -n $NS logs deploy/storage-service --since=5m | grep -E "$JOB|level=(ERROR|WARN)"
   ```
   Expect `Job moved` through the create_meme flow (see `.claude/CLAUDE.md`, "Media jobs"), then `Job finished … status=done` and `Deleted job objects`.

6. **Verify.**
   - Result event (output is `key#base64value`):
     ```bash
     kafkactl $KCTX consume $RES --from-beginning --exit --print-keys --value-encoding base64 2>&1 \
       | grep -vE "$FILTER" | grep "^$JOB#" | cut -d'#' -f2 | xargs $SP/codec decode
     ```
     Expect `state:STORAGE_JOB_STATE_DONE meme_id:"…"`.
   - Storage DB:
     ```sql
     select j.status, j.attempts, j.error, j.result,
            (select json_agg(json_build_object('bucket',bucket,'path',path,'state',state))
               from job_object o where o.job_id = j.id) objects
       from job j where j.id = '<JOB>'
     ```
     Expect `done`, the meme id in `result`, temp objects `deleted`, media objects `released`.
   - Buckets: `gs://$TEMP/jobs/$JOB/` is empty ("matched no objects" is right); the media paths from `job_object` exist in `gs://$MEDIA/`.

7. **Clean up.** Storage never deletes a caller's input, so delete ours: `gcloud storage rm gs://$TEMP/claude-e2e/$JOB.*`, and remove `$SP/codec`, `$SP/e2e_value`. The meme stays in the account; say so in the report.

Report: job id, meme id, the state path from the logs, duration, and anything unexpected (retries, warnings, objects left behind).

## When it doesn't move

- **Nothing in storage logs, no `job` row:** the consumer isn't consuming.
  - `kafkactl $KCTX get consumer-groups` should list storage-service's group on the request topic. If not, look for `component=kafka-client` warnings in the pod log (unreachable broker, failed SASL).
  - Compare the brokers in storage-service's rendered config (`kafka.Brokers`, show only that key) with `kafkactl $KCTX get brokers`: a missing or wrong port makes the client retry silently against another listener.
  - franz-go joins the group only once one of its topics exists; the first produce creates the request topic, and the client may notice only at its next metadata refresh (minutes). A pod restart picks it up at once.
- **Config changed but behavior didn't:** Helm doesn't restart pods when only their config Secret changes: `kubectl -n $NS rollout restart deploy/<service>`.
- **Job `failed`:** its `error` column and the `level=ERROR` lines around the job id say which state failed (S3 read, LLM extract, ES save).
- **Job waits in `framing` / `processing` (video):** those states wait for ffmpeg-service; check its topics and its log.
