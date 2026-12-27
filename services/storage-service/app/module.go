package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/storage-service/api"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/kafka"
	"github.com/fikohc/memelo/storage-service/middleware"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/ocr/audd"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
	"github.com/fikohc/memelo/storage-service/ocr/gapi"
	openrouterpkg "github.com/fikohc/memelo/storage-service/ocr/openrouter"
	"github.com/fikohc/memelo/storage-service/service"
	"github.com/fikohc/memelo/storage-service/service/action"
	"github.com/fikohc/memelo/storage-service/service/actions/computetags"
	"github.com/fikohc/memelo/storage-service/service/job"
	storage2 "github.com/fikohc/memelo/storage-service/storage"
	"github.com/go-playground/validator/v10"
	"go.uber.org/fx"
)

// Module returns the fx options of the storage service without its job
// transport.
//
// Callers must additionally provide:
//   - net.Listener (the pre-bound TCP listener)
//   - the job transport: KafkaTransport, or a job.RequestSender and a
//     job.ResultPublisher (tests)
//
// LLM providers (ocr.LlmMediaExtractor, the raw_embedder ocr.LlmEmbeddingExtractor
// and ocr.LlmTagger) default to the real implementations and can be replaced
// in tests via fx.Decorate.
func Module() fx.Option {
	return fx.Options(
		fx.Provide(func() *validator.Validate { return validator.New(validator.WithRequiredStructEnabled()) }),
		fx.Provide(func(c *conf.Config) *conf.FfmpegServiceConfig { return c.FfmpegService }),
		fx.Provide(func(c *conf.Config) *conf.CommonExtractingConfig { return c.Extracting }),

		fx.Provide(ocr.NewImageConverter),
		// LLM provider implementations — selected by extractor.provider / embedder.provider.
		// Override with fx.Decorate in tests.
		fx.Provide(func(cfg *conf.Config) (ocr.LlmMediaExtractor, error) {
			if cfg.Extractor.ProviderName() == conf.ProviderOpenRouter {
				return openrouterpkg.NewOpenRouterExtractor(cfg)
			}
			return gapi.NewGeminiExtractor(cfg)
		}),
		fx.Provide(
			fx.Annotate(
				func(cfg *conf.Config) (ocr.LlmEmbeddingExtractor, error) {
					if cfg.Embedder.ProviderName() == conf.ProviderOpenRouter {
						return openrouterpkg.NewOpenRouterEmbedder(cfg)
					}
					return gapi.NewImageEmbeddingExtractorGenai(cfg)
				},
				fx.ResultTags(`name:"raw_embedder"`),
			),
		),
		// Search query embeddings are cached in memory, then in Postgres
		// (text_embedding); media embeddings go to raw_embedder directly.
		fx.Provide(storage2.NewTextEmbeddingStorage),
		fx.Provide(func(s *storage2.TextEmbeddingStorageImpl) ocr.TextEmbeddingCache { return s }),
		fx.Provide(
			fx.Annotate(
				ocr.NewCachedEmbeddingExtractor,
				fx.ParamTags(`name:"raw_embedder"`),
			),
		),
		fx.Provide(func(c *ocr.CachedEmbeddingExtractor) ocr.LlmEmbeddingExtractor { return c }),
		schedulerStep(service.NewFlushTextEmbeddingUsageStep),
		schedulerStep(service.NewEvictTextEmbeddingsStep),

		fx.Provide(newTagger),

		fx.Provide(audd.NewAuddRecognizer),

		fx.Provide(storage2.NewMetadataStorageService),
		fx.Provide(func(s *storage2.PostgresMetadataStorageServiceImpl) storage2.MetadataStorageService { return s }),

		fx.Provide(storage2.NewMediaStorageServiceS3Adapter),
		fx.Provide(storage2.NewMediaStorageService),
		fx.Provide(storage2.NewTmpDataServiceS3Adapter),
		// Temp data created inside a job scope is owned by the job (ledger);
		// every TmpDataService user gets that behavior.
		fx.Provide(storage2.NewScopedTmpDataService),
		fx.Provide(service.NewExportService),
		fx.Provide(service.NewMediaEncoderService),
		fx.Provide(service.NewPipelineSaveService),
		fx.Provide(service.NewMemeCrudService),

		fx.Provide(service.NewRecomputeService),
		fx.Provide(api.NewRecomputeGrpcApi),

		fx.Provide(storage2.NewTagStorage),
		fx.Provide(service.NewTagService),
		fx.Provide(api.NewTagGrpcApi),

		// Actions: bulk jobs started over HTTP. One line per action; delete
		// its line and package to remove it.
		action.Module(),
		fx.Provide(api.NewActionHttpApi),
		computetags.Module(),

		// Jobs: Postgres tables, the state machine and its Kafka transport.
		fx.Provide(storage2.NewGormDb),
		fx.Provide(storage2.NewJobStorage),
		fx.Provide(storage2.NewJobObjectStorage),
		fx.Provide(storage2.NewTempJobObjectLedger),
		fx.Provide(storage2.NewObjectDeleter),
		jobState(service.NewNewMediaJobState),
		jobState(service.NewHashingJobState),
		jobState(service.NewImageEncodingJobState),
		jobState(service.NewVideoEncodingJobState),
		jobState(service.NewImageProcessingJobState),
		jobState(service.NewVideoProcessingJobState),
		jobState(service.NewFramingJobState),
		jobState(service.NewImageFramingJobState),
		jobState(service.NewEmbeddingJobState),
		jobState(service.NewDeduplicatingJobState),
		jobState(service.NewImageComparingJobState),
		jobState(service.NewVideoComparingJobState),
		jobState(service.NewExtractingJobState),
		jobState(service.NewTaggingJobState),
		jobState(service.NewVideoTaggingJobState),
		jobState(service.NewAudioExtractingJobState),
		jobState(service.NewImageAudioExtractingJobState),
		jobState(service.NewRecognizingMusicJobState),
		jobState(service.NewImageRecognizingMusicJobState),
		jobState(service.NewSavingJobState),
		jobState(service.NewUpdateNewJobState),
		jobState(service.NewUpdateFramingJobState),
		jobState(service.NewUpdateThumbnailJobState),
		jobState(service.NewUpdateSavingJobState),
		fx.Provide(fx.Annotate(job.NewRegistry, fx.ParamTags(`group:"job_states"`))),
		fx.Provide(fx.Annotate(job.NewEngine, fx.ParamTags(``, ``, ``, ``, ``, ``, ``, `group:"scheduler_steps"`))),

		fx.Provide(fx.Annotate(service.NewIdSearcher, fx.ResultTags(`group:"searchers"`))),
		fx.Provide(fx.Annotate(service.NewHybridSearcher, fx.ResultTags(`group:"searchers"`))),
		fx.Provide(fx.Annotate(service.NewAllSearcher, fx.ResultTags(`group:"searchers"`))),
		fx.Provide(fx.Annotate(service.NewSearchServiceImpl, fx.ParamTags(`group:"searchers"`, ``))),

		fx.Provide(api.NewSearchServiceApi),
		fx.Provide(api.NewExportServiceApi),

		fx.Provide(func(c *conf.Config) (net.Listener, error) {
			return net.Listen("tcp", c.Server.ListenAddress)
		}),

		// The migrations first: the metadata storage then checks the schema
		// they made against the config.
		fx.Invoke(storage2.RunPostgresMigrations),
		fx.Invoke(func(s *storage2.PostgresMetadataStorageServiceImpl) error { return s.Migrate(context.Background()) }),
		fx.Invoke(startup),
		fx.Invoke(job.StartJobScheduler),
	)
}

// KafkaTransport connects the job engine to Kafka: requests and results of
// jobs, and the requests to ffmpeg-service and their responses. Placed after
// Module, the consumer starts after the job scheduler and stops before it,
// so no job is submitted after the engine released its leases.
func KafkaTransport() fx.Option {
	return fx.Options(
		fx.Provide(kafka.NewProducer),
		fx.Provide(kafka.NewFfmpegRequestSender),
		fx.Provide(kafka.NewResultPublisher),
		fx.Invoke(kafka.StartConsumer),
	)
}

// jobState registers a state of the job state machine.
// schedulerStep adds a job.HousekeepingStep to the job scheduler's ticks.
func schedulerStep(constructor any) fx.Option {
	return fx.Provide(fx.Annotate(constructor, fx.ResultTags(`group:"scheduler_steps"`)))
}

func jobState(constructor any) fx.Option {
	return fx.Provide(fx.Annotate(constructor, fx.ResultTags(`group:"job_states"`)))
}

// startup wires the Connect-RPC handlers onto the pre-bound net.Listener and
// registers start/stop lifecycle hooks for the HTTP server.
func startup(
	lc fx.Lifecycle,
	ln net.Listener,
	searchApi v1connect.SearchServiceHandler,
	exportApi v1connect.ExportServiceHandler,
	recomputeApi v1connect.RecomputeServiceHandler,
	tagApi v1connect.TagServiceHandler,
	actionApi *api.ActionHttpApi,
) {
	interceptors := connect.WithInterceptors(middleware.NewLoggingInterceptor(slog.With("service", "router")))

	mux := http.NewServeMux()
	mux.Handle(v1connect.NewSearchServiceHandler(searchApi, interceptors))
	mux.Handle(v1connect.NewExportServiceHandler(exportApi, interceptors))
	mux.Handle(v1connect.NewRecomputeServiceHandler(recomputeApi, interceptors))
	mux.Handle(v1connect.NewTagServiceHandler(tagApi, interceptors))
	actionApi.Register(mux)
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Connect clients speak HTTP/2 without TLS (h2c) inside the cluster.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:      mux,
		Protocols:    protocols,
		WriteTimeout: time.Second * 300,
	}

	lc.Append(fx.Hook{
		OnStart: func(_ context.Context) error {
			go func() { _ = srv.Serve(ln) }()
			return nil
		},
		OnStop: func(ctx context.Context) error {
			return srv.Shutdown(ctx)
		},
	})
}

// newTagger is the tagger of tagger.provider and tagger.mode: a decision
// model or a chat model, via OpenRouter or the Gemini API. Without the API
// key of the provider tagging is off.
func newTagger(cfg *conf.Config) (ocr.LlmTagger, error) {
	tc, provider, mode := cfg.Tagger, cfg.TaggingProvider(), cfg.TaggingMode()
	pc := cfg.TaggingProviderConfig()
	if pc.ApiKey == "" {
		slog.Info("tagging is off: no tagger api key", "provider", provider)
		return ocr.DisabledTagger{}, nil
	}
	prompts := tc.PromptsOrEmpty()
	if err := prompts.RequirePrompts(mode); err != nil {
		return nil, err
	}
	httpClient := &http.Client{Timeout: tc.TimeoutOrDefault()}

	templates := decision.Templates{Question: prompts.QuestionTemplate, TrueDesc: prompts.TrueDescription, FalseDesc: prompts.FalseDescription}
	base := decision.NewBase(templates, tc.MaxQuestionsOrDefault())
	slog.Info("tagging is on", "provider", provider, "mode", mode)

	switch {
	case mode == conf.TaggingModeChat:
		model := cfg.TaggingChatModel()
		if model == "" {
			return nil, fmt.Errorf("tagger.mode chat needs tagger.%s-config.model or extractor.%s-config.model-image", provider, provider)
		}
		if provider == conf.ProviderOpenRouter {
			return openrouterpkg.NewOpenRouterChatTagger(base, httpClient, pc.ApiEndpoint, pc.ApiKey, model, prompts.Chat, prompts.ChatToolDescription), nil
		}
		return gapi.NewGapiChatTagger(base, httpClient, pc.ApiEndpoint, pc.ApiKey, model, prompts.Chat, prompts.ChatToolDescription)
	case provider == conf.ProviderOpenRouter:
		return openrouterpkg.NewOpenRouterDecisionTagger(base, httpClient, pc.ApiEndpoint, pc.ApiKey, pc.Model, pc.Providers), nil
	default:
		return gapi.NewGapiDecisionTagger(base, httpClient, pc.ApiEndpoint, pc.ApiKey, pc.Model, pc.Resolution), nil
	}
}
