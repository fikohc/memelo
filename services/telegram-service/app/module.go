package app

import (
	"log/slog"
	"time"

	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/kafka"
	"github.com/fikohc/memelo/telegram-service/service"
	"github.com/fikohc/memelo/telegram-service/service/job"
	tgstorage "github.com/fikohc/memelo/telegram-service/storage"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/fx"
)

func jobState(constructor any) any {
	return fx.Annotate(constructor, fx.ResultTags(`group:"telegram_job_states"`))
}

func jobConfig(cfg *conf.Config) job.Config {
	c := cfg.Job
	return job.Config{
		Lease:       time.Duration(c.LeaseSeconds) * time.Second,
		MaxAttempts: c.MaxAttempts,
		Backoff:     time.Duration(c.BackoffMs) * time.Millisecond,
		Deadline:    time.Duration(c.DeadlineSeconds) * time.Second,
		UnsentAfter: time.Duration(c.UnsentSeconds) * time.Second,
		ResendAfter: time.Duration(c.ResendSeconds) * time.Second,
		Retention:   time.Duration(c.RetentionHours) * time.Hour,
		Workers:     c.Workers,
	}
}

func tickInterval(cfg *conf.Config) job.TickInterval {
	return job.TickInterval(time.Duration(cfg.Job.TickMs) * time.Millisecond)
}

func jobProgress(p *service.JobProgress) job.Progress { return p }

func progressMessageStore(st tgstorage.JobStorage) service.ProgressMessageStore { return st }

// JobModule is the meme job engine, its states and its scheduler. It needs a
// *gorm.DB, a job.RequestSender, a service.BotMessenger and the services the
// states use; Module provides them, tests provide fakes.
func JobModule() fx.Option {
	return fx.Options(
		fx.Provide(tgstorage.NewJobStorage),
		fx.Provide(tgstorage.NewJobObjectStorage),
		// Job states upload into the job's scope: see commonservice.WithJobScope.
		fx.Provide(tgstorage.NewTmpDataService),
		fx.Provide(job.NewRegistry),
		fx.Provide(jobConfig),
		fx.Provide(tickInterval),
		// Created before the engine, the sender stops after it and sends what
		// the jobs queued.
		fx.Provide(service.NewBotSender),
		fx.Provide(progressMessageStore),
		fx.Provide(service.NewJobProgress),
		fx.Provide(jobProgress),
		fx.Provide(job.NewEngine),

		fx.Provide(jobState(service.NewNewJobState)),
		fx.Provide(jobState(service.NewDownloadFileJobState)),
		fx.Provide(jobState(service.NewDownloadYoutubeJobState)),
		fx.Provide(jobState(service.NewStoringJobState)),
		fx.Provide(jobState(service.NewReplyingJobState)),

		fx.Invoke(job.StartScheduler),
	)
}

func botMessenger(bot *tgbotapi.BotAPI) service.BotMessenger { return bot }

// Module is the service without its Kafka transport.
func Module() fx.Option {
	return fx.Options(
		fx.Provide(service.NewTelegramBot),
		fx.Provide(botMessenger),
		fx.Provide(tgstorage.NewTmpDataServiceS3Adapter),
		fx.Provide(tgstorage.NewGormDb),
		fx.Provide(tgstorage.NewMtprotoSessionStorage),
		fx.Provide(tgstorage.NewMediaFileCacheStorage),
		fx.Provide(service.NewMtprotoClient),
		fx.Provide(service.NewTelegramFileDownloader),
		fx.Provide(service.NewServiceChatMediaUploader),
		fx.Provide(service.NewBackgroundServiceChatUploader),
		fx.Provide(service.NewMediaSizeProber),
		fx.Provide(service.NewInlineResultBuilder),
		fx.Provide(service.NewStorageConnector),
		fx.Provide(service.NewAuthConnector),
		fx.Provide(service.NewPermissionService),
		fx.Provide(service.NewMessageHandlerService),
		fx.Provide(service.NewQueryProcessorFactory),
		fx.Provide(service.NewInlineService),
		fx.Provide(service.NewTelegramBotService),
		fx.Invoke(func(cfg *conf.Config) error {
			return tgstorage.RunMigrations(cfg, slog.With("service", "Migrator"))
		}),
		JobModule(),
	)
}

// KafkaTransport sends job requests to storage-service and youtube-service
// and consumes their results. Registered after the scheduler, the consumer
// stops first.
func KafkaTransport() fx.Option {
	return fx.Options(
		fx.Provide(kafka.NewProducer),
		fx.Provide(kafka.NewRequestSender),
		fx.Invoke(kafka.StartConsumer),
	)
}
