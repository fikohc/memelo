# Functional tests

Each service keeps its functional tests in `services/<service>/tests/functional_test/`. They run the service's real storage code against real dependencies started with [testcontainers](https://golang.testcontainers.org/), so they need a running Docker. LLM providers, Telegram and the other services are replaced by fakes.

```bash
cd services/<service> && go test ./tests/functional_test/
```

| service | containers | tests |
|---|---|---|
| [auth-service](#auth-service) | Postgres | 6 |
| [storage-service](#storage-service) | Postgres (ParadeDB), MinIO, Elasticsearch | 69 |
| [telegram-service](#telegram-service) | Postgres, MinIO | 16 |
| [ffmpeg-service](#ffmpeg-service) | Postgres | 18 |
| [youtube-service](#youtube-service) | Postgres | 17 |
| [webapp-service](#webapp-service) | Postgres, MinIO | 14 |

## auth-service

| test | summary |
|---|---|
| `TestTelegramAuthorize_LinkedUser_ReturnsOkWithPermissions` | A Telegram id linked to a user authorizes it and returns the user's permissions. |
| `TestTelegramAuthorize_UnlinkedId_ReturnsNotFound` | A Telegram id that isn't linked to any user is not authorized, even when other users exist. |
| `TestTelegramAuthorize_SecondLinkedId_TreatedAsSameUser` | A user with two linked Telegram accounts is the same user, with the same permissions, from either. |
| `TestWebappBasicAuthorize_CorrectCredentials_ReturnsOkWithPermissions` | The right webapp username and password authorize the user and return its permissions. |
| `TestWebappBasicAuthorize_WrongPassword_ReturnsNotFound` | A wrong password is refused, so a known username alone grants nothing. |
| `TestWebappBasicAuthorize_UnknownUsername_ReturnsNotFound` | An unknown username is refused. |

## storage-service

The suite runs against one meme metadata backend: Postgres (ParadeDB) by default, or Elasticsearch with `TEST_METADATA_BACKEND=elastic`. Elasticsearch is started only for that run. Run both while the two backends exist:

```bash
cd services/storage-service
go test ./tests/functional_test/
TEST_METADATA_BACKEND=elastic go test ./tests/functional_test/
# Elasticsearch 9 leaves vectors out of _source by default:
TEST_METADATA_BACKEND=elastic TEST_ES_IMAGE=elasticsearch:9.3.0 go test ./tests/functional_test/
```

### Metadata storage

| test | summary |
|---|---|
| `TestMetadata_HybridSearch_PagesReturnEachHitOnce` | Paging through a hybrid search returns every hit once, and only the account's memes. |
| `TestMetadata_HybridSearch_FuzzyTextMatchFirst` | A text match with a typo ranks before the memes that are only near the query vector. |
| `TestMetadata_Filters_TagsAndType` | Tag (AND) and type filters apply to text hits, vector hits and the listing by creation time. |
| `TestMetadata_ListByCreated_SameCreatedPagesOnce` | Memes created at the same time are paged without one skipped or repeated (Postgres only: Elasticsearch pages by `Created` alone). |
| `TestMetadata_DuplicatesByEmbedding` | The duplicate threshold is on the `(1+cos)/2` scale, a video matches on its best slice, excluded ids and the page size are kept. |
| `TestMetadata_DuplicatesByHash_EmptyHashMatchesNothing` | An empty hash finds no duplicates; a hash finds the meme that has it. |
| `TestMetadata_RenameAndRemoveTag` | Renaming a tag into one a meme already has keeps it once; removing a tag takes it out of every meme. |
| `TestMetadata_ListUntagged_RandomAndDeleteByAccount` | The untagged listing, a random meme of a type (with its embeddings) and deleting an account's memes. |
| `TestMetadata_ReadAndSaveBack_KeepsVectors` | A meme read, saved back and renamed a tag of keeps its vectors and is still found by vector search (on Elasticsearch 9 a read without them would drop them). |
| `TestMetadata_Save_EmbeddingWithoutVector_Refused` | Saving an embedding without its vector is refused and leaves the stored meme as it was. |
| `TestMetadataCopy_ElasticToPostgres` | The one-off copy keeps every field of every meme and can run twice (Elasticsearch run only). |

### Meme jobs (state machine)

| test | summary |
|---|---|
| `TestCreateMemeJob_DeletesOwnedTempObjects_KeepsMemeObjects` | A create job deletes the temp objects it made and keeps the meme's media, so a finished job leaks nothing and loses nothing. |
| `TestCreateMemeJob_Duplicate_LeavesNothingBehind` | A job that finds a duplicate ends as DUPLICATE and deletes every object it made, including media it had already reserved. |
| `TestCreateVideoJob_FansOutFfmpegRequestsAndJoins` | A video job sends its ffmpeg requests, waits without a lease, and continues once every response has arrived. |
| `TestCreateVideoJob_FfmpegFails_RetriedThenFailed` | A failing ffmpeg answer is retried up to the attempt limit, then the job fails with the error. |
| `TestCreateVideoJob_FrameEmbedder_EmbedsSliceFrames` | With an embedder that takes no video (OpenRouter), FRAMING asks ffmpeg for one frame per slice and EMBEDDING embeds those frames as images. |
| `TestCreateVideo_EmbeddingsHaveSliceTimesInOrder` | A video's embeddings carry their slice's time range and follow the slices' order, with video and with frame embeddings. |
| `TestCreateMemeJob_TransientLlmError_RetriedAndSucceeds` | A temporary LLM error is retried with backoff and the job still succeeds. |
| `TestCreateMemeJob_LlmKeepsFailing_FailsAfterMaxAttempts` | An LLM that keeps failing fails the job after the attempt limit, without retrying forever. |
| `TestSubmit_SameJobIdTwice_CreatesOneJob` | Submitting the same job id twice (a Kafka redelivery) creates one job. |
| `TestRecomputeJob_CleansItsCopies_KeepsStoredMedia` | A recompute deletes its own temp copies and leaves the meme's stored media untouched. |
| `TestUpdateMediaJob_ImageOriginal` | Replacing an image meme's original rewrites it in place, re-encoded. |
| `TestUpdateMediaJob_ImageThumbnail` | Replacing an image meme's thumbnail rewrites only the thumbnail. |
| `TestUpdateMediaJob_VideoOriginal_ConvertedAndSizedByFfmpeg` | Replacing a video's original goes through ffmpeg for conversion and for its size. |
| `TestUpdateMediaJob_VideoThumbnail_MadeLocally` | Replacing a video's thumbnail is done in-process, with no ffmpeg request. |
| `TestUpdateMediaJob_InvalidTarget_Fails` | An update for a meme that doesn't exist, or a field that doesn't fit its type, fails instead of writing media. |
| `TestSyncMediaRpcs_Rejected` | The old synchronous gRPC paths are closed: `CreateMeme` is Unimplemented and `UpdateMeme` with media is an invalid argument. |

### Job storage and params

| test | summary |
|---|---|
| `TestJobStorage_StaleLeaseHolder_WriteRejected` | A pod whose lease was taken over can no longer write the job (version fencing). |
| `TestJobStorage_SameOwnerReleased_OldVersionRejected` | When the same pod leases a job twice (a stalled run and a new one), the older run's write is fenced out. |
| `TestJobStorage_WakeUpDuringRelease_ReleaseFails` | A response that arrives while a job is being released makes the release fail, so the wake-up is never lost. |
| `TestJobStorage_Receive_StoresOnceAndWakesJob` | A response is stored once and wakes its job; a redelivered response changes nothing. |
| `TestJobStorage_Reserve_PathOfAnotherJobRejected` | A job can't reserve an S3 path already owned by another job, so one job's cleanup never deletes another's object. |
| `TestJobStorage_Reserve_OnCleanedJob_MakesItUncleaned` | An object reserved after the job was cleaned (a late run) makes the job uncleaned again, so its cleanup deletes it. |
| `TestJobParams_StoredInTableOfType_LoadedOnEveryRead` | A job's params go to the table of its type and come back on every read of the job. |
| `TestJobParams_SameIdTwice_KeepsFirstParams` | Re-submitting a job id with other params keeps the first params, so inputs never change after creation. |
| `TestJobParams_MismatchedParams_Rejected` | A job whose params don't match its type is rejected and not stored. |
| `TestJobParams_PurgedWithJob` | Purging a finished job also deletes its params rows. |
| `TestScopedTmpData_OutsideJob_CloseDeletes` | Outside a job, closing temp data deletes its object, as the common temp-data service does. |
| `TestScopedTmpData_InsideJob_RecordedAndKeptOnClose` | Inside a job, temp data goes under the job's prefix, is recorded for cleanup before upload, and is not deleted on close; an object taken over with `WrapInternalS3Path` becomes the job's too. |

### Creating, searching, deleting memes

| test | summary |
|---|---|
| `TestCreateAndSearchMeme` | A created meme can be found by search, as a basic end-to-end check. |
| `TestTextSearch` | A text query ranks the meme whose extracted text matches first. |
| `TestPagination` | Cursor pagination returns every meme exactly once, with no gaps or repeats across pages. |
| `TestIDSearcherReturnsSingleResult` | Searching by an exact meme id returns only that meme. |
| `TestS3LinksAreValid` | The media and thumbnail URLs in a meme response actually download (HTTP 200). |
| `TestDeleteAll` | Deleting all memes of an account leaves its search empty. |
| `TestUpdateMemeTextField` | Editing one extracted text field persists it and rebuilds the OCR text, without calling the LLM again. |
| `TestSearchMeme_TypeFilter_ImageOnly` | `type=image` returns the account's images. |
| `TestSearchMeme_TypeFilter_VideoOnImageStore_ReturnsEmpty` | `type=video` on an account with only images returns nothing. |
| `TestSearchMeme_NoTypeFilter_ReturnsAll` | Without a type filter, search returns memes of every type. |
| `TestSearchMeme_TypeFilter_AccountIsolation` | The type filter applies per account and never returns another account's memes. |
| `TestSearchMeme_MultipleAccountIds_ReturnsBoth` | Search over two accounts returns memes from both, and a one-account search only its own. |
| `TestSearchMeme_MultipleAccountIds_IdLookupMatchesEitherAccount` | Exact-id search honors every given account id, not just the first. |

### Duplicates

| test | summary |
|---|---|
| `TestDeduplicationByHash` | Uploading the same file twice is caught by its hash and reported as a duplicate of the first meme. |
| `TestDeduplicationByEmbedding` | A visually identical image with different bytes is caught by embedding similarity. |
| `TestImageDeduplicationLlmConfirmed` | When embedding search finds a candidate and the LLM confirms it, the image is a DUPLICATE pointing to the first. |
| `TestImageDeduplicationLlmDenied` | When the LLM says the candidate is not a duplicate, the image is stored as a new meme. |
| `TestVideoDeduplicationAllEmbeddingsSame` | A video whose slice embeddings all match a stored video is a duplicate. |
| `TestVideoDeduplicationOnlyOneEmbeddingSame` | A video where only one of several slices matches stays new, being below the 70% match threshold. |

### Random meme

| test | summary |
|---|---|
| `TestGetRandomMeme_ReturnsResult` | Random returns a meme when the account has some. |
| `TestGetRandomMeme_EmptyStore_ReturnsNotFound` | Random on an empty account is NotFound, not an error or an empty meme. |
| `TestGetRandomMeme_TypeFilter_MatchesOnlyImages` | Random with `type=image` returns only images. |
| `TestGetRandomMeme_TypeFilter_VideoOnImageStore_ReturnsNotFound` | Random with `type=video` on an image-only account is NotFound. |
| `TestGetRandomMeme_Distribution` | Ten calls over three memes return at least two different ones, so the endpoint is actually random. |
| `TestGetRandomMeme_AccountIsolation` | Random never returns another account's meme. |
| `TestGetRandomMeme_MultipleAccountIds_ReturnsFromEither` | Random over two accounts can return a meme from either. |

### Recompute

| test | summary |
|---|---|
| `TestRecompute_ExtractorAndEmbedding` | Recomputing a meme's text and embedding calls the extractor and the embedder once each. |
| `TestRecompute_OnlyAskedSteps` | A recompute runs only the steps its options ask for. |
| `TestRecompute_InvalidRequests` | No options, no option set, bad ids are InvalidArgument; an unknown meme or one of another account is NotFound. |
| `TestRecompute_KeepsHashAndOriginal` | A recompute keeps the stored hash and never rewrites the stored original. |
| `TestRecompute_Video_NotReencoded` | A video recompute sends no ffmpeg conversion. |
| `TestRecompute_HashDuplicate_DeletesOlder` | With the same hash the older meme is deleted, whichever of the two is recomputed. |
| `TestRecompute_EmbeddingDuplicate_ResolutionThenAge` | With the same embedding the lower resolution is deleted; with equal ones the older. |
| `TestRecompute_VideoDuplicate_ProbedLargerKept` | Video duplicates are sized by ffmpeg probe, and the smaller one is deleted. |
| `TestRecompute_EditedDuplicate_Kept` | An edited duplicate is not deleted unless the recompute includes edited memes. |
| `TestRecompute_PairAtOnce_DeletesOne` | Recomputing both memes of a pair at once deletes one of them only. |
| `TestRecompute_EditedMeme_GetsTagsKeepsEdits` | An edited meme still gets tags, keeps its edits and its flag; only editable options skip it. |
| `TestRecompute_CheckDuplicates_WithoutEmbedding` | Checking duplicates of a meme without an embedding computes and saves one. |
| `TestSaveIfUnchanged_ChangedDocument_Rejected` | A document changed since it was read is not overwritten. |

### Actions

| test | summary |
|---|---|
| `TestAction_ComputeTags_TagsEveryImageWithinWindow` | `compute-tags` tags every image of every account (not videos, edited memes keep their edits), never with more children unfinished than the window. |
| `TestAction_ComputeTags_Filters` | `account_id` and `only_untagged` narrow the images tagged. |
| `TestAction_NothingToDo_Done` | An action with nothing to do finishes with no children. |
| `TestAction_BadRequests` | Unknown action or job is 404; a body that isn't JSON, bad params or tagging off is 400; `GET /actions` lists the actions. |

## telegram-service

The tests run the job engine and job storage, with fake Telegram, storage and youtube services; responses go through the engine as the Kafka consumer would.

| test | summary |
|---|---|
| `TestImageJob_ShowsEachStateAndCleansUp` | An image goes NEW → DONE. The progress message is a reply; its id is stored on the job, later states edit it in order (a state shorter than an edit may be skipped) and it ends with the result. The file id is cached, and the upload (under the job's prefix) is deleted with its ledger row. |
| `TestYoutubeJob_DownloadsThenStores` | A YouTube link sends one download request, then a storage request, then replies. |
| `TestDuplicate_RepliesWithDuplicateStatus_NoCache` | A meme storage reports as a duplicate is replied as such, and its file id is not cached. |
| `TestStorageFailed_JobFailsShowsErrorDeletesUpload` | A storage failure fails the job, shows the error to the user, and deletes the upload. |
| `TestYoutubeCleaned_JobFails` | A YouTube download that is already cleaned up fails the job instead of storing a missing file. |
| `TestSameMessageTwice_OneJob` | The same Telegram message delivered twice (a webhook retry) creates one job. |
| `TestDuplicateResponse_Ignored` | A second copy of the same response is ignored, and the job advances once. |
| `TestUnansweredRequest_ResentWithSameId` | A request left unanswered past the resend timeout is sent again with the same id, so the other service runs it once. |
| `TestTransientError_RetriedAndShown` | A temporary error is retried, and the progress message shows the retry count. |
| `TestTransientError_FailsAfterMaxAttempts` | An error that keeps happening fails the job after the attempt limit. |
| `TestEditsFail_JobDoneResultReplied` | If editing the progress message fails, the job still finishes and the result goes out as a new reply. |
| `TestOverdueJob_Failed` | A job past its overall deadline is failed with "timed out". |
| `TestRejectedMessages_NoJob` | Forbidden or unsupported messages get a direct reply and no job. |
| `TestStaleLeaseHolder_WriteRejected` | A pod whose lease was taken over can't write the job anymore. |
| `TestPurge_KeepsUncleanedJob` | A finished job that is not cleaned yet is not purged, since the cascade would drop its ledger row and leak the object. |
| `TestCleanup_DeletesObjectsOfFinishedJob_ThenPurgeRemovesIt` | The scheduler's cleanup deletes a finished job's upload and marks it cleaned; an object reserved later makes it uncleaned and the next tick deletes it; the purge then removes the job. |

## ffmpeg-service

Job storage on real Postgres: leases, attempts, idempotent creation, replies and the `job_object` ledger.

| test | summary |
|---|---|
| `TestGet_UnknownJob_ReturnsNotFound` | Reading a job that doesn't exist returns `ErrJobNotFound`. |
| `TestClaimCreated_SkipsLiveLease_TakesExpiredLease` | A pod can't claim a job another pod still holds, but can once that lease expires. |
| `TestClaimCreated_RespectsLimit_SkipsExpiredAndFinishedJobs` | A claim returns at most the requested number of jobs, and never finished or expired ones. |
| `TestClaimCreated_ConcurrentClaims_TakeEachJobOnce` | Five pods claiming 20 jobs at once take each job exactly once. |
| `TestLeaseOwnership_OnlyOwnerCanExtendAndFinish` | Only the lease holder can extend the lease or finish the job. |
| `TestClaimUncleaned_TakesJobsWhoseObjectsAreDue` | Cleanup claims failed jobs, jobs past their TTL after they finished, and completed jobs with internal objects left; never unexpired exports, `ttl < 0` or a leased job. A job is cleaned (status kept) only once nothing is reserved. |
| `TestReserve_OnCleanedJob_MakesItUncleaned` | An output reserved after the job was cleaned (a late run) makes it uncleaned, and the next claim takes it again. |
| `TestReleaseOwned_LetsOtherPodsClaimAtOnce` | A pod shutting down releases its leases, so another pod can claim its jobs at once. |
| `TestAttempts_CountedOnClaim_RefundedOnRelease` | Each claim counts an attempt, and a release at shutdown gives it back, so restarts don't use up retries. |
| `TestReleaseOwned_KeepsAttemptsOfFinishedJobs` | Releasing at shutdown doesn't change finished jobs' attempts. |
| `TestComplete_StoresSlices` | Completing a slice job stores each slice's path and time range. |
| `TestCreatePendingIdempotent_StoresUnleasedReplyJob` | A job created from a Kafka request starts unleased, with no attempts, and marked to send a reply. |
| `TestCreatePendingIdempotent_SameId_ReturnsExistingJob` | Re-creating an existing job id (a redelivered request) returns the existing job unchanged. |
| `TestRequestReply_OnlyForFinishedJobs` | A reply can only be requested for a finished job. |
| `TestPendingReplies_ClaimedOnceAndMarkedSent` | A pending reply is claimed by one sender and, once marked sent, isn't sent again. |
| `TestJobObjects_ReserveListMarkDeleted` | The `job_object` ledger reserves a path once per job (again on retry), refuses another job's path, and lists only undeleted paths. |
| `TestJobObjects_DeletedWithJob` | Deleting a job deletes its ledger rows. |
| `TestMigration_S3IdsMovedToJobObject` | The migration moves the old `s3_ids` column into `job_object` as export objects (reserved, or deleted for cleaned jobs) and turns the `cleaned` status into the flag; down moves both back. |

## youtube-service

The same job-storage contract as ffmpeg-service, for download jobs.

| test | summary |
|---|---|
| `TestGet_UnknownJob_ReturnsNotFound` | Reading a job that doesn't exist returns `ErrJobNotFound`. |
| `TestClaimCreated_SkipsLiveLease_TakesExpiredLease` | A pod can't claim a job another pod still holds, but can once that lease expires. |
| `TestClaimCreated_RespectsLimit_SkipsExpiredAndFinishedJobs` | A claim returns at most the requested number of jobs, and never finished or expired ones. |
| `TestClaimCreated_ConcurrentClaims_TakeEachJobOnce` | Five pods claiming 20 jobs at once take each job exactly once. |
| `TestLeaseOwnership_OnlyOwnerCanExtendAndFinish` | Only the lease holder can extend the lease or finish the job. |
| `TestClaimUncleaned_TakesJobsWhoseObjectsAreDue` | Cleanup claims failed downloads, downloads past their TTL after they finished, and completed ones with internal objects left; never unexpired exports, `ttl < 0` or a leased job. A job is cleaned (status kept) only once nothing is reserved. |
| `TestReserve_OnCleanedJob_MakesItUncleaned` | A download reserved after the job was cleaned (a late run) makes it uncleaned, and the next claim takes it again. |
| `TestReleaseOwned_LetsOtherPodsClaimAtOnce` | A pod shutting down releases its leases, so another pod can claim its jobs at once. |
| `TestAttempts_CountedOnClaim_RefundedOnRelease` | Each claim counts an attempt, and a release at shutdown gives it back. |
| `TestReleaseOwned_KeepsAttemptsOfFinishedJobs` | Releasing at shutdown doesn't change finished jobs' attempts. |
| `TestCreatePendingIdempotent_StoresUnleasedReplyJob` | A job created from a Kafka request starts unleased, with no attempts, and marked to send a reply. |
| `TestCreatePendingIdempotent_SameId_ReturnsExistingJob` | Re-creating an existing job id (a redelivered request) returns the existing job unchanged. |
| `TestRequestReply_OnlyForFinishedJobs` | A reply can only be requested for a finished job. |
| `TestPendingReplies_ClaimedOnceAndMarkedSent` | A pending reply is claimed by one sender and, once marked sent, isn't sent again. |
| `TestJobObjects_ReserveListMarkDeleted` | The `job_object` ledger reserves a path once per job (again on retry), refuses another job's path, and lists only undeleted paths. |
| `TestJobObjects_DeletedWithJob` | Deleting a job deletes its ledger rows. |
| `TestMigration_S3IdsMovedToJobObject` | The migration moves the old `s3_ids` column into `job_object` as export objects (reserved, or deleted for cleaned jobs) and the download path into `s3_path`, and turns the `cleaned` status into the flag; down moves them back. |

## webapp-service

The meme jobs the browser starts (create a meme, replace a meme's media) run on the real job engine, Postgres and MinIO; storage-service (Kafka and gRPC) is a fake that answers each request as the test says.

| test | summary |
|---|---|
| `TestCreateImage_DoneWithMeme_UploadDeleted` | An uploaded image becomes one create_meme request, sent while the upload exists; the job ends done with the meme, and its cleanup deletes the upload and marks it cleaned. |
| `TestCreateVideo_SentAsVideo` | A video upload is sent to storage as a video. |
| `TestCreate_Duplicate` | A duplicate answer ends the job done, flagged duplicate, with the existing meme. |
| `TestStorageFailed_JobFailedWithError_UploadDeleted` | Storage's failure fails the job with its error, and the upload is still deleted. |
| `TestUpdateMedia_Thumbnail_Done` | Replacing a thumbnail sends update_media with the field, the meme and the meme's media type. |
| `TestUpdateMedia_Rejected` | A bad field, a bad meme id, a missing meme or a bad token creates no job. |
| `TestSameTokenTwice_OneJob` | Submitting the same upload twice finds the first job; storage gets one request. |
| `TestGetJob_OtherAccountOrUnknown_NotFound` | A job of another account, an unknown id or a malformed one is not found. |
| `TestUnansweredRequest_ResentWithSameId` | A request that got no answer is sent again with the same request id. |
| `TestDuplicateResponse_Ignored` | A late answer to a finished job's request changes nothing. |
| `TestOverdueJob_Failed` | A job past its deadline fails with "timed out", drops its request and deletes its upload. |
| `TestUploadOwnedByOtherJob_Failed` | An upload another job owns can't be used by a second job: it fails at once. |
| `TestStaleLeaseHolder_WriteRejected` | A pod whose lease expired can't write the job any more; the new holder can. |
| `TestMigrations_UpDownUp` | The migrations run up, down and up again on a fresh database. |
