package llm

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"google.golang.org/genai"
	"signal/models"
	"signal/sandbox"
)

const (
	DefaultChatModel      = "gemini-4-hydrogen"
	DefaultEmbeddingModel = "gemini-embedding-001"
	DefaultThinkingLevel  = genai.ThinkingLevelLow
	DefaultMaxAgentSteps  = 12
)

type Config struct {
	GeminiAPIKey   string
	ChatModel      string
	EmbeddingModel string
	ThinkingLevel  string
	MaxAgentSteps  int
	Sandbox        sandbox.Runner
}

type contentGenerator interface {
	GenerateContent(ctx context.Context, model string, contents []*genai.Content, config *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error)
}

type LLMProvider struct {
	client         *genai.Client
	generator      contentGenerator
	ChatModel      string
	EmbeddingModel string
	ThinkingLevel  genai.ThinkingLevel
	MaxAgentSteps  int
	Sandbox        sandbox.Runner
}

func NewLLMProvider(ctx context.Context, config Config) (*LLMProvider, error) {
	if strings.TrimSpace(config.GeminiAPIKey) == "" {
		return nil, fmt.Errorf("GEMINI_API_KEY is not set")
	}

	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:  strings.TrimSpace(config.GeminiAPIKey),
		Backend: genai.BackendGeminiAPI,
	})
	if err != nil {
		return nil, err
	}

	chatModel := strings.TrimSpace(config.ChatModel)
	if chatModel == "" {
		chatModel = DefaultChatModel
	}

	embeddingModel := strings.TrimSpace(config.EmbeddingModel)
	if embeddingModel == "" {
		embeddingModel = DefaultEmbeddingModel
	}

	maxSteps := config.MaxAgentSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxAgentSteps
	}

	return &LLMProvider{
		client:         client,
		generator:      client.Models,
		ChatModel:      chatModel,
		EmbeddingModel: embeddingModel,
		ThinkingLevel:  parseThinkingLevel(config.ThinkingLevel),
		MaxAgentSteps:  maxSteps,
		Sandbox:        config.Sandbox,
	}, nil
}

func parseThinkingLevel(raw string) genai.ThinkingLevel {
	normalized := strings.ToUpper(strings.TrimSpace(raw))
	switch normalized {
	case "":
		return DefaultThinkingLevel
	case "NONE", "OFF", "DEFAULT":
		return genai.ThinkingLevelUnspecified
	case "MINIMAL":
		return genai.ThinkingLevelMinimal
	case "LOW":
		return genai.ThinkingLevelLow
	case "MEDIUM":
		return genai.ThinkingLevelMedium
	case "HIGH":
		return genai.ThinkingLevelHigh
	default:
		return genai.ThinkingLevel(normalized)
	}
}

func (p *LLMProvider) thinkingConfig() *genai.ThinkingConfig {
	if p.ThinkingLevel == "" || p.ThinkingLevel == genai.ThinkingLevelUnspecified {
		return nil
	}
	return &genai.ThinkingConfig{
		IncludeThoughts: true,
		ThinkingLevel:   p.ThinkingLevel,
	}
}

func (p *LLMProvider) GenerateResponse(relevantMessages, recentMessages []models.Message, images []models.Image, systemPrompt, initialPrompt string, allowTools bool) models.Response {
	prompt := buildPrompt(relevantMessages, recentMessages, initialPrompt)

	if allowTools && p.Sandbox != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()

		response, err := p.runAgentLoop(ctx, systemPrompt, prompt, images)
		if err != nil {
			return models.Response{Text: fmt.Sprintf("Error generating response: %v", err)}
		}
		log.Printf("Generated Agent Response (attachments=%d): %s", len(response.Attachments), response.Text)
		return response
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	response, err := p.generateChatOnly(ctx, systemPrompt, prompt, images)
	if err != nil {
		return models.Response{Text: fmt.Sprintf("Error generating response: %v", err)}
	}

	log.Println("Generated Response: " + response)
	return models.Response{Text: response}
}

func (p *LLMProvider) generateChatOnly(ctx context.Context, systemPrompt, prompt string, images []models.Image) (string, error) {
	contents := []*genai.Content{buildUserContent(prompt, images)}
	cfg := &genai.GenerateContentConfig{
		ThinkingConfig: p.thinkingConfig(),
		Tools: []*genai.Tool{
			{GoogleSearch: &genai.GoogleSearch{}},
		},
	}
	if strings.TrimSpace(systemPrompt) != "" {
		cfg.SystemInstruction = genai.NewContentFromText(systemPrompt, genai.RoleUser)
	}

	resp, err := p.generator.GenerateContent(ctx, p.ChatModel, contents, cfg)
	if err != nil {
		return "", err
	}

	if thoughts := extractThoughts(resp); thoughts != "" {
		log.Printf("[chat] thinking: %s", compactLogText(thoughts, 400))
	}

	text := strings.TrimSpace(resp.Text())
	if text == "" {
		return "", fmt.Errorf("gemini returned an empty response")
	}
	return text, nil
}

func (p *LLMProvider) GenerateEmbedding(text string) ([]float32, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	contents := []*genai.Content{
		genai.NewContentFromText(text, genai.RoleUser),
	}

	result, err := p.client.Models.EmbedContent(ctx, p.EmbeddingModel, contents, nil)
	if err != nil {
		return nil, err
	}

	if len(result.Embeddings) == 0 {
		return nil, fmt.Errorf("no embeddings returned")
	}

	return result.Embeddings[0].Values, nil
}

func buildUserContent(prompt string, images []models.Image) *genai.Content {
	parts := make([]*genai.Part, 0, len(images)+1)
	parts = append(parts, genai.NewPartFromText(prompt))
	for _, img := range images {
		contentType := strings.TrimSpace(img.ContentType)
		if contentType == "" {
			contentType = http.DetectContentType(img.Data)
		}
		parts = append(parts, genai.NewPartFromBytes(img.Data, contentType))
	}
	return genai.NewContentFromParts(parts, genai.RoleUser)
}

func buildPrompt(relevantMessages, recentMessages []models.Message, initialPrompt string) string {
	var b strings.Builder
	b.WriteString("Recent messages:\n")
	for _, m := range recentMessages {
		b.WriteString("- ")
		b.WriteString(m.Author)
		b.WriteString(": ")
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	b.WriteString("Relevant messages:\n")
	for _, m := range relevantMessages {
		b.WriteString("- ")
		b.WriteString(m.Author)
		b.WriteString(": ")
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	b.WriteString("\nUser request:\n")
	b.WriteString(initialPrompt)
	return b.String()
}
