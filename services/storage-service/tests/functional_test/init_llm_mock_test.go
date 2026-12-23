package functional_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
)

const mockEmbeddingDimensions = 1408

type MockLlmExtractor struct {
	mu                      sync.Mutex
	result                  *ocr.MediaExtractResult
	callCount               atomic.Int32
	checkDuplicateResult    atomic.Bool
	checkDuplicateCallCount atomic.Int32
	// failures makes the next ProcessImage calls fail.
	failures atomic.Int32
}

// FailNext makes the next n ProcessImage calls fail.
func (m *MockLlmExtractor) FailNext(n int32) { m.failures.Store(n) }

func (m *MockLlmExtractor) ProcessAudio(_ context.Context, _ temp.Data) (*ocr.MediaExtractResult, error) {
	m.callCount.Add(1)
	return m.get(), nil
}

func (m *MockLlmExtractor) SetResult(r *ocr.MediaExtractResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.result = r
}

func (m *MockLlmExtractor) CallCount() int32 { return m.callCount.Load() }

func (m *MockLlmExtractor) SetCheckDuplicateResult(v bool) { m.checkDuplicateResult.Store(v) }
func (m *MockLlmExtractor) CheckDuplicateCallCount() int32 {
	return m.checkDuplicateCallCount.Load()
}

func (m *MockLlmExtractor) Reset() {
	m.callCount.Store(0)
	m.checkDuplicateCallCount.Store(0)
	m.checkDuplicateResult.Store(false)
	m.failures.Store(0)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.result = nil
}

func (m *MockLlmExtractor) get() *ocr.MediaExtractResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.result != nil {
		return m.result
	}
	return &ocr.MediaExtractResult{Caption: "mock caption"}
}

func (m *MockLlmExtractor) ProcessImage(_ context.Context, _ temp.Data) (*ocr.MediaExtractResult, error) {
	m.callCount.Add(1)
	if m.failures.Add(-1) >= 0 {
		return nil, errors.New("mock extractor failure")
	}
	return m.get(), nil
}

func (m *MockLlmExtractor) ProcessVideo(_ context.Context, _ temp.Data) (*ocr.MediaExtractResult, error) {
	m.callCount.Add(1)
	return m.get(), nil
}

func (m *MockLlmExtractor) CombineResults(_ context.Context, _ []ocr.MediaExtractResult) (*ocr.MediaExtractResult, error) {
	return m.get(), nil
}

func (m *MockLlmExtractor) CheckDuplicate(_ context.Context, _ temp.Data, _ temp.Data) (bool, error) {
	m.checkDuplicateCallCount.Add(1)
	return m.checkDuplicateResult.Load(), nil
}

type MockEmbeddingExtractor struct {
	mu        sync.Mutex
	static    []float32    // nil = unique mode
	counter   atomic.Int32 // incremented per generateEmbedding call
	callCount atomic.Int32

	videoEmbeddingsPerCall int                      // embeddings returned per GetVideoEmbedding call (default 1)
	videoEmbeddingQueue    [][]entity.EmbeddingItem // when non-empty, dequeued one batch per call

	// frames plays an embedder without video input (OpenRouter): videos are
	// embedded as frames and GetVideoEmbedding fails.
	frames     atomic.Bool
	imageCalls atomic.Int32
}

// EmbedVideoAsFrames switches to an embedder without video input.
func (m *MockEmbeddingExtractor) EmbedVideoAsFrames(on bool) { m.frames.Store(on) }

func (m *MockEmbeddingExtractor) EmbedsVideoAsFrames() bool { return m.frames.Load() }

// ImageCallCount counts the GetImageEmbedding calls.
func (m *MockEmbeddingExtractor) ImageCallCount() int32 { return m.imageCalls.Load() }

// UseUniqueEmbedding switches to unique-per-call mode (default after Reset).
func (m *MockEmbeddingExtractor) UseUniqueEmbedding() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.static = nil
}

// UseStaticEmbedding makes every call return the same vector.
func (m *MockEmbeddingExtractor) UseStaticEmbedding(v []float32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.static = v
}

func (m *MockEmbeddingExtractor) CallCount() int32 { return m.callCount.Load() }

// SetVideoEmbeddingsPerCall configures how many embeddings GetVideoEmbedding returns per call
// when no queue entry is available. Default is 1.
func (m *MockEmbeddingExtractor) SetVideoEmbeddingsPerCall(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.videoEmbeddingsPerCall = n
}

// QueueVideoEmbeddings enqueues a batch to be returned by the next GetVideoEmbedding call.
// Queued batches take priority over SetVideoEmbeddingsPerCall / UseStaticEmbedding.
func (m *MockEmbeddingExtractor) QueueVideoEmbeddings(items []entity.EmbeddingItem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.videoEmbeddingQueue = append(m.videoEmbeddingQueue, items)
}

// Reset clears state and returns to unique-per-call mode.
func (m *MockEmbeddingExtractor) Reset() {
	m.counter.Store(0)
	m.callCount.Store(0)
	m.imageCalls.Store(0)
	m.frames.Store(false)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.static = nil
	m.videoEmbeddingsPerCall = 0
	m.videoEmbeddingQueue = nil
}

// generateEmbedding returns a one-hot vector at a position derived from an
// internal counter, ensuring each call produces a distinct embedding.
func (m *MockEmbeddingExtractor) generateEmbedding() []float32 {
	pos := int(m.counter.Add(1)-1) % mockEmbeddingDimensions
	v := make([]float32, mockEmbeddingDimensions)
	v[pos] = 1.0
	return v
}

func (m *MockEmbeddingExtractor) get() []float32 {
	m.mu.Lock()
	s := m.static
	m.mu.Unlock()
	if s != nil {
		return s
	}
	return m.generateEmbedding()
}

func (m *MockEmbeddingExtractor) GetImageEmbedding(_ context.Context, _ temp.Data) (*entity.EmbeddingItem, error) {
	m.callCount.Add(1)
	m.imageCalls.Add(1)
	return &entity.EmbeddingItem{
		Data:  m.get(),
		Model: "mock-model",
		Type:  entity.EmbeddingTypeImage,
	}, nil
}

func (m *MockEmbeddingExtractor) GetTextEmbedding(_ context.Context, _ string) (*entity.EmbeddingItem, error) {
	m.callCount.Add(1)
	return &entity.EmbeddingItem{
		Data:  m.get(),
		Model: "mock-model",
		Type:  entity.EmbeddingTypeText,
	}, nil
}

func (m *MockEmbeddingExtractor) GetVideoEmbedding(_ context.Context, _ temp.Data) ([]entity.EmbeddingItem, error) {
	m.callCount.Add(1)
	if m.frames.Load() {
		return nil, errors.New("mock embedder: video input is not supported")
	}

	m.mu.Lock()
	if len(m.videoEmbeddingQueue) > 0 {
		batch := m.videoEmbeddingQueue[0]
		m.videoEmbeddingQueue = m.videoEmbeddingQueue[1:]
		m.mu.Unlock()
		return batch, nil
	}
	n := m.videoEmbeddingsPerCall
	m.mu.Unlock()

	if n <= 0 {
		n = 1
	}
	items := make([]entity.EmbeddingItem, n)
	for i := range n {
		items[i] = entity.EmbeddingItem{
			Data:  m.get(),
			Model: "mock-model",
			Type:  entity.EmbeddingTypeVideo,
		}
	}
	return items, nil
}

// MockMusicRecognizer plays AudD: it recognizes every fragment as song,
// or none when song is nil.
type MockMusicRecognizer struct {
	mu        sync.Mutex
	song      *ocr.MusicRecognition
	disabled  atomic.Bool
	callCount atomic.Int32
}

func (m *MockMusicRecognizer) Enabled() bool { return !m.disabled.Load() }

func (m *MockMusicRecognizer) Recognize(_ context.Context, _ temp.S3BackedData) (*ocr.MusicRecognition, error) {
	m.callCount.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.song == nil {
		return nil, nil
	}
	song := *m.song
	return &song, nil
}

func (m *MockMusicRecognizer) SetSong(song *ocr.MusicRecognition) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.song = song
}

func (m *MockMusicRecognizer) SetEnabled(on bool) { m.disabled.Store(!on) }

func (m *MockMusicRecognizer) CallCount() int32 { return m.callCount.Load() }

func (m *MockMusicRecognizer) Reset() {
	m.callCount.Store(0)
	m.disabled.Store(false)
	m.SetSong(nil)
}

// MockLlmTagger answers each candidate with the probability set for its
// name; candidates without one are not answered.
type MockLlmTagger struct {
	mu        sync.Mutex
	scores    map[string]float64
	err       error
	callCount atomic.Int32
	// lastCandidates are the candidates of the last call.
	lastCandidates []ocr.TagCandidate
	lastHint       string
	disabled       atomic.Bool
}

func (m *MockLlmTagger) Enabled() bool { return !m.disabled.Load() }

func (m *MockLlmTagger) SetEnabled(on bool) { m.disabled.Store(!on) }

// SetScores sets the probabilities by tag name.
func (m *MockLlmTagger) SetScores(scores map[string]float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scores = scores
}

// SetError makes every call fail with err.
func (m *MockLlmTagger) SetError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *MockLlmTagger) CallCount() int32 { return m.callCount.Load() }

func (m *MockLlmTagger) LastCall() ([]ocr.TagCandidate, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastCandidates, m.lastHint
}

func (m *MockLlmTagger) Reset() {
	m.callCount.Store(0)
	m.disabled.Store(false)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scores, m.err, m.lastCandidates, m.lastHint = nil, nil, nil, ""
}

func (m *MockLlmTagger) TagImage(_ context.Context, _ temp.Data, _ string, candidates []ocr.TagCandidate, hint string) ([]ocr.TagScore, error) {
	m.callCount.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastCandidates, m.lastHint = candidates, hint
	if m.err != nil {
		return nil, m.err
	}
	var scores []ocr.TagScore
	for _, c := range candidates {
		if p, ok := m.scores[c.Name]; ok {
			scores = append(scores, ocr.TagScore{Name: c.Name, Probability: p})
		}
	}
	return scores, nil
}
