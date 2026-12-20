package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
)

const VidRecognizeMusicKey = "VidRecognizeMusicPipelineStep"

// VidRecognizeMusicPipelineStep recognizes the songs of the video slices
// that have audio (the slices the LLM heard music in, see EP52). The audio
// track comes only from here, never from the LLM: a match sets the slice's
// audio track, and the video's is the songs found, empty when none is.
type VidRecognizeMusicPipelineStep struct {
	BasePipelineStep

	recognizer ocr.MusicRecognizer
	slogger    *slog.Logger
}

func (s *VidRecognizeMusicPipelineStep) Do(ctx context.Context, _ MetadataInputContext, pCtx *MetadataPipelineContext) error {
	type match struct {
		sliceNumber int
		name        string
	}

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		errs    []error
		matches []match
	)
	for _, slice := range pCtx.VideoSlices {
		if slice.Audio == nil {
			continue
		}
		wg.Go(func() {
			rec, err := s.recognizer.Recognize(ctx, slice.Audio)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("recognize music of slice %d: %w", slice.SliceNumber, err))
				return
			}
			if rec == nil || rec.Name() == "" {
				s.slogger.InfoContext(ctx, "no song recognized", "slice", slice.SliceNumber)
				return
			}
			s.slogger.InfoContext(ctx, "song recognized", "slice", slice.SliceNumber, "song", rec.Name())
			matches = append(matches, match{sliceNumber: slice.SliceNumber, name: rec.Name()})
		})
	}
	wg.Wait()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if len(matches) == 0 {
		return nil
	}

	slices.SortFunc(matches, func(a, b match) int { return a.sliceNumber - b.sliceNumber })
	var songs []string
	for _, m := range matches {
		for i := range pCtx.ResultPerVideoSlices {
			if pCtx.ResultPerVideoSlices[i].SliceNumber == m.sliceNumber {
				pCtx.ResultPerVideoSlices[i].Result.AudioTrack = m.name
			}
		}
		if !slices.Contains(songs, m.name) {
			songs = append(songs, m.name)
		}
	}
	if pCtx.Result == nil {
		pCtx.Result = &entity.Result{}
	}
	pCtx.Result.AudioTrack = strings.Join(songs, ", ")
	return nil
}

func NewVidRecognizeMusicPipelineStep(recognizer ocr.MusicRecognizer) ExtractPipelineStep {
	return &VidRecognizeMusicPipelineStep{
		BasePipelineStep: BasePipelineStep{
			typ: []entity.MetadataType{entity.VideoMetadataType},
			key: VidRecognizeMusicKey,
		},
		recognizer: recognizer,
		slogger:    slog.With("service", "VidRecognizeMusicPipelineStep"),
	}
}
