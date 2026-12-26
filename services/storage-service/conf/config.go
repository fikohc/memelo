package conf

import (
	"fmt"
	"time"

	elasticsearch8 "github.com/elastic/go-elasticsearch/v8"
	commonconfig "github.com/fikohc/memelo/common/config"
	"github.com/spf13/viper"

	commonkafka "github.com/fikohc/memelo/common/kafka"
)

type CommonExtractingConfig struct {
	EmbeddingDimensions   int `mapstructure:"embedding-dimensions"`
	VideoSliceIntervalSec int `mapstructure:"video-slice-interval-sec"`
}

type SearchConfig struct {
	SemanticDuplicateThreshold        float64
	PercentageDuplicatePartsThreshold float64
	SemanticTextSearchThreshold       float64
	Fuzziness                         string
	// TagBoost weighs a query word matching a tag of a meme against a match
	// of its text; 0 means 2.
	TagBoost float32
}

// TagBoostOrDefault is TagBoost or its default.
func (c *SearchConfig) TagBoostOrDefault() float32 {
	if c == nil || c.TagBoost <= 0 {
		return 2
	}
	return c.TagBoost
}

// Metadata backends: where the meme metadata is stored and searched.
const (
	MetadataBackendElastic  = "elastic"
	MetadataBackendPostgres = "postgres"
)

type MetadataDbConfig struct {
	// Backend is elastic (the default) or postgres (ParadeDB, in the
	// postgres.Dsn database). Kept only while the metadata moves to Postgres.
	Backend                string
	Elastic                *elasticsearch8.Config
	Index                  string
	EmbeddingMatchTreshold float64
}

// BackendOrDefault is Backend or elastic.
func (c *MetadataDbConfig) BackendOrDefault() string {
	if c == nil || c.Backend == "" {
		return MetadataBackendElastic
	}
	return c.Backend
}

type ImageConverterConfig struct {
	OriginalMaxSize int
	ThumbSize       int
}

type MediaEmbedderConfig struct {
	ApiEndpoint string
	ApiLocation string
	ProjectName string
	Model       string
}

type ImageOcrConfig struct {
	ApiEndpoint string
}

type AudioSttConfig struct {
	ApiEndpoint   string
	ApiLocation   string
	ProjectName   string
	Recognizer    string
	Model         string
	LanguageCodes []string
}

// FfmpegServiceConfig configures the requests to ffmpeg-service, sent over
// Kafka.
type FfmpegServiceConfig struct {
	// RetentionSeconds is how long ffmpeg-service keeps the outputs of a
	// job's requests; it must exceed job.DeadlineSeconds.
	RetentionSeconds int
}

// AuddConfig configures music recognition by AudD (https://docs.audd.io).
// Without an ApiToken music recognition is off.
type AuddConfig struct {
	ApiToken string `mapstructure:"api-token"`
	// Return is the comma-separated metadata sources AudD adds to a match,
	// e.g. "spotify,apple_music"; empty adds none.
	Return string `mapstructure:"return"`
	// MaxSlices caps the video slices with music sent to AudD, picked evenly
	// spaced; 0 means 2.
	MaxSlices int `mapstructure:"max-slices"`
}

// SlicesLimit is MaxSlices or its default.
func (c *AuddConfig) SlicesLimit() int {
	if c == nil || c.MaxSlices <= 0 {
		return 2
	}
	return c.MaxSlices
}

// LLM providers of extractor.provider, embedder.provider and tagger.provider.
const (
	ProviderOpenRouter = "openrouter"
	ProviderGemini     = "gemini"
)

func validProvider(key, p string) error {
	switch p {
	case "", ProviderOpenRouter, ProviderGemini:
		return nil
	}
	return fmt.Errorf("%s %q is not openrouter or gemini", key, p)
}

// ExtractorConfig (extractor:) configures the chat LLM that extracts text,
// captions and music from media and compares images for duplicates.
type ExtractorConfig struct {
	// Provider is gemini (default) or openrouter.
	Provider   string                   `mapstructure:"provider"`
	OpenRouter *ExtractorProviderConfig `mapstructure:"openrouter-config"`
	Gemini     *ExtractorProviderConfig `mapstructure:"gemini-config"`
	Prompts    *ExtractorPrompts        `mapstructure:"prompts"`
}

// ExtractorProviderConfig is the connection and the models of one provider.
type ExtractorProviderConfig struct {
	ApiKey string `mapstructure:"apikey"`
	// ApiEndpoint overrides the provider's endpoint; empty is the default.
	ApiEndpoint string `mapstructure:"apiendpoint"`
	ModelImage  string `mapstructure:"model-image"`
	ModelVideo  string `mapstructure:"model-video"`
	ModelAudio  string `mapstructure:"model-audio"`
}

// ExtractorPrompts are the prompts and tool descriptions of the extractor,
// the same for every provider.
type ExtractorPrompts struct {
	ImageExtractPrompt          string `mapstructure:"image-extract-prompt"`
	VideoExtractPrompt          string `mapstructure:"video-extract-prompt"`
	AudioExtractPrompt          string `mapstructure:"audio-extract-prompt"`
	CombinePrompt               string `mapstructure:"combine-prompt"`
	DuplicatePrompt             string `mapstructure:"duplicate-prompt"`
	OutputToolDescription       string `mapstructure:"output-tool-description"`
	OutputToolTranscriptionDesc string `mapstructure:"output-tool-transcription-desc"`
	OutputToolOnScreenTextDesc  string `mapstructure:"output-tool-on-screen-text-desc"`
	OutputToolCaptionDesc       string `mapstructure:"output-tool-caption-desc"`
	OutputToolHasMusicDesc      string `mapstructure:"output-tool-has-music-desc"`
	DuplicateToolDescription    string `mapstructure:"duplicate-tool-description"`
}

// ProviderName is Provider, or gemini.
func (c *ExtractorConfig) ProviderName() string {
	if c != nil && c.Provider != "" {
		return c.Provider
	}
	return ProviderGemini
}

// ProviderConfig is the config of the selected provider, never nil.
func (c *ExtractorConfig) ProviderConfig() *ExtractorProviderConfig {
	var pc *ExtractorProviderConfig
	if c != nil {
		pc = c.Gemini
		if c.ProviderName() == ProviderOpenRouter {
			pc = c.OpenRouter
		}
	}
	if pc == nil {
		return &ExtractorProviderConfig{}
	}
	return pc
}

// PromptsOrEmpty is Prompts, never nil.
func (c *ExtractorConfig) PromptsOrEmpty() *ExtractorPrompts {
	if c == nil || c.Prompts == nil {
		return &ExtractorPrompts{}
	}
	return c.Prompts
}

func (c *ExtractorConfig) validate() error {
	if c == nil {
		return nil
	}
	return validProvider("extractor.provider", c.Provider)
}

// EmbedderConfig (embedder:) configures the model of the search vectors.
type EmbedderConfig struct {
	// Provider is gemini (default) or openrouter.
	Provider   string                  `mapstructure:"provider"`
	OpenRouter *EmbedderProviderConfig `mapstructure:"openrouter-config"`
	Gemini     *EmbedderProviderConfig `mapstructure:"gemini-config"`
}

// EmbedderProviderConfig is the connection and the model of one provider.
type EmbedderProviderConfig struct {
	ApiKey string `mapstructure:"apikey"`
	// ApiEndpoint overrides the provider's endpoint; empty is the default.
	ApiEndpoint string `mapstructure:"apiendpoint"`
	Model       string `mapstructure:"model"`
}

// ProviderName is Provider, or gemini.
func (c *EmbedderConfig) ProviderName() string {
	if c != nil && c.Provider != "" {
		return c.Provider
	}
	return ProviderGemini
}

// ProviderConfig is the config of the selected provider, never nil.
func (c *EmbedderConfig) ProviderConfig() *EmbedderProviderConfig {
	var pc *EmbedderProviderConfig
	if c != nil {
		pc = c.Gemini
		if c.ProviderName() == ProviderOpenRouter {
			pc = c.OpenRouter
		}
	}
	if pc == nil {
		return &EmbedderProviderConfig{}
	}
	return pc
}

func (c *EmbedderConfig) validate() error {
	if c == nil {
		return nil
	}
	return validProvider("embedder.provider", c.Provider)
}

// Tagging modes (TaggerConfig.Mode).
const (
	// TaggingModeDecision asks a decision model (Gemini Decision).
	TaggingModeDecision = "decision"
	// TaggingModeChat asks a chat model, like the extractor's, with one
	// forced tool call.
	TaggingModeChat = "chat"
)

// TaggerConfig (tagger:) configures image tagging via OpenRouter or the
// Gemini API, by a decision model or a chat model. Without the API key of
// the provider tagging is off.
type TaggerConfig struct {
	// Provider is openrouter or gemini; empty follows extractor.provider.
	Provider string `mapstructure:"provider"`
	// Mode is decision (default) or chat.
	Mode       string                `mapstructure:"mode"`
	OpenRouter *TaggerProviderConfig `mapstructure:"openrouter-config"`
	Gemini     *TaggerProviderConfig `mapstructure:"gemini-config"`
	Prompts    *TaggerPrompts        `mapstructure:"prompts"`
	// Threshold is the probability from which a tag is applied; 0 means 0.6.
	Threshold float64 `mapstructure:"threshold"`
	// MaxTags caps the tags of a meme; 0 means 10.
	MaxTags int `mapstructure:"max-tags"`
	// MaxQuestions caps the tags asked in one request; 0 means 500 (decision)
	// or 100 (chat).
	MaxQuestions int `mapstructure:"max-questions"`
	// TimeoutSeconds of one request; 0 means 30.
	TimeoutSeconds int `mapstructure:"timeout-seconds"`
}

// TaggerProviderConfig is the connection and the model of one provider.
type TaggerProviderConfig struct {
	// ApiKey; empty turns tagging off.
	ApiKey string `mapstructure:"apikey"`
	// ApiEndpoint overrides the provider's endpoint; empty is the default.
	ApiEndpoint string `mapstructure:"apiendpoint"`
	// Model; empty is the provider's Gemini Decision 2 in decision mode, the
	// extractor's image model of the provider in chat mode.
	Model string `mapstructure:"model"`
	// Providers routes OpenRouter decision requests to these providers, in
	// order (openrouter only).
	Providers []string `mapstructure:"providers"`
	// Resolution of the image sent to the Gemini decision API: low, medium,
	// high (gemini only).
	Resolution string `mapstructure:"resolution"`
}

// TaggerPrompts: the question asked per tag ({name} is the tag name,
// {description} its description) and, in chat mode, the instruction before
// the questions and the description of the answer tool. There are no
// built-in defaults: tagging does not start without them.
type TaggerPrompts struct {
	QuestionTemplate string `mapstructure:"question-template"`
	TrueDescription  string `mapstructure:"true-description"`
	FalseDescription string `mapstructure:"false-description"`
	// Chat is the instruction of chat mode, followed by the questions.
	Chat string `mapstructure:"chat-prompt"`
	// ChatToolDescription describes the assign_tags tool of chat mode.
	ChatToolDescription string `mapstructure:"chat-tool-description"`
}

const (
	DefaultTaggingThreshold    = 0.6
	DefaultTaggingMaxTags      = 10
	DefaultTaggingMaxQuestions = 500
	// DefaultTaggingChatMaxQuestions: a chat model writes every answer out.
	DefaultTaggingChatMaxQuestions = 100
	// MaxTaggingQuestions is the decision API's limit per request.
	MaxTaggingQuestions      = 1000
	defaultTaggingTimeoutSec = 30
)

// TaggingMode is the tagging mode: tagger.mode, or decision.
func (c *Config) TaggingMode() string {
	if c.Tagger != nil && c.Tagger.Mode != "" {
		return c.Tagger.Mode
	}
	return TaggingModeDecision
}

// TaggingProvider is the provider of tagging: tagger.provider, or the
// extractor's.
func (c *Config) TaggingProvider() string {
	if c.Tagger != nil && c.Tagger.Provider != "" {
		return c.Tagger.Provider
	}
	return c.Extractor.ProviderName()
}

// TaggingProviderConfig is the tagger's config of the tagging provider,
// never nil.
func (c *Config) TaggingProviderConfig() *TaggerProviderConfig {
	var pc *TaggerProviderConfig
	if c.Tagger != nil {
		pc = c.Tagger.Gemini
		if c.TaggingProvider() == ProviderOpenRouter {
			pc = c.Tagger.OpenRouter
		}
	}
	if pc == nil {
		return &TaggerProviderConfig{}
	}
	return pc
}

// TaggingChatModel is the model of chat mode: the tagger's model, or the
// extractor's image model of the same provider.
func (c *Config) TaggingChatModel() string {
	if m := c.TaggingProviderConfig().Model; m != "" {
		return m
	}
	if c.Extractor == nil {
		return ""
	}
	pc := c.Extractor.Gemini
	if c.TaggingProvider() == ProviderOpenRouter {
		pc = c.Extractor.OpenRouter
	}
	if pc == nil {
		return ""
	}
	return pc.ModelImage
}

func (c *TaggerConfig) ThresholdOrDefault() float64 {
	if c == nil || c.Threshold <= 0 {
		return DefaultTaggingThreshold
	}
	return c.Threshold
}

func (c *TaggerConfig) MaxTagsOrDefault() int {
	if c == nil || c.MaxTags <= 0 {
		return DefaultTaggingMaxTags
	}
	return c.MaxTags
}

func (c *TaggerConfig) MaxQuestionsOrDefault() int {
	if c == nil || c.MaxQuestions <= 0 {
		if c != nil && c.Mode == TaggingModeChat {
			return DefaultTaggingChatMaxQuestions
		}
		return DefaultTaggingMaxQuestions
	}
	return c.MaxQuestions
}

func (c *TaggerConfig) TimeoutOrDefault() time.Duration {
	if c == nil || c.TimeoutSeconds <= 0 {
		return defaultTaggingTimeoutSec * time.Second
	}
	return time.Duration(c.TimeoutSeconds) * time.Second
}

// PromptsOrEmpty is Prompts, never nil.
func (c *TaggerConfig) PromptsOrEmpty() *TaggerPrompts {
	if c == nil || c.Prompts == nil {
		return &TaggerPrompts{}
	}
	return c.Prompts
}

// RequirePrompts fails when a prompt that the mode needs is not configured.
func (p *TaggerPrompts) RequirePrompts(mode string) error {
	required := map[string]string{
		"question-template": p.QuestionTemplate,
		"true-description":  p.TrueDescription,
		"false-description": p.FalseDescription,
	}
	if mode == TaggingModeChat {
		required["chat-prompt"] = p.Chat
		required["chat-tool-description"] = p.ChatToolDescription
	}
	for _, key := range []string{"question-template", "true-description", "false-description", "chat-prompt", "chat-tool-description"} {
		if v, ok := required[key]; ok && v == "" {
			return fmt.Errorf("tagger.prompts.%s is required", key)
		}
	}
	return nil
}

func (c *TaggerConfig) validate() error {
	if c == nil {
		return nil
	}
	if err := validProvider("tagger.provider", c.Provider); err != nil {
		return err
	}
	switch c.Mode {
	case "", TaggingModeDecision, TaggingModeChat:
	default:
		return fmt.Errorf("tagger.mode %q is not decision or chat", c.Mode)
	}
	if c.Threshold < 0 || c.Threshold >= 1 {
		return fmt.Errorf("tagger.threshold %v must be in (0, 1)", c.Threshold)
	}
	if c.MaxQuestions < 0 || c.MaxQuestions > MaxTaggingQuestions {
		return fmt.Errorf("tagger.max-questions %d must be in [1, %d]", c.MaxQuestions, MaxTaggingQuestions)
	}
	return nil
}

type PostgresConfig struct {
	Dsn string
}

type JobConfig struct {
	// MaxConcurrentJobs caps how many jobs run their states at once in a pod.
	MaxConcurrentJobs int
	// LeaseSeconds is how long a job stays claimed by a pod without a heartbeat.
	LeaseSeconds int
	// MaxAttempts caps the failed runs of one status; a job past it fails.
	MaxAttempts int
	// RetryBackoffSeconds is the delay before a failed status is run again,
	// doubled on every attempt.
	RetryBackoffSeconds int
	// DeadlineSeconds bounds a media job from submit to finish; an overdue
	// job fails. Action jobs have no deadline.
	DeadlineSeconds int
	// RequestTimeoutSeconds is how long a request to another service may go
	// unanswered before it is sent again.
	RequestTimeoutSeconds int
	// MaxRequestSends caps the sends of one request; past it the request
	// counts as failed.
	MaxRequestSends int
	// MaxRequestAttempts caps the attempts of one request, each with a new
	// id, after failed responses; past it the job fails.
	MaxRequestAttempts int
	// SchedulerIntervalSeconds is the period of the job scheduler.
	SchedulerIntervalSeconds int
	// ClaimLimit caps the jobs a scheduler tick takes per kind of work.
	ClaimLimit int
	// TtlSeconds is how long finished jobs are kept.
	TtlSeconds int
	// ActionMaxInFlight caps the unfinished children of an action job; it
	// creates more only as they finish. 0 means the default.
	ActionMaxInFlight int
}

const defaultActionMaxInFlight = 10

// ActionWindow is ActionMaxInFlight or its default.
func (c *JobConfig) ActionWindow() int {
	if c == nil || c.ActionMaxInFlight <= 0 {
		return defaultActionMaxInFlight
	}
	return c.ActionMaxInFlight
}

// KafkaConfig is required: jobs are submitted and answered, and ffmpeg-service
// is called, only over Kafka.
type KafkaConfig struct {
	commonkafka.Config `mapstructure:",squash"`

	// GroupId is the consumer group of the request and response topics.
	GroupId string
	// RequestTopic and ResponseTopic carry job requests and results.
	RequestTopic  string
	ResponseTopic string
	// FfmpegRequestTopic and FfmpegResponseTopic are ffmpeg-service's topics.
	FfmpegRequestTopic  string
	FfmpegResponseTopic string
}

type Config struct {
	Server         *commonconfig.ServerConfig       `mapstructure:"server"`
	Log            *commonconfig.LoggingConfig      `mapstructure:"log"`
	Search         *SearchConfig                    `mapstructure:"search"`
	Extracting     *CommonExtractingConfig          `mapstructure:"extracting"`
	MediaStorage   *commonconfig.MediaStorageConfig `mapstructure:"media-storage"`
	TempStorage    *commonconfig.MediaStorageConfig `mapstructure:"temp-storage"`
	MetadataDb     *MetadataDbConfig                `mapstructure:"metadata-db"`
	ImageConverter *ImageConverterConfig            `mapstructure:"image-converter"`
	FfmpegService  *FfmpegServiceConfig             `mapstructure:"ffmpeg-service"`
	Extractor      *ExtractorConfig                 `mapstructure:"extractor"`
	Embedder       *EmbedderConfig                  `mapstructure:"embedder"`
	Audd           *AuddConfig                      `mapstructure:"audd"`
	Tagger         *TaggerConfig                    `mapstructure:"tagger"`
	Postgres       *PostgresConfig                  `mapstructure:"postgres"`
	Job            *JobConfig                       `mapstructure:"job"`
	Kafka          *KafkaConfig                     `mapstructure:"kafka"`
}

func NewConfig() (*Config, error) {
	cfg := &Config{}
	if err := viper.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("error reading config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks settings that depend on each other.
func (c *Config) Validate() error {
	if c.Postgres == nil || c.Postgres.Dsn == "" {
		return fmt.Errorf("postgres.Dsn is required: jobs are stored in Postgres")
	}
	if c.Job == nil {
		return fmt.Errorf("the job section is required")
	}
	if b := c.MetadataDb.BackendOrDefault(); b != MetadataBackendElastic && b != MetadataBackendPostgres {
		return fmt.Errorf("metadata-db.Backend %q must be %s or %s", b, MetadataBackendElastic, MetadataBackendPostgres)
	}
	if c.FfmpegService == nil {
		return fmt.Errorf("the ffmpeg-service section is required")
	}
	if c.Kafka == nil {
		return fmt.Errorf("the kafka section is required")
	}
	if err := c.Kafka.Validate(); err != nil {
		return err
	}
	k := c.Kafka
	if k.GroupId == "" || k.RequestTopic == "" || k.ResponseTopic == "" || k.FfmpegRequestTopic == "" || k.FfmpegResponseTopic == "" {
		return fmt.Errorf("kafka: GroupId and all four topics are required")
	}
	if err := c.Extractor.validate(); err != nil {
		return err
	}
	if err := c.Embedder.validate(); err != nil {
		return err
	}
	if err := c.Tagger.validate(); err != nil {
		return err
	}
	if c.FfmpegService.RetentionSeconds <= c.Job.DeadlineSeconds {
		return fmt.Errorf("ffmpeg-service.RetentionSeconds (%d) must exceed job.DeadlineSeconds (%d): "+
			"ffmpeg outputs must outlive the jobs that read them", c.FfmpegService.RetentionSeconds, c.Job.DeadlineSeconds)
	}
	return nil
}
