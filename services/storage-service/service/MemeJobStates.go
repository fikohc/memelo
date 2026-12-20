package service

import (
	"context"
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

// encodesOriginal: an update_media job encodes only a replaced original.
func encodesOriginal(j *entity.Job) bool {
	return !isUpdate(j) || updatedField(j) == entity.MediaFieldOriginal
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
	if doc.Edited && !recomputeOptions(j).IncludeManualEdited {
		s.log.InfoContext(ctx, "recompute: skipping manually edited meme", "imageId", doc.ImageId)
		j.Result.Skipped = true
		return job.Goto(entity.JobStatusDone), nil
	}
	d.ImageId, d.S3Id = doc.ImageId, doc.S3Id
	// Seeded, so a recompute without embeddings still checks duplicates.
	d.Embedding = doc.EmbeddingList

	if d.InputPath == "" {
		// ffmpeg-service reads the temp bucket only: copy the stored original
		// there; the copy is owned by the job.
		raw, err := s.media.Read(ctx, doc.S3Id, storageMediaType(doc.Type, SavedOriginal))
		if err != nil {
			return job.Outcome{}, fmt.Errorf("read stored original: %w", err)
		}
		defer helper.QuietClose(raw, s.log)
		reader, err := raw.Reader()
		if err != nil {
			return job.Outcome{}, fmt.Errorf("read stored original: %w", err)
		}
		defer helper.QuietClose(reader, s.log)
		copied, err := s.tmp.ByReaderUpload(ctx, mimeOf(doc.Type), reader)
		if err != nil {
			return job.Outcome{}, fmt.Errorf("copy stored original: %w", err)
		}
		if d.InputPath, err = copied.GetS3Path(ctx); err != nil {
			return job.Outcome{}, err
		}
	}
	return job.Next(), nil
}

// --- HASHING: EP00 hash, EP10 duplicate by hash ----------------------------

type hashingState struct {
	p         *jobPipeline
	hash      ExtractPipelineStep
	dupByHash ExtractPipelineStep
}

func (s *hashingState) Spec() job.StateSpec      { return mediaSpec(entity.JobStatusHashing, bothMedia) }
func (s *hashingState) Applies(*entity.Job) bool { return true }
func (s *hashingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j := jc.Job
	if _, err := s.p.runStep(ctx, jc, s.hash); err != nil {
		return job.Outcome{}, err
	}
	if !isCreate(j) && !recomputeOptions(j).CheckDuplicates {
		return job.Next(), nil
	}
	pc, err := s.p.runStep(ctx, jc, s.dupByHash)
	if err != nil {
		return job.Outcome{}, err
	}
	return duplicateOutcome(j, pc), nil
}

// duplicateOutcome ends a create_meme job whose media is a duplicate; a
// recompute item goes on and deletes the duplicate when saving.
func duplicateOutcome(j *entity.Job, pc *MetadataPipelineContext) job.Outcome {
	if pc.Duplicate == nil || !isCreate(j) {
		return job.Next()
	}
	dupId := pc.Duplicate.ImageId
	j.Result.MemeId = &dupId
	return job.Goto(entity.JobStatusDuplicate)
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

// needsThumbnail: a recompute that doesn't update the stored items needs none.
func needsThumbnail(j *entity.Job) bool {
	return isCreate(j) || recomputeOptions(j).UpdateStorageItems
}

// needsSlices: embeddings and the LLM extraction of videos run per slice.
func needsSlices(j *entity.Job) bool {
	o := recomputeOptions(j)
	return isCreate(j) || o.ComputeEmbedding || o.ComputeExtractor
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

func needsEmbedding(j *entity.Job) bool {
	return isCreate(j) || recomputeOptions(j).ComputeEmbedding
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
}

func (s *deduplicatingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusDeduplicating, bothMedia)
}
func (s *deduplicatingState) Applies(j *entity.Job) bool {
	return (isCreate(j) || recomputeOptions(j).CheckDuplicates) && j.Data.DuplicateId == nil
}
func (s *deduplicatingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	pc, err := s.p.runStep(ctx, jc, byMedia(jc.Job, s.image, s.vid))
	if err != nil {
		return job.Outcome{}, err
	}
	return duplicateOutcome(jc.Job, pc), nil
}

// --- EXTRACTING: EP52 --------------------------------------------------------

type extractingState struct {
	p          *jobPipeline
	image, vid ExtractPipelineStep
}

func (s *extractingState) Spec() job.StateSpec {
	return mediaSpec(entity.JobStatusExtracting, bothMedia)
}
func (s *extractingState) Applies(j *entity.Job) bool {
	return isCreate(j) || recomputeOptions(j).ComputeExtractor
}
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
	return s.tagger.Enabled() && (isCreate(j) || recomputeOptions(j).ComputeTags)
}
func (s *taggingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	_, err := s.p.runStep(ctx, jc, s.step)
	return job.Next(), err
}

// --- AUDIO_EXTRACTING: audio of slices with music, by ffmpeg -----------------

const kindAudioPrefix = "audio-"

// needsMusicRecognition: the extraction ran and heard music in a slice.
func needsMusicRecognition(recognizer ocr.MusicRecognizer, j *entity.Job) bool {
	if !recognizer.Enabled() || (!isCreate(j) && !recomputeOptions(j).ComputeExtractor) {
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
	return s.saveRecomputed(ctx, j, l.pc)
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

func (s *savingState) saveRecomputed(ctx context.Context, j *entity.Job, pc *MetadataPipelineContext) (job.Outcome, error) {
	d := &j.Data
	accounts := []uuid.UUID{j.AccountId}
	opts := recomputeOptions(j)

	if d.DuplicateId != nil {
		if err := s.deleteDuplicate(ctx, accounts, *d.DuplicateId); err != nil {
			return job.Outcome{}, err
		}
	}

	doc, err := s.metadata.GetById(ctx, accounts, d.ImageId)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("get meme %s: %w", d.ImageId, err)
	}
	if doc == nil {
		return job.Outcome{}, job.Permanentf("meme %s was deleted during recompute", d.ImageId)
	}
	doc.Edited = false
	err = s.save.Save(ctx, doc, pc, PipelineSaveConfig{
		SaveHash:      true,
		SaveExtractor: opts.ComputeExtractor,
		SaveArtifacts: opts.UpdateStorageItems,
		SaveEmbedding: opts.ComputeEmbedding,
		SaveTags:      opts.ComputeTags,
	})
	if err != nil {
		return job.Outcome{}, fmt.Errorf("pipeline save failed: %w", err)
	}
	memeId := d.ImageId
	j.Result.MemeId = &memeId
	return job.Goto(entity.JobStatusDone), nil
}

// deleteDuplicate removes the meme the recomputed one duplicates, with its
// objects. A duplicate deleted before (e.g. by a retry) is skipped.
func (s *savingState) deleteDuplicate(ctx context.Context, accounts []uuid.UUID, dupId uuid.UUID) error {
	dup, err := s.metadata.GetById(ctx, accounts, dupId)
	if err != nil {
		return fmt.Errorf("get duplicate %s: %w", dupId, err)
	}
	if dup == nil {
		return nil
	}
	s.log.InfoContext(ctx, "recompute: deleting duplicate meme", "duplicateImageId", dupId)
	for _, t := range []SavedArtifactType{SavedOriginal, SavedThumb} {
		if err := s.media.Delete(ctx, dup.S3Id, storageMediaType(dup.Type, t)); err != nil {
			return fmt.Errorf("delete duplicate %s objects: %w", dupId, err)
		}
	}
	if err := s.metadata.DeleteById(ctx, accounts, dupId); err != nil {
		return fmt.Errorf("delete duplicate %s: %w", dupId, err)
	}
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
	return &hashingState{p: newJobPipeline(tmp), hash: NewCalcHashPipelineStep(), dupByHash: NewImageCheckDuplicateByHashPipelineStep(metadata)}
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
	}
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
	return &taggingState{p: newJobPipeline(tmp), tagger: tagger, step: NewImgTagPipelineStep(tags, tagger, cfg.Tagging)}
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
