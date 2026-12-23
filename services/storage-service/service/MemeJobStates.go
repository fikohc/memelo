package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// States of create_meme and recompute_item jobs. Each wraps the EP* steps of
// its status; the video work of ffmpeg-service is done by remote states.

var (
	mediaJobTypes = []entity.JobType{entity.JobTypeCreateMeme, entity.JobTypeRecomputeItem}
	// encodingJobTypes also re-encode a replaced original.
	encodingJobTypes = []entity.JobType{entity.JobTypeCreateMeme, entity.JobTypeRecomputeItem, entity.JobTypeUpdateMedia}
	bothMedia        = []entity.MetadataType{entity.ImageMetadataType, entity.VideoMetadataType}
	imageOnly        = []entity.MetadataType{entity.ImageMetadataType}
	videoOnly        = []entity.MetadataType{entity.VideoMetadataType}
)

func mediaSpec(status entity.JobStatus, media []entity.MetadataType) job.StateSpec {
	return job.StateSpec{Status: status, Types: mediaJobTypes, Media: media}
}

// skipState fills a status that never applies to some jobs, e.g. FRAMING
// of images, so every status of every flow has a state.
type skipState struct{ spec job.StateSpec }

func (s *skipState) Spec() job.StateSpec      { return s.spec }
func (s *skipState) Applies(*entity.Job) bool { return false }
func (s *skipState) Run(context.Context, *job.JobContext) (job.Outcome, error) {
	return job.Next(), nil
}

// encodesOriginal: an update_media job encodes only a replaced original; a
// recompute reads the stored original, which is encoded already.
func encodesOriginal(j *entity.Job) bool {
	if isRecompute(j) {
		return false
	}
	return !isUpdate(j) || updatedField(j) == entity.MediaFieldOriginal
}

// runsExtractor: the LLM extraction runs and its text is saved. A recompute
// of a guarded (manually edited) meme leaves the edited text alone.
func runsExtractor(j *entity.Job) bool {
	return isCreate(j) || (recomputeOptions(j).ComputeExtractor && !j.Data.Guarded)
}

// writesUnguarded: the recompute options write something the edit flags
// don't guard.
func writesUnguarded(opts entity.RecomputeJobOptions, d *entity.JobData) bool {
	return (opts.WritesEditable() && !d.Guarded) || opts.ComputeEmbedding || opts.CheckDuplicates ||
		(opts.ComputeTags && !d.TagsGuarded)
}

// manuallyEdited: a duplicate's recompute doesn't delete a meme edited by
// hand (its text, thumbnail or tags) unless it includes edited memes.
func manuallyEdited(m *entity.ElasticImageMetaData) bool {
	return m.Edited || m.TagsEdited
}

// checksDuplicates: create always; a recompute when asked.
func checksDuplicates(j *entity.Job) bool {
	return isCreate(j) || recomputeOptions(j).CheckDuplicates
}

func mimeOf(typ entity.MetadataType) string {
	if typ == entity.VideoMetadataType {
		return "video/mp4"
	}
	return "image/jpeg"
}

// --- NEW: pick the meme's ids and the input -------------------------------

type newMediaState struct {
	metadata storage.MetadataStorageService
	media    storage.MediaStorageService
	tmp      commonservice.TmpDataService
	log      *slog.Logger
}

func (s *newMediaState) Spec() job.StateSpec      { return mediaSpec(entity.JobStatusNew, bothMedia) }
func (s *newMediaState) Applies(*entity.Job) bool { return true }
func (s *newMediaState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j, d := jc.Job, &jc.Job.Data
	if isCreate(j) {
		if d.ImageId == uuid.Nil {
			d.ImageId, d.S3Id = uuid.New(), uuid.New()
		}
		p := j.Params.CreateMeme
		if p == nil {
			return job.Outcome{}, job.Permanentf("create job without params")
		}
		d.InputPath = p.InputS3Path
		return job.Next(), nil
	}

	p := j.Params.Recompute
	if p == nil || p.TargetImageId == nil {
		return job.Outcome{}, job.Permanentf("recompute item without a target meme")
	}
	target := *p.TargetImageId
	doc, err := s.metadata.GetById(ctx, []uuid.UUID{j.AccountId}, target)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("get meme %s: %w", target, err)
	}
	if doc == nil {
		return job.Outcome{}, job.Permanentf("meme %s not found", target)
	}
	if doc.Type != j.MediaType {
		return job.Outcome{}, job.Permanentf("meme %s is a %s, not a %s", target, doc.Type, j.MediaType)
	}
	opts := recomputeOptions(j)
	// The edit flags guard the editable fields: a guarded meme still gets
	// what nobody edits (embedding, duplicates). Hand-edited tags have a flag
	// of their own.
	d.Guarded = doc.Edited && !opts.IncludeManualEdited
	d.TagsGuarded = doc.TagsEdited && !opts.IncludeManualEdited
	if !writesUnguarded(opts, d) {
		s.log.InfoContext(ctx, "recompute: skipping manually edited meme", "imageId", doc.ImageId,
			"edited", doc.Edited, "tagsEdited", doc.TagsEdited)
		j.Result.Skipped = true
		return job.Goto(entity.JobStatusDone), nil
	}
	d.ImageId, d.S3Id = doc.ImageId, doc.S3Id
	d.MemeCreated = doc.Created
	// Seeded: a recompute keeps the stored hash, size and embedding unless
	// it computes them, and checks duplicates with them.
	d.Hash = doc.Hash
	d.Embedding = doc.EmbeddingList
	if doc.ImageSize != nil {
		d.OriginalSize = *doc.ImageSize
	}

	if d.InputPath == "" {
		path, err := copyStoredOriginal(ctx, s.media, s.tmp, doc, s.log)
		if err != nil {
			return job.Outcome{}, err
		}
		d.InputPath = path
	}
	// Nothing is re-encoded: the copy is the original.
	d.OriginalPath = d.InputPath
	return job.Next(), nil
}

// copyStoredOriginal copies a meme's stored original to the temp bucket,
// which ffmpeg-service reads; inside a job scope the copy is the job's.
func copyStoredOriginal(
	ctx context.Context,
	media storage.MediaStorageService,
	tmp commonservice.TmpDataService,
	doc *entity.ElasticImageMetaData,
	log *slog.Logger,
) (string, error) {
	raw, err := media.Read(ctx, doc.S3Id, storageMediaType(doc.Type, SavedOriginal))
	if err != nil {
		return "", fmt.Errorf("read stored original of %s: %w", doc.ImageId, err)
	}
	defer helper.QuietClose(raw, log)
	reader, err := raw.Reader()
	if err != nil {
		return "", fmt.Errorf("read stored original of %s: %w", doc.ImageId, err)
	}
	defer helper.QuietClose(reader, log)
	copied, err := tmp.ByReaderUpload(ctx, mimeOf(doc.Type), reader)
	if err != nil {
		return "", fmt.Errorf("copy stored original of %s: %w", doc.ImageId, err)
	}
	return copied.GetS3Path(ctx)
}

// --- HASHING: EP00 hash, EP10 duplicate by hash ----------------------------

type hashingState struct {
	p         *jobPipeline
	hash      ExtractPipelineStep
	dupByHash ExtractPipelineStep
	log       *slog.Logger
}

func (s *hashingState) Spec() job.StateSpec      { return mediaSpec(entity.JobStatusHashing, bothMedia) }
func (s *hashingState) Applies(*entity.Job) bool { return true }
func (s *hashingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j := jc.Job
	// The hash step keeps a stored hash: a recompute hashes only a meme
	// that has none.
	if _, err := s.p.runStep(ctx, jc, s.hash); err != nil {
		return job.Outcome{}, err
	}
	if !checksDuplicates(j) {
		return job.Next(), nil
	}
	pc, err := s.p.runStep(ctx, jc, s.dupByHash)
	if err != nil {
		return job.Outcome{}, err
	}
	if pc.Duplicate == nil {
		return job.Next(), nil
	}
	if isCreate(j) {
		return createDuplicate(j, pc), nil
	}
	// Same bytes: the older meme goes.
	return decideDuplicate(ctx, j, pc.Duplicate, olderLoses(j, pc.Duplicate), s.log), nil
}

// createDuplicate ends a create_meme job whose media is a duplicate: the
// existing meme wins.
func createDuplicate(j *entity.Job, pc *MetadataPipelineContext) job.Outcome {
	dupId := pc.Duplicate.ImageId
	j.Result.MemeId = &dupId
	return job.Goto(entity.JobStatusDuplicate)
}

// olderLoses names the older meme of the pair, by creation time and then by
// id, so the two memes' recomputes always agree.
func olderLoses(j *entity.Job, other *entity.ElasticImageMetaData) entity.DuplicateLoser {
	if j.Data.MemeCreated != other.Created {
		if j.Data.MemeCreated < other.Created {
			return entity.DuplicateLoserSelf
		}
		return entity.DuplicateLoserOther
	}
	if bytes.Compare(j.Data.ImageId[:], other.ImageId[:]) < 0 {
		return entity.DuplicateLoserSelf
	}
	return entity.DuplicateLoserOther
}

// smallerLoses names the meme of lower resolution; for equal ones the older.
func smallerLoses(j *entity.Job, self, other entity.Sizes, otherDoc *entity.ElasticImageMetaData) entity.DuplicateLoser {
	sp, op := self.Width*self.Height, other.Width*other.Height
	switch {
	case sp < op:
		return entity.DuplicateLoserSelf
	case sp > op:
		return entity.DuplicateLoserOther
	default:
		return olderLoses(j, otherDoc)
	}
}

// decideDuplicate records which meme of a recompute's duplicate pair is
// deleted. A manually edited loser is kept unless the recompute includes
// edited memes; then both stay. If the recomputed meme loses, nothing more
// is computed for it: SAVING deletes it.
func decideDuplicate(
	ctx context.Context,
	j *entity.Job,
	other *entity.ElasticImageMetaData,
	loser entity.DuplicateLoser,
	log *slog.Logger,
) job.Outcome {
	d := &j.Data
	keepEdited := !recomputeOptions(j).IncludeManualEdited
	if (loser == entity.DuplicateLoserSelf && (d.Guarded || d.TagsGuarded)) || (loser == entity.DuplicateLoserOther && manuallyEdited(other) && keepEdited) {
		log.InfoContext(ctx, "recompute: duplicate kept, the meme to delete is manually edited",
			"imageId", d.ImageId, "duplicateImageId", other.ImageId, "loser", loser)
		d.DuplicateId, d.DuplicateLoser = nil, ""
		return job.Next()
	}
	log.InfoContext(ctx, "recompute: duplicate found",
		"imageId", d.ImageId, "duplicateImageId", other.ImageId, "loser", loser)
	dupId := other.ImageId
	d.DuplicateId, d.DuplicateLoser = &dupId, loser
	if loser == entity.DuplicateLoserSelf {
		return job.Goto(entity.JobStatusSaving)
	}
	return job.Next()
}

// --- ENCODING: image locally (EP20), video by ffmpeg ------------------------

type imageEncodingState struct {
	p      *jobPipeline
	encode ExtractPipelineStep
}

func (s *imageEncodingState) Spec() job.StateSpec {
	return job.StateSpec{Status: entity.JobStatusEncoding, Types: encodingJobTypes, Media: imageOnly}
}
func (s *imageEncodingState) Applies(j *entity.Job) bool { return encodesOriginal(j) }
func (s *imageEncodingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	_, err := s.p.runStep(ctx, jc, s.encode)
	return job.Next(), err
}

// videoSliceOverlap is the overlap of consecutive video slices.
const videoSliceOverlap = 2 * time.Second

const (
	kindConvert   = "convert"
	kindSlice     = "slice"
	kindThumbnail = "thumbnail"
)

type videoEncodingState struct{}

func (s *videoEncodingState) Spec() job.StateSpec {
	return job.StateSpec{Status: entity.JobStatusEncoding, Types: encodingJobTypes, Media: videoOnly}
}
func (s *videoEncodingState) Applies(j *entity.Job) bool { return encodesOriginal(j) }
func (s *videoEncodingState) Send(_ context.Context, jc *job.JobContext) ([]job.OutboundRequest, error) {
	return []job.OutboundRequest{{
		Kind:    kindConvert,
		Payload: entity.FfmpegRequest{Action: entity.FfmpegActionConvertToMp4, InputS3Path: jc.Job.Data.InputPath},
	}}, nil
}
func (s *videoEncodingState) OnResponse(_ context.Context, jc *job.JobContext, req *entity.JobRequest) error {
	if req.Response.OutputS3Path == "" {
		return job.Permanentf("ffmpeg convert returned no output")
	}
	// Owned by ffmpeg-service, kept for its retention: never in our ledger.
	jc.Job.Data.OriginalPath = req.Response.OutputS3Path
	return nil
}
func (s *videoEncodingState) Done(context.Context, *job.JobContext) (job.Outcome, error) {
	return job.Next(), nil
}

// --- PROCESSING: thumbnail (and video slices) -------------------------------

// needsThumbnail: a recompute that doesn't update the stored items needs
// none, nor one of a guarded meme (the thumbnail is editable).
func needsThumbnail(j *entity.Job) bool {
	return isCreate(j) || (recomputeOptions(j).UpdateStorageItems && !j.Data.Guarded)
}

// needsSlices: embeddings and the LLM extraction of videos run per slice.
func needsSlices(j *entity.Job) bool {
	return runsExtractor(j) || needsEmbedding(j)
}

type imageProcessingState struct {
	p     *jobPipeline
	thumb ExtractPipelineStep
}

func (s *imageProcessingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusProcessing, imageOnly)
}
func (s *imageProcessingState) Applies(j *entity.Job) bool { return needsThumbnail(j) }
func (s *imageProcessingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	_, err := s.p.runStep(ctx, jc, s.thumb)
	return job.Next(), err
}

type videoProcessingState struct {
	p         *jobPipeline
	converter ocr.ImageConveter
	tmp       commonservice.TmpDataService
	cfg       *conf.CommonExtractingConfig
	log       *slog.Logger
}

func (s *videoProcessingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusProcessing, videoOnly)
}
func (s *videoProcessingState) Applies(j *entity.Job) bool {
	return needsThumbnail(j) || needsSlices(j)
}
func (s *videoProcessingState) Send(_ context.Context, jc *job.JobContext) ([]job.OutboundRequest, error) {
	j := jc.Job
	var reqs []job.OutboundRequest
	if needsSlices(j) {
		reqs = append(reqs, job.OutboundRequest{Kind: kindSlice, Payload: entity.FfmpegRequest{
			Action:          entity.FfmpegActionSliceVideo,
			InputS3Path:     j.Data.OriginalPath,
			IntervalSeconds: s.cfg.VideoSliceIntervalSec,
			OverlapSeconds:  int(videoSliceOverlap / time.Second),
		}})
	}
	if needsThumbnail(j) {
		reqs = append(reqs, job.OutboundRequest{Kind: kindThumbnail, Payload: entity.FfmpegRequest{
			Action:      entity.FfmpegActionExtractThumbnail,
			InputS3Path: j.Data.OriginalPath,
		}})
	}
	return reqs, nil
}
func (s *videoProcessingState) OnResponse(_ context.Context, jc *job.JobContext, req *entity.JobRequest) error {
	d := &jc.Job.Data
	switch req.Kind {
	case kindSlice:
		d.Slices = make([]entity.JobSlice, 0, len(req.Response.Slices))
		for i, sl := range req.Response.Slices {
			sl.Number = i
			d.Slices = append(d.Slices, sl)
		}
	case kindThumbnail:
		if req.Response.OutputS3Path == "" {
			return job.Permanentf("ffmpeg thumbnail returned no output")
		}
		d.FramePath = req.Response.OutputS3Path
	default:
		return job.Permanentf("unexpected %s response in %s", req.Kind, jc.Job.Status)
	}
	return nil
}

// Done turns the extracted frame into the thumbnail; the frame also gives
// the size of the video.
func (s *videoProcessingState) Done(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	d := &jc.Job.Data
	if d.FramePath == "" {
		return job.Next(), nil
	}
	frame, err := s.p.wrap(ctx, d.FramePath)
	if err != nil {
		return job.Outcome{}, err
	}
	defer helper.QuietClose(frame, s.log)

	w, h, err := s.converter.GetSize(ctx, frame)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("get frame size: %w", err)
	}
	thumbData, err := s.converter.MakeThumbnail(ctx, frame)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("make thumbnail: %w", err)
	}
	thumb, err := s.tmp.WrapData(ctx, "image/jpeg", thumbData)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("wrap thumbnail: %w", err)
	}
	defer helper.QuietClose(thumb, s.log)
	tw, th, err := s.converter.GetSize(ctx, thumb)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("get thumbnail size: %w", err)
	}
	if d.ThumbnailPath, err = thumb.GetS3Path(ctx); err != nil {
		return job.Outcome{}, fmt.Errorf("upload thumbnail: %w", err)
	}
	d.OriginalSize = entity.Sizes{Width: w, Height: h}
	d.ThumbnailSize = entity.Sizes{Width: tw, Height: th}
	return job.Next(), nil
}

// --- FRAMING: a frame per video slice, for embedders that embed frames -------

const kindFramePrefix = "frame-"

type framingState struct {
	embedder ocr.LlmEmbeddingExtractor
}

func (s *framingState) Spec() job.StateSpec { return mediaSpec(entity.JobStatusFraming, videoOnly) }
func (s *framingState) Applies(j *entity.Job) bool {
	return s.embedder.EmbedsVideoAsFrames() && needsEmbedding(j) && len(j.Data.Slices) > 0
}
func (s *framingState) Send(_ context.Context, jc *job.JobContext) ([]job.OutboundRequest, error) {
	reqs := make([]job.OutboundRequest, 0, len(jc.Job.Data.Slices))
	for i, sl := range jc.Job.Data.Slices {
		reqs = append(reqs, job.OutboundRequest{
			Kind:    kindFramePrefix + strconv.Itoa(i),
			Payload: entity.FfmpegRequest{Action: entity.FfmpegActionExtractThumbnail, InputS3Path: sl.Path},
		})
	}
	return reqs, nil
}
func (s *framingState) OnResponse(_ context.Context, jc *job.JobContext, req *entity.JobRequest) error {
	slices := jc.Job.Data.Slices
	i, err := strconv.Atoi(strings.TrimPrefix(req.Kind, kindFramePrefix))
	if err != nil || !strings.HasPrefix(req.Kind, kindFramePrefix) || i < 0 || i >= len(slices) {
		return job.Permanentf("unexpected %s response in %s", req.Kind, jc.Job.Status)
	}
	if req.Response.OutputS3Path == "" {
		return job.Permanentf("ffmpeg returned no frame of slice %d", i)
	}
	// Owned by ffmpeg-service, kept for its retention: never in our ledger.
	slices[i].FramePath = req.Response.OutputS3Path
	return nil
}
func (s *framingState) Done(context.Context, *job.JobContext) (job.Outcome, error) {
	return job.Next(), nil
}

// --- EMBEDDING: EP30 ---------------------------------------------------------

// needsEmbedding: create, a recompute asked to, or one that checks
// duplicates of a meme without a stored embedding.
func needsEmbedding(j *entity.Job) bool {
	o := recomputeOptions(j)
	return isCreate(j) || o.ComputeEmbedding || (o.CheckDuplicates && len(j.Data.Embedding) == 0)
}

type embeddingState struct {
	p          *jobPipeline
	image, vid ExtractPipelineStep
}

func (s *embeddingState) Spec() job.StateSpec        { return mediaSpec(entity.JobStatusEmbedding, bothMedia) }
func (s *embeddingState) Applies(j *entity.Job) bool { return needsEmbedding(j) }
func (s *embeddingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	_, err := s.p.runStep(ctx, jc, byMedia(jc.Job, s.image, s.vid))
	return job.Next(), err
}

func byMedia(j *entity.Job, image, video ExtractPipelineStep) ExtractPipelineStep {
	if j.MediaType == entity.VideoMetadataType {
		return video
	}
	return image
}

// --- DEDUPLICATING: EP40 -----------------------------------------------------

type deduplicatingState struct {
	p          *jobPipeline
	image, vid ExtractPipelineStep
	media      storage.MediaStorageService
	tmp        commonservice.TmpDataService
	log        *slog.Logger
}

func (s *deduplicatingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusDeduplicating, bothMedia)
}
func (s *deduplicatingState) Applies(j *entity.Job) bool {
	return checksDuplicates(j) && j.Data.DuplicateId == nil
}

// Run finds a duplicate by embedding. A create ends as DUPLICATE; for a
// recompute COMPARING decides which meme goes. ffmpeg probes a video in the
// temp bucket only, so the duplicate's original is copied there.
func (s *deduplicatingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j := jc.Job
	pc, err := s.p.runStep(ctx, jc, byMedia(j, s.image, s.vid))
	if err != nil {
		return job.Outcome{}, err
	}
	if pc.Duplicate == nil {
		return job.Next(), nil
	}
	if isCreate(j) {
		return createDuplicate(j, pc), nil
	}
	if j.MediaType == entity.VideoMetadataType && j.Data.DuplicateInputPath == "" {
		path, err := copyStoredOriginal(ctx, s.media, s.tmp, pc.Duplicate, s.log)
		if err != nil {
			return job.Outcome{}, err
		}
		j.Data.DuplicateInputPath = path
	}
	return job.Next(), nil
}

// --- COMPARING: which meme of a recompute's duplicate pair goes --------------

// comparing applies to a recompute that found a duplicate by embedding:
// one found by hash is decided at HASHING.
func comparing(j *entity.Job) bool {
	return isRecompute(j) && j.Data.DuplicateId != nil && j.Data.DuplicateLoser == ""
}

// getDuplicate reads the duplicate found; nil if it is gone meanwhile, and
// then the job forgets it.
func getDuplicate(ctx context.Context, metadata storage.MetadataStorageService, j *entity.Job) (*entity.ElasticImageMetaData, error) {
	other, err := metadata.GetById(ctx, []uuid.UUID{j.AccountId}, *j.Data.DuplicateId)
	if err != nil {
		return nil, fmt.Errorf("get duplicate %s: %w", *j.Data.DuplicateId, err)
	}
	if other == nil {
		j.Data.DuplicateId, j.Data.DuplicateInputPath = nil, ""
	}
	return other, nil
}

type imageComparingState struct {
	p         *jobPipeline
	metadata  storage.MetadataStorageService
	media     storage.MediaStorageService
	converter ocr.ImageConveter
	log       *slog.Logger
}

func (s *imageComparingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusComparing, imageOnly)
}
func (s *imageComparingState) Applies(j *entity.Job) bool { return comparing(j) }
func (s *imageComparingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j := jc.Job
	other, err := getDuplicate(ctx, s.metadata, j)
	if err != nil || other == nil {
		return job.Next(), err
	}

	self, err := s.p.wrap(ctx, j.Data.OriginalPath)
	if err != nil {
		return job.Outcome{}, err
	}
	defer helper.QuietClose(self, s.log)
	sw, sh, err := s.converter.GetSize(ctx, self)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("get size of %s: %w", j.Data.ImageId, err)
	}

	otherData, err := s.media.GetS3BackedData(ctx, other.S3Id, storageMediaType(other.Type, SavedOriginal))
	if err != nil {
		return job.Outcome{}, fmt.Errorf("read original of duplicate %s: %w", other.ImageId, err)
	}
	defer helper.QuietClose(otherData, s.log)
	ow, oh, err := s.converter.GetSize(ctx, otherData)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("get size of duplicate %s: %w", other.ImageId, err)
	}

	loser := smallerLoses(j, entity.Sizes{Width: sw, Height: sh}, entity.Sizes{Width: ow, Height: oh}, other)
	return decideDuplicate(ctx, j, other, loser, s.log), nil
}

const (
	kindProbeSelf  = "probe-self"
	kindProbeOther = "probe-other"
)

type videoComparingState struct {
	metadata storage.MetadataStorageService
	log      *slog.Logger
}

func (s *videoComparingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusComparing, videoOnly)
}
func (s *videoComparingState) Applies(j *entity.Job) bool {
	return comparing(j) && j.Data.DuplicateInputPath != ""
}
func (s *videoComparingState) Send(_ context.Context, jc *job.JobContext) ([]job.OutboundRequest, error) {
	d := &jc.Job.Data
	return []job.OutboundRequest{
		{Kind: kindProbeSelf, Payload: entity.FfmpegRequest{Action: entity.FfmpegActionProbe, InputS3Path: d.OriginalPath}},
		{Kind: kindProbeOther, Payload: entity.FfmpegRequest{Action: entity.FfmpegActionProbe, InputS3Path: d.DuplicateInputPath}},
	}, nil
}
func (s *videoComparingState) OnResponse(_ context.Context, jc *job.JobContext, req *entity.JobRequest) error {
	size := entity.Sizes{Width: req.Response.Width, Height: req.Response.Height}
	if size.Width <= 0 || size.Height <= 0 {
		return job.Permanentf("ffmpeg probe returned no size for %s", req.Kind)
	}
	switch req.Kind {
	case kindProbeSelf:
		jc.Job.Data.SelfSize = size
	case kindProbeOther:
		jc.Job.Data.DuplicateSize = size
	default:
		return job.Permanentf("unexpected %s response in %s", req.Kind, jc.Job.Status)
	}
	return nil
}
func (s *videoComparingState) Done(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j := jc.Job
	other, err := getDuplicate(ctx, s.metadata, j)
	if err != nil || other == nil {
		return job.Next(), err
	}
	loser := smallerLoses(j, j.Data.SelfSize, j.Data.DuplicateSize, other)
	return decideDuplicate(ctx, j, other, loser, s.log), nil
}

// --- EXTRACTING: EP52 --------------------------------------------------------

type extractingState struct {
	p          *jobPipeline
	image, vid ExtractPipelineStep
}

func (s *extractingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusExtracting, bothMedia)
}
func (s *extractingState) Applies(j *entity.Job) bool { return runsExtractor(j) }
func (s *extractingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	_, err := s.p.runStep(ctx, jc, byMedia(jc.Job, s.image, s.vid))
	return job.Next(), err
}

// --- TAGGING: EP53 -----------------------------------------------------------

type taggingState struct {
	p      *jobPipeline
	tagger ocr.LlmTagger
	step   ExtractPipelineStep
}

func (s *taggingState) Spec() job.StateSpec { return mediaSpec(entity.JobStatusTagging, imageOnly) }
func (s *taggingState) Applies(j *entity.Job) bool {
	return s.tagger.Enabled() && (isCreate(j) || (recomputeOptions(j).ComputeTags && !j.Data.TagsGuarded))
}
func (s *taggingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	_, err := s.p.runStep(ctx, jc, s.step)
	return job.Next(), err
}

// --- AUDIO_EXTRACTING: audio of slices with music, by ffmpeg -----------------

const kindAudioPrefix = "audio-"

// needsMusicRecognition: the extraction ran and heard music in a slice.
func needsMusicRecognition(recognizer ocr.MusicRecognizer, j *entity.Job) bool {
	if !recognizer.Enabled() || !runsExtractor(j) {
		return false
	}
	return len(musicSliceIndexes(j)) > 0
}

// musicSliceIndexes are the indexes in Data.Slices of the slices the LLM
// heard music in, in order.
func musicSliceIndexes(j *entity.Job) []int {
	var idx []int
	for i, sl := range j.Data.Slices {
		for _, r := range j.Data.ResultPerVideoSlices {
			if r.SliceNumber == sl.Number && r.Result.HasMusic {
				idx = append(idx, i)
				break
			}
		}
	}
	return idx
}

// pickEvenly picks at most n of items, evenly spaced, the first and the last
// included; with n = 1 the middle one.
func pickEvenly(items []int, n int) []int {
	k := len(items)
	if n <= 0 || k == 0 {
		return nil
	}
	if k <= n {
		return slices.Clone(items)
	}
	if n == 1 {
		return []int{items[(k-1)/2]}
	}
	picked := make([]int, 0, n)
	for j := range n {
		pos := int(math.Round(float64(j*(k-1)) / float64(n-1)))
		picked = append(picked, items[pos])
	}
	return picked
}

type audioExtractingState struct {
	recognizer ocr.MusicRecognizer
	cfg        *conf.AuddConfig
}

func (s *audioExtractingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusAudioExtracting, videoOnly)
}
func (s *audioExtractingState) Applies(j *entity.Job) bool {
	return needsMusicRecognition(s.recognizer, j)
}
func (s *audioExtractingState) Send(_ context.Context, jc *job.JobContext) ([]job.OutboundRequest, error) {
	picked := pickEvenly(musicSliceIndexes(jc.Job), s.cfg.SlicesLimit())
	reqs := make([]job.OutboundRequest, 0, len(picked))
	for _, i := range picked {
		reqs = append(reqs, job.OutboundRequest{
			Kind:    kindAudioPrefix + strconv.Itoa(i),
			Payload: entity.FfmpegRequest{Action: entity.FfmpegActionExtractAudio, InputS3Path: jc.Job.Data.Slices[i].Path},
		})
	}
	return reqs, nil
}
func (s *audioExtractingState) OnResponse(_ context.Context, jc *job.JobContext, req *entity.JobRequest) error {
	videoSlices := jc.Job.Data.Slices
	i, err := strconv.Atoi(strings.TrimPrefix(req.Kind, kindAudioPrefix))
	if err != nil || !strings.HasPrefix(req.Kind, kindAudioPrefix) || i < 0 || i >= len(videoSlices) {
		return job.Permanentf("unexpected %s response in %s", req.Kind, jc.Job.Status)
	}
	// No output: the slice has no audio stream, so nothing to recognize.
	// Owned by ffmpeg-service, kept for its retention: never in our ledger.
	videoSlices[i].AudioPath = req.Response.OutputS3Path
	return nil
}
func (s *audioExtractingState) Done(context.Context, *job.JobContext) (job.Outcome, error) {
	return job.Next(), nil
}

// --- RECOGNIZING_MUSIC: EP54 -------------------------------------------------

type recognizingMusicState struct {
	p          *jobPipeline
	recognizer ocr.MusicRecognizer
	step       ExtractPipelineStep
}

func (s *recognizingMusicState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusRecognizingMusic, videoOnly)
}
func (s *recognizingMusicState) Applies(j *entity.Job) bool {
	return needsMusicRecognition(s.recognizer, j) &&
		slices.ContainsFunc(j.Data.Slices, func(sl entity.JobSlice) bool { return sl.AudioPath != "" })
}
func (s *recognizingMusicState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	_, err := s.p.runStep(ctx, jc, s.step)
	return job.Next(), err
}

// --- SAVING ------------------------------------------------------------------

type savingState struct {
	p        *jobPipeline
	save     PipelineSaveService
	metadata storage.MetadataStorageService
	media    storage.MediaStorageService
	ledger   storage.JobObjectStorage
	log      *slog.Logger
}

func (s *savingState) Spec() job.StateSpec      { return mediaSpec(entity.JobStatusSaving, bothMedia) }
func (s *savingState) Applies(*entity.Job) bool { return true }
func (s *savingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j, d := jc.Job, &jc.Job.Data
	l, err := s.p.load(ctx, j)
	if err != nil {
		return job.Outcome{}, err
	}
	defer helper.QuietClose(l, s.log)

	artifacts := []struct {
		typ  SavedArtifactType
		path string
	}{{SavedOriginal, d.OriginalPath}, {SavedThumb, d.ThumbnailPath}}
	if isRecompute(j) {
		// The stored original is never rewritten by a recompute.
		artifacts = artifacts[1:]
	}
	for _, a := range artifacts {
		if a.path == "" {
			continue
		}
		data, err := s.p.wrap(ctx, a.path)
		if err != nil {
			return job.Outcome{}, err
		}
		l.pc.StorageArtifacts = append(l.pc.StorageArtifacts, MetadataStorageArtifact{Type: a.typ, Data: data})
	}

	if isCreate(j) {
		return s.saveNew(ctx, j, l.pc)
	}
	return s.saveRecomputed(ctx, jc, l.pc)
}

func (s *savingState) saveNew(ctx context.Context, j *entity.Job, pc *MetadataPipelineContext) (job.Outcome, error) {
	d := &j.Data
	// The meme's objects are the job's until DONE hands them over, so a job
	// failing after a partial save leaves nothing behind. A retry writes the
	// same paths: the ids were fixed at NEW.
	for _, a := range pc.StorageArtifacts {
		path := storage.MediaObjectPath(d.S3Id, storageMediaType(j.MediaType, a.Type))
		if err := s.ledger.Reserve(ctx, j.Id, entity.BucketMedia, path, false); err != nil {
			return job.Outcome{}, err
		}
	}
	now := time.Now().UnixMicro()
	meme := &entity.ElasticImageMetaData{
		ImageId:   d.ImageId,
		Type:      j.MediaType,
		S3Id:      d.S3Id,
		AccountId: j.AccountId,
		Created:   j.CreatedAt.UnixMicro(),
		Updated:   now,
	}
	err := s.save.Save(ctx, meme, pc, PipelineSaveConfig{SaveHash: true, SaveExtractor: true, SaveArtifacts: true, SaveEmbedding: true, SaveTags: true})
	if err != nil {
		return job.Outcome{}, fmt.Errorf("pipeline save failed: %w", err)
	}
	memeId := d.ImageId
	j.Result.MemeId = &memeId
	return job.Goto(entity.JobStatusDone), nil
}

func (s *savingState) saveRecomputed(ctx context.Context, jc *job.JobContext, pc *MetadataPipelineContext) (job.Outcome, error) {
	j, d := jc.Job, &jc.Job.Data
	accounts := []uuid.UUID{j.AccountId}
	opts := recomputeOptions(j)

	// A duplicate deleted by an earlier attempt may have left its objects.
	if err := s.finishDeleting(ctx, jc); err != nil {
		return job.Outcome{}, err
	}

	self, err := s.metadata.GetById(ctx, accounts, d.ImageId)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("get meme %s: %w", d.ImageId, err)
	}
	memeId := d.ImageId
	if self == nil {
		if d.DuplicateLoser == entity.DuplicateLoserSelf && j.Result.MemeId != nil {
			// Deleted as a duplicate by an earlier attempt.
			return job.Goto(entity.JobStatusDuplicate), nil
		}
		return job.Outcome{}, job.Permanentf("meme %s was deleted during recompute", d.ImageId)
	}
	// Edited meanwhile: the editable fields are left alone too.
	guarded := self.Edited && !opts.IncludeManualEdited
	tagsGuarded := self.TagsEdited && !opts.IncludeManualEdited

	if d.DuplicateId != nil && d.DuplicateLoser != "" {
		other, err := s.metadata.GetById(ctx, accounts, *d.DuplicateId)
		if err != nil {
			return job.Outcome{}, fmt.Errorf("get duplicate %s: %w", *d.DuplicateId, err)
		}
		switch {
		case other == nil && d.DuplicateLoser == entity.DuplicateLoserSelf:
			// The meme it duplicates is gone: keep this one. Nothing else
			// was computed for it, so nothing is saved.
			s.log.InfoContext(ctx, "recompute: duplicate gone, meme kept", "imageId", d.ImageId, "duplicateImageId", *d.DuplicateId)
			j.Result.MemeId, j.Result.Skipped = &memeId, true
			return job.Goto(entity.JobStatusDone), nil
		case other == nil:
			// Deleted already, by this job or by the other meme's recompute.
		case d.DuplicateLoser == entity.DuplicateLoserSelf:
			if guarded || tagsGuarded {
				s.log.InfoContext(ctx, "recompute: meme edited meanwhile, duplicate kept", "imageId", d.ImageId)
				j.Result.MemeId, j.Result.Skipped = &memeId, true
				return job.Goto(entity.JobStatusDone), nil
			}
			keptId := other.ImageId
			j.Result.MemeId = &keptId
			if err := s.deleteMeme(ctx, jc, self); err != nil {
				return job.Outcome{}, err
			}
			return job.Goto(entity.JobStatusDuplicate), nil
		case manuallyEdited(other) && !opts.IncludeManualEdited:
			s.log.InfoContext(ctx, "recompute: duplicate edited meanwhile, kept", "duplicateImageId", other.ImageId)
		default:
			deletedId := other.ImageId
			j.Result.DeletedMemeId = &deletedId
			if err := s.deleteMeme(ctx, jc, other); err != nil {
				return job.Outcome{}, err
			}
		}
	}

	cfg := PipelineSaveConfig{
		// The stored hash, original and embedding are kept unless missing
		// or asked for.
		SaveHash:      self.Hash == "",
		SaveExtractor: opts.ComputeExtractor && !guarded,
		SaveArtifacts: opts.UpdateStorageItems && !guarded,
		SaveEmbedding: opts.ComputeEmbedding || len(self.EmbeddingList) == 0,
		SaveTags:      opts.ComputeTags && !tagsGuarded,
		IfUnchanged:   true,
	}
	if cfg.SaveExtractor || cfg.SaveArtifacts {
		// The edited fields were recomputed.
		self.Edited = false
	}
	if cfg.SaveTags && pc.Tags != nil {
		// The hand-edited tags were recomputed.
		self.TagsEdited = false
	}
	err = s.save.Save(ctx, self, pc, cfg)
	if errors.Is(err, storage.ErrDocumentChanged) {
		// Changed (e.g. edited) since read: SAVING runs again on a fresh read.
		return job.Outcome{}, fmt.Errorf("recompute: meme %s changed while saving, retrying: %w", d.ImageId, err)
	}
	if err != nil {
		return job.Outcome{}, fmt.Errorf("pipeline save failed: %w", err)
	}
	j.Result.MemeId = &memeId
	return job.Goto(entity.JobStatusDone), nil
}

// deleteMeme deletes a meme a recompute found to be a duplicate: its
// document first, so it leaves search at once, then its objects. The objects
// are recorded in the job before, so a retry finds them once the document
// is gone.
func (s *savingState) deleteMeme(ctx context.Context, jc *job.JobContext, m *entity.ElasticImageMetaData) error {
	s.log.InfoContext(ctx, "recompute: deleting duplicate meme", "imageId", jc.Job.Data.ImageId, "deletedImageId", m.ImageId)
	jc.Job.Data.DeletingMedia = &entity.DeletingMedia{S3Id: m.S3Id, Type: m.Type}
	if err := jc.Checkpoint(ctx); err != nil {
		return err
	}
	if err := s.metadata.DeleteById(ctx, []uuid.UUID{jc.Job.AccountId}, m.ImageId); err != nil {
		return fmt.Errorf("delete meme %s: %w", m.ImageId, err)
	}
	return s.finishDeleting(ctx, jc)
}

// finishDeleting deletes the objects of a meme deleted as a duplicate.
func (s *savingState) finishDeleting(ctx context.Context, jc *job.JobContext) error {
	dm := jc.Job.Data.DeletingMedia
	if dm == nil {
		return nil
	}
	for _, t := range []SavedArtifactType{SavedOriginal, SavedThumb} {
		if err := s.media.Delete(ctx, dm.S3Id, storageMediaType(dm.Type, t)); err != nil {
			return fmt.Errorf("delete objects of %s: %w", dm.S3Id, err)
		}
	}
	jc.Job.Data.DeletingMedia = nil
	return nil
}

// --- constructors --------------------------------------------------------------

func newJobPipeline(tmp commonservice.TmpDataService) *jobPipeline {
	return &jobPipeline{tmp: tmp, log: slog.With("service", "JobPipeline")}
}

func NewNewMediaJobState(metadata storage.MetadataStorageService, media storage.MediaStorageService, tmp commonservice.TmpDataService) job.State {
	return &newMediaState{metadata: metadata, media: media, tmp: tmp, log: slog.With("state", "new")}
}

func NewHashingJobState(tmp commonservice.TmpDataService, metadata storage.MetadataStorageService) job.State {
	return &hashingState{p: newJobPipeline(tmp), hash: NewCalcHashPipelineStep(), dupByHash: NewImageCheckDuplicateByHashPipelineStep(metadata), log: slog.With("state", "hashing")}
}

func NewImageEncodingJobState(tmp commonservice.TmpDataService, encoder MediaEncoderService) job.State {
	return &imageEncodingState{p: newJobPipeline(tmp), encode: NewEncodeOriginalPipelineStep(encoder)}
}

func NewVideoEncodingJobState() job.State {
	return &videoEncodingState{}
}

func NewImageProcessingJobState(tmp commonservice.TmpDataService, encoder MediaEncoderService) job.State {
	return &imageProcessingState{p: newJobPipeline(tmp), thumb: NewCreateThumbnailPipelineStep(encoder)}
}

func NewVideoProcessingJobState(tmp commonservice.TmpDataService, converter ocr.ImageConveter, cfg *conf.CommonExtractingConfig) job.State {
	return &videoProcessingState{p: newJobPipeline(tmp), converter: converter, tmp: tmp, cfg: cfg, log: slog.With("state", "processing")}
}

func NewFramingJobState(embedder ocr.LlmEmbeddingExtractor) job.State {
	return &framingState{embedder: embedder}
}

// NewImageFramingJobState fills FRAMING of image jobs: images have no frames.
func NewImageFramingJobState() job.State {
	return &skipState{spec: job.StateSpec{Status: entity.JobStatusFraming, Types: encodingJobTypes, Media: imageOnly}}
}

func NewEmbeddingJobState(tmp commonservice.TmpDataService, embedder ocr.LlmEmbeddingExtractor) job.State {
	return &embeddingState{p: newJobPipeline(tmp), image: NewImageCalcEmbeddingPipelineStep(embedder), vid: NewVidCalcEmbeddingsPipelineStep(embedder)}
}

func NewDeduplicatingJobState(
	tmp commonservice.TmpDataService,
	metadata storage.MetadataStorageService,
	media storage.MediaStorageService,
	extractor ocr.LlmMediaExtractor,
	cfg *conf.Config,
) job.State {
	return &deduplicatingState{
		p:     newJobPipeline(tmp),
		image: NewCheckDuplicateByEmbeddingImgPipelineStep(metadata, media, extractor, cfg),
		vid:   NewCheckDuplicateByEmbeddingVidPipelineStep(metadata, cfg),
		media: media,
		tmp:   tmp,
		log:   slog.With("state", "deduplicating"),
	}
}

func NewImageComparingJobState(
	tmp commonservice.TmpDataService,
	metadata storage.MetadataStorageService,
	media storage.MediaStorageService,
	converter ocr.ImageConveter,
) job.State {
	return &imageComparingState{p: newJobPipeline(tmp), metadata: metadata, media: media, converter: converter, log: slog.With("state", "comparing")}
}

func NewVideoComparingJobState(metadata storage.MetadataStorageService) job.State {
	return &videoComparingState{metadata: metadata, log: slog.With("state", "comparing")}
}

func NewExtractingJobState(tmp commonservice.TmpDataService, extractor ocr.LlmMediaExtractor) job.State {
	return &extractingState{p: newJobPipeline(tmp), image: NewImgLlmExtractPipelineStep(extractor), vid: NewVidLlmExtractPipelineStep(extractor)}
}

func NewAudioExtractingJobState(recognizer ocr.MusicRecognizer, cfg *conf.Config) job.State {
	return &audioExtractingState{recognizer: recognizer, cfg: cfg.Audd}
}

func NewRecognizingMusicJobState(tmp commonservice.TmpDataService, recognizer ocr.MusicRecognizer) job.State {
	return &recognizingMusicState{p: newJobPipeline(tmp), recognizer: recognizer, step: NewVidRecognizeMusicPipelineStep(recognizer)}
}

func NewTaggingJobState(tmp commonservice.TmpDataService, tags storage.TagStorage, tagger ocr.LlmTagger, cfg *conf.Config) job.State {
	return &taggingState{p: newJobPipeline(tmp), tagger: tagger, step: NewImgTagPipelineStep(tags, tagger, cfg.Tagger)}
}

// NewVideoTaggingJobState fills TAGGING of video jobs: videos are not tagged yet.
func NewVideoTaggingJobState() job.State {
	return &skipState{spec: mediaSpec(entity.JobStatusTagging, videoOnly)}
}

// NewImageAudioExtractingJobState fills AUDIO_EXTRACTING of image jobs:
// images have no audio.
func NewImageAudioExtractingJobState() job.State {
	return &skipState{spec: mediaSpec(entity.JobStatusAudioExtracting, imageOnly)}
}

// NewImageRecognizingMusicJobState fills RECOGNIZING_MUSIC of image jobs.
func NewImageRecognizingMusicJobState() job.State {
	return &skipState{spec: mediaSpec(entity.JobStatusRecognizingMusic, imageOnly)}
}

func NewSavingJobState(
	tmp commonservice.TmpDataService,
	save PipelineSaveService,
	metadata storage.MetadataStorageService,
	media storage.MediaStorageService,
	ledger storage.JobObjectStorage,
) job.State {
	return &savingState{p: newJobPipeline(tmp), save: save, metadata: metadata, media: media, ledger: ledger, log: slog.With("state", "saving")}
}
