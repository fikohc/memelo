package functional_test

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/storage-service/app"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
	"go.uber.org/fx"
)

func startTestServer(cfg *conf.Config, extractor ocr.LlmMediaExtractor, embedder ocr.LlmEmbeddingExtractor) (addr string, stop func(), err error) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		return "", nil, fmt.Errorf("listen: %w", err)
	}
	addr = fmt.Sprintf("http://localhost:%d", ln.Addr().(*net.TCPAddr).Port)

	fxapp := fx.New(
		fx.Supply(cfg),
		app.Module(),
		// Replace the real Gemini implementations and listener with test doubles.
		fx.Decorate(func() net.Listener { return ln }),
		fx.Decorate(func() ocr.LlmMediaExtractor { return extractor }),
		fx.Decorate(func() ocr.MusicRecognizer { return testMusic }),
		fx.Decorate(func() ocr.LlmTagger { return testTagger }),
		fx.Decorate(
			fx.Annotate(
				func() ocr.LlmEmbeddingExtractor { return embedder },
				fx.ResultTags(`name:"raw_embedder"`),
			),
		),
		// The job transport without Kafka: ffmpeg requests run locally and
		// answer the engine, results are recorded.
		fx.Provide(func(tmp commonservice.TmpDataService) job.RequestSender {
			testFfmpeg.tmp = tmp
			return testFfmpeg
		}),
		fx.Provide(func() job.ResultPublisher { return testReplies }),
		fx.Populate(&testJobs, &testObjects, &testEngine, &testMetadata, &testTextEmb),
	)

	if err := fxapp.Start(context.Background()); err != nil {
		return "", nil, fmt.Errorf("start app: %w", err)
	}

	stop = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = fxapp.Stop(ctx)
	}
	return addr, stop, nil
}

// recordingPublisher plays the result topic: it records the published results
// of jobs by id.
type recordingPublisher struct {
	mu        sync.Mutex
	published map[uuid.UUID][]entity.Job
}

func (p *recordingPublisher) Publish(_ context.Context, j *entity.Job) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.published == nil {
		p.published = map[uuid.UUID][]entity.Job{}
	}
	p.published[j.Id] = append(p.published[j.Id], *j)
	return nil
}

// Results returns the results published for job id, oldest first.
func (p *recordingPublisher) Results(id uuid.UUID) []entity.Job {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]entity.Job(nil), p.published[id]...)
}

func (p *recordingPublisher) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = nil
}
