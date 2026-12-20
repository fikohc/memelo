package openrouter

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"

	orsdk "github.com/OpenRouterTeam/go-sdk"
	"github.com/OpenRouterTeam/go-sdk/models/components"
	"github.com/fikohc/memelo/common/helper"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/ocr"
)

const orOnScreenTextProp = "on_screen_text"
const orAudioTranscriptProp = "audio_transcript"
const orCaptionProp = "caption"
const orHasMusicProp = "has_music"
const orToolName = "extract_metadata"

type OpenRouterExtractor struct {
	client  *orsdk.OpenRouter
	models  *conf.ExtractorProviderConfig
	prompts *conf.ExtractorPrompts
	wrapper *ocr.ConnectorWrapper
	slogger *slog.Logger
}

func NewOpenRouterExtractor(cfg *conf.Config) (ocr.LlmMediaExtractor, error) {
	c := cfg.Extractor.ProviderConfig()
	return &OpenRouterExtractor{
		client:  newClient(c.ApiKey, c.ApiEndpoint),
		models:  c,
		prompts: cfg.Extractor.PromptsOrEmpty(),
		wrapper: ocr.NewConnectorWrapper(2, 3),
		slogger: slog.With("service", "OpenRouterExtractor"),
	}, nil
}

// buildTool is the extraction tool of a media kind: audio has no on-screen
// text, video and audio say whether music plays.
func (e *OpenRouterExtractor) buildTool(kind ocr.ToolKind) components.ChatFunctionTool {
	const fieldType = schemaType
	const stringTyp = "string"
	const fieldDescription = "description"
	desc := e.prompts.OutputToolDescription
	props := map[string]any{
		orAudioTranscriptProp: map[string]any{fieldType: stringTyp, fieldDescription: e.prompts.OutputToolTranscriptionDesc},
		orCaptionProp:         map[string]any{fieldType: stringTyp, fieldDescription: e.prompts.OutputToolCaptionDesc},
	}
	if kind.HasOnScreenText() {
		props[orOnScreenTextProp] = map[string]any{fieldType: stringTyp, fieldDescription: e.prompts.OutputToolOnScreenTextDesc}
	}
	if kind.HasMusicFlag() {
		props[orHasMusicProp] = map[string]any{fieldType: "boolean", fieldDescription: e.prompts.OutputToolHasMusicDesc}
	}
	return components.CreateChatFunctionToolChatFunctionToolFunction(components.ChatFunctionToolFunction{
		Type: components.ChatFunctionToolTypeFunction,
		Function: components.ChatFunctionToolFunctionFunction{
			Name:        orToolName,
			Description: &desc,
			Parameters: map[string]any{
				fieldType:        schemaObject,
				schemaProperties: props,
				schemaRequired:   []string{orCaptionProp},
			},
		},
	})
}

func (e *OpenRouterExtractor) buildImageMessage(ctx context.Context, data temp.Data) (components.ChatMessages, error) {
	dataURL, err := toDataURL(data, "image/jpeg", e.slogger)
	if err != nil {
		return components.ChatMessages{}, fmt.Errorf("build image message: %w", err)
	}

	content := components.CreateChatUserMessageContentArrayOfChatContentItems([]components.ChatContentItems{
		components.CreateChatContentItemsText(components.ChatContentText{
			Type: components.ChatContentTextTypeText,
			Text: e.prompts.ImageExtractPrompt,
		}),
		components.CreateChatContentItemsImageURL(components.ChatContentImage{
			Type:     components.ChatContentImageTypeImageURL,
			ImageURL: components.ChatContentImageImageURL{URL: dataURL},
		}),
	})
	return components.CreateChatMessagesUser(components.ChatUserMessage{Content: content}), nil
}

func (e *OpenRouterExtractor) buildVideoMessage(ctx context.Context, data temp.Data) (components.ChatMessages, error) {
	dataURL, err := toDataURL(data, "video/mp4", e.slogger)
	if err != nil {
		return components.ChatMessages{}, fmt.Errorf("build video message: %w", err)
	}

	content := components.CreateChatUserMessageContentArrayOfChatContentItems([]components.ChatContentItems{
		components.CreateChatContentItemsText(components.ChatContentText{
			Type: components.ChatContentTextTypeText,
			Text: e.prompts.VideoExtractPrompt,
		}),
		components.CreateChatContentItemsVideoURL(components.ChatContentVideo{
			Type:     components.ChatContentVideoTypeVideoURL,
			VideoURL: components.ChatContentVideoInput{URL: dataURL},
		}),
	})
	return components.CreateChatMessagesUser(components.ChatUserMessage{Content: content}), nil
}

func (e *OpenRouterExtractor) buildAudioMessage(ctx context.Context, data temp.Data) (components.ChatMessages, error) {
	r, err := data.Reader()
	if err != nil {
		return components.ChatMessages{}, fmt.Errorf("build audio message: read data: %w", err)
	}
	defer helper.QuietClose(r, e.slogger)

	raw, err := io.ReadAll(r)
	if err != nil {
		return components.ChatMessages{}, fmt.Errorf("build audio message: read all: %w", err)
	}

	content := components.CreateChatUserMessageContentArrayOfChatContentItems([]components.ChatContentItems{
		components.CreateChatContentItemsText(components.ChatContentText{
			Type: components.ChatContentTextTypeText,
			Text: e.prompts.AudioExtractPrompt,
		}),
		components.CreateChatContentItemsInputAudio(components.ChatContentAudio{
			InputAudio: components.ChatContentAudioInputAudio{
				Data:   base64.StdEncoding.EncodeToString(raw),
				Format: "mp3",
			},
		}),
	})
	return components.CreateChatMessagesUser(components.ChatUserMessage{Content: content}), nil
}

func (e *OpenRouterExtractor) ProcessAudio(ctx context.Context, data temp.Data) (*ocr.MediaExtractResult, error) {
	e.slogger.InfoContext(ctx, "ProcessAudio start")

	var result *ocr.MediaExtractResult
	if err := e.wrapper.Do(ctx, func() error {
		msg, err := e.buildAudioMessage(ctx, data)
		if err != nil {
			return fmt.Errorf("ProcessAudio: %w", err)
		}
		result, err = e.sendChat(ctx, []components.ChatMessages{msg}, e.models.ModelAudio, ocr.ToolKindAudio)
		if err != nil {
			return fmt.Errorf("ProcessAudio: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	e.slogger.InfoContext(ctx, "ProcessAudio done")
	return result, nil
}

func (e *OpenRouterExtractor) sendChat(ctx context.Context, messages []components.ChatMessages, model string, kind ocr.ToolKind) (*ocr.MediaExtractResult, error) {
	toolChoice := components.CreateChatToolChoiceChatNamedToolChoice(components.ChatNamedToolChoice{
		Type:     components.ChatNamedToolChoiceTypeFunction,
		Function: components.ChatNamedToolChoiceFunction{Name: orToolName},
	})

	resp, err := e.client.Chat.Send(ctx, components.ChatRequest{
		Model:      &model,
		Messages:   messages,
		Tools:      []components.ChatFunctionTool{e.buildTool(kind)},
		ToolChoice: &toolChoice,
	})
	if err != nil {
		return nil, fmt.Errorf("chat send: %w", err)
	}
	if resp.ChatResult == nil || len(resp.ChatResult.Choices) == 0 {
		return nil, fmt.Errorf("chat returned no choices")
	}

	toolCalls := resp.ChatResult.Choices[0].Message.ToolCalls
	if len(toolCalls) == 0 {
		return nil, fmt.Errorf("model did not return %s call", orToolName)
	}

	var args map[string]any
	if err := json.Unmarshal([]byte(toolCalls[0].Function.Arguments), &args); err != nil {
		return nil, fmt.Errorf("parse tool arguments: %w", err)
	}

	return &ocr.MediaExtractResult{
		OnScreenText:    stringArg(args, orOnScreenTextProp),
		AudioTranscript: stringArg(args, orAudioTranscriptProp),
		Caption:         stringArg(args, orCaptionProp),
		HasMusic:        boolArg(args, orHasMusicProp),
	}, nil
}

func (e *OpenRouterExtractor) ProcessImage(ctx context.Context, data temp.Data) (*ocr.MediaExtractResult, error) {
	e.slogger.InfoContext(ctx, "ProcessImage start")

	var result *ocr.MediaExtractResult
	if err := e.wrapper.Do(ctx, func() error {
		msg, err := e.buildImageMessage(ctx, data)
		if err != nil {
			return err
		}
		result, err = e.sendChat(ctx, []components.ChatMessages{msg}, e.models.ModelImage, ocr.ToolKindImage)
		if err != nil {
			return fmt.Errorf("ProcessImage: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	e.slogger.InfoContext(ctx, "ProcessImage done")
	return result, nil
}

func (e *OpenRouterExtractor) ProcessVideo(ctx context.Context, data temp.Data) (*ocr.MediaExtractResult, error) {
	e.slogger.InfoContext(ctx, "ProcessVideo start")

	var result *ocr.MediaExtractResult
	if err := e.wrapper.Do(ctx, func() error {
		msg, err := e.buildVideoMessage(ctx, data)
		if err != nil {
			return fmt.Errorf("ProcessVideo: failed to build video message %w", err)
		}
		result, err = e.sendChat(ctx, []components.ChatMessages{msg}, e.models.ModelVideo, ocr.ToolKindVideo)
		if err != nil {
			return fmt.Errorf("ProcessVideo: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	e.slogger.InfoContext(ctx, "ProcessVideo done")
	return result, nil
}

func (e *OpenRouterExtractor) CombineResults(ctx context.Context, results []ocr.MediaExtractResult) (*ocr.MediaExtractResult, error) {
	e.slogger.InfoContext(ctx, "CombineResults start")

	var sb strings.Builder
	sb.WriteString(e.prompts.CombinePrompt)
	sb.WriteString("\n\n")
	for i, r := range results {
		_, err := fmt.Fprintf(&sb, "Segment %d:\non_screen_text: %s\naudio_transcript: %s\ncaption: %s\n\n",
			i+1, r.OnScreenText, r.AudioTranscript, r.Caption)
		if err != nil {
			return nil, fmt.Errorf("CombineResults: build prompt: %w", err)
		}
	}

	var result *ocr.MediaExtractResult
	if err := e.wrapper.Do(ctx, func() error {
		msg := components.CreateChatMessagesUser(components.ChatUserMessage{
			Content: components.CreateChatUserMessageContentStr(sb.String()),
		})
		var err error
		result, err = e.sendChat(ctx, []components.ChatMessages{msg}, e.models.ModelImage, ocr.ToolKindImage)
		if err != nil {
			return fmt.Errorf("CombineResults: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	e.slogger.InfoContext(ctx, "CombineResults done")
	return result, nil
}

func (e *OpenRouterExtractor) CheckDuplicate(ctx context.Context, a temp.Data, b temp.Data) (bool, error) {
	e.slogger.InfoContext(ctx, "CheckDuplicate start")

	var isDuplicate bool
	if err := e.wrapper.Do(ctx, func() error {
		dataURLa, err := toDataURL(a, "image/jpeg", e.slogger)
		if err != nil {
			return fmt.Errorf("CheckDuplicate: data url a: %w", err)
		}
		dataURLb, err := toDataURL(b, "image/jpeg", e.slogger)
		if err != nil {
			return fmt.Errorf("CheckDuplicate: data url b: %w", err)
		}

		content := components.CreateChatUserMessageContentArrayOfChatContentItems([]components.ChatContentItems{
			components.CreateChatContentItemsText(components.ChatContentText{
				Type: components.ChatContentTextTypeText,
				Text: e.prompts.DuplicatePrompt,
			}),
			components.CreateChatContentItemsImageURL(components.ChatContentImage{
				Type:     components.ChatContentImageTypeImageURL,
				ImageURL: components.ChatContentImageImageURL{URL: dataURLa},
			}),
			components.CreateChatContentItemsImageURL(components.ChatContentImage{
				Type:     components.ChatContentImageTypeImageURL,
				ImageURL: components.ChatContentImageImageURL{URL: dataURLb},
			}),
		})
		msg := components.CreateChatMessagesUser(components.ChatUserMessage{Content: content})

		const toolName = "check_duplicate"
		desc := e.prompts.DuplicateToolDescription
		tool := components.CreateChatFunctionToolChatFunctionToolFunction(components.ChatFunctionToolFunction{
			Type: components.ChatFunctionToolTypeFunction,
			Function: components.ChatFunctionToolFunctionFunction{
				Name:        toolName,
				Description: &desc,
				Parameters: map[string]any{
					schemaType: schemaObject,
					schemaProperties: map[string]any{
						"is_duplicate": map[string]any{schemaType: "boolean"},
					},
					schemaRequired: []string{"is_duplicate"},
				},
			},
		})

		toolChoice := components.CreateChatToolChoiceChatNamedToolChoice(components.ChatNamedToolChoice{
			Type:     components.ChatNamedToolChoiceTypeFunction,
			Function: components.ChatNamedToolChoiceFunction{Name: toolName},
		})

		resp, err := e.client.Chat.Send(ctx, components.ChatRequest{
			Model:      &e.models.ModelImage,
			Messages:   []components.ChatMessages{msg},
			Tools:      []components.ChatFunctionTool{tool},
			ToolChoice: &toolChoice,
		})
		if err != nil {
			return fmt.Errorf("CheckDuplicate chat send: %w", err)
		}
		if resp.ChatResult == nil || len(resp.ChatResult.Choices) == 0 {
			return fmt.Errorf("CheckDuplicate: chat returned no choices")
		}

		toolCalls := resp.ChatResult.Choices[0].Message.ToolCalls
		if len(toolCalls) == 0 {
			return fmt.Errorf("model did not return %s call", toolName)
		}

		var args map[string]any
		if err := json.Unmarshal([]byte(toolCalls[0].Function.Arguments), &args); err != nil {
			return fmt.Errorf("CheckDuplicate: parse tool arguments: %w", err)
		}

		isDuplicate = boolArg(args, "is_duplicate")
		return nil
	}); err != nil {
		return false, err
	}

	e.slogger.InfoContext(ctx, "CheckDuplicate done")
	return isDuplicate, nil
}

func stringArg(args map[string]any, key string) string {
	if v, ok := args[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func boolArg(args map[string]any, key string) bool {
	if v, ok := args[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}
