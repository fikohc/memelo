package conf

import (
	"strings"
	"testing"

	commonkafka "github.com/fikohc/memelo/common/kafka"
)

func validConfig() *Config {
	return &Config{
		Postgres:      &PostgresConfig{Dsn: "postgres://x"},
		Job:           &JobConfig{DeadlineSeconds: 60},
		FfmpegService: &FfmpegServiceConfig{RetentionSeconds: 120},
		Kafka: &KafkaConfig{
			Config:              commonkafka.Config{Brokers: "kafka:9092"},
			GroupId:             "storage-service",
			RequestTopic:        "storage.job.request",
			ResponseTopic:       "storage.job.response",
			FfmpegRequestTopic:  "ffmpeg.job.request",
			FfmpegResponseTopic: "ffmpeg.job.response",
		},
	}
}

func TestValidate(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("Validate() = %v, want ok", err)
	}
	cases := map[string]func(*Config){
		"no kafka section":         func(c *Config) { c.Kafka = nil },
		"no brokers":               func(c *Config) { c.Kafka.Brokers = "" },
		"no ffmpeg topic":          func(c *Config) { c.Kafka.FfmpegResponseTopic = "" },
		"sasl without password":    func(c *Config) { c.Kafka.SaslMechanism, c.Kafka.SaslUsername = "plain", "u" },
		"no postgres":              func(c *Config) { c.Postgres = nil },
		"retention below deadline": func(c *Config) { c.FfmpegService.RetentionSeconds = 30 },
		"unknown tagging provider": func(c *Config) { c.Tagger = &TaggerConfig{Provider: "other"} },
		"unknown extractor":        func(c *Config) { c.Extractor = &ExtractorConfig{Provider: "other"} },
		"unknown embedder":         func(c *Config) { c.Embedder = &EmbedderConfig{Provider: "other"} },
		"tagging threshold of 1":   func(c *Config) { c.Tagger = &TaggerConfig{Threshold: 1} },
		"too many questions":       func(c *Config) { c.Tagger = &TaggerConfig{MaxQuestions: 1001} },
		"unknown tagging mode":     func(c *Config) { c.Tagger = &TaggerConfig{Mode: "other"} },
	}
	for name, mutate := range cases {
		cfg := validConfig()
		mutate(cfg)
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want an error", name)
		}
	}
}

func TestTaggingProvider(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"defaults to gemini", Config{}, ProviderGemini},
		{"follows the extractor provider", Config{Extractor: &ExtractorConfig{Provider: "openrouter"}}, ProviderOpenRouter},
		{"own provider wins", Config{Extractor: &ExtractorConfig{Provider: "openrouter"}, Tagger: &TaggerConfig{Provider: "gemini"}}, ProviderGemini},
	}
	for _, tc := range cases {
		if got := tc.cfg.TaggingProvider(); got != tc.want {
			t.Errorf("%s: TaggingProvider() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTaggingDefaults(t *testing.T) {
	var c *TaggerConfig
	if c.ThresholdOrDefault() != DefaultTaggingThreshold || c.MaxTagsOrDefault() != DefaultTaggingMaxTags ||
		c.MaxQuestionsOrDefault() != DefaultTaggingMaxQuestions {
		t.Errorf("nil config defaults = %v %v %v", c.ThresholdOrDefault(), c.MaxTagsOrDefault(), c.MaxQuestionsOrDefault())
	}
}

func TestRequirePrompts(t *testing.T) {
	p := &TaggerPrompts{QuestionTemplate: "q", TrueDescription: "t", FalseDescription: "f"}
	if err := p.RequirePrompts(TaggingModeDecision); err != nil {
		t.Errorf("decision: %v", err)
	}
	if err := p.RequirePrompts(TaggingModeChat); err == nil || !strings.Contains(err.Error(), "chat-prompt") {
		t.Errorf("chat without chat-prompt: %v", err)
	}
	p.Chat, p.ChatToolDescription = "c", "d"
	if err := p.RequirePrompts(TaggingModeChat); err != nil {
		t.Errorf("chat: %v", err)
	}
	if err := (&TaggerPrompts{}).RequirePrompts(TaggingModeDecision); err == nil || !strings.Contains(err.Error(), "question-template") {
		t.Errorf("empty: %v", err)
	}
}

func TestTaggingChatModel(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"none", Config{}, ""},
		{"openrouter extractor's image model", Config{Extractor: &ExtractorConfig{Provider: "openrouter", OpenRouter: &ExtractorProviderConfig{ModelImage: "or-img"}}}, "or-img"},
		{"gemini extractor's image model", Config{Extractor: &ExtractorConfig{Gemini: &ExtractorProviderConfig{ModelImage: "g-img"}}}, "g-img"},
		{"same provider as the tagger", Config{
			Extractor: &ExtractorConfig{Provider: "gemini", OpenRouter: &ExtractorProviderConfig{ModelImage: "or-img"}},
			Tagger:    &TaggerConfig{Provider: "openrouter"},
		}, "or-img"},
		{"own model wins", Config{
			Extractor: &ExtractorConfig{Gemini: &ExtractorProviderConfig{ModelImage: "g-img"}},
			Tagger:    &TaggerConfig{Gemini: &TaggerProviderConfig{Model: "mine"}},
		}, "mine"},
	}
	for _, tc := range cases {
		if got := tc.cfg.TaggingChatModel(); got != tc.want {
			t.Errorf("%s: TaggingChatModel() = %q, want %q", tc.name, got, tc.want)
		}
	}
	if (&Config{}).TaggingMode() != TaggingModeDecision {
		t.Errorf("default mode is not decision")
	}
	if got := (&TaggerConfig{Mode: TaggingModeChat}).MaxQuestionsOrDefault(); got != DefaultTaggingChatMaxQuestions {
		t.Errorf("chat max questions = %d", got)
	}
}

func TestProviderConfig(t *testing.T) {
	or := &ExtractorProviderConfig{ApiKey: "or"}
	if got := (&ExtractorConfig{Provider: "openrouter", OpenRouter: or}).ProviderConfig(); got != or {
		t.Errorf("extractor ProviderConfig() = %+v", got)
	}
	var none *ExtractorConfig
	if none.ProviderConfig() == nil || none.PromptsOrEmpty() == nil || none.ProviderName() != ProviderGemini {
		t.Errorf("nil extractor config has no defaults")
	}
	g := &EmbedderProviderConfig{Model: "m"}
	if got := (&EmbedderConfig{Gemini: g}).ProviderConfig(); got != g {
		t.Errorf("embedder ProviderConfig() = %+v", got)
	}
	c := Config{Tagger: &TaggerConfig{Provider: "openrouter", OpenRouter: &TaggerProviderConfig{ApiKey: "k"}, Gemini: &TaggerProviderConfig{ApiKey: "g"}}}
	if c.TaggingProviderConfig().ApiKey != "k" {
		t.Errorf("TaggingProviderConfig() is not the openrouter one")
	}
	if (&Config{}).TaggingProviderConfig() == nil {
		t.Errorf("TaggingProviderConfig() of no tagger is nil")
	}
}
