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
	DefaultThinkingLevel  = genai.ThinkingLevelLow
	DefaultMaxAgentSteps  = 12
	maxPromptMemoryBytes  = 12000
	maxStoredMemoryBytes  = 16000
)

type MemoryStore interface {
	SearchMessages(groupId, query, author string, limit int) ([]models.StoredMessage, error)
	GetMessagesAround(groupId string, centerID, before, after int) ([]models.StoredMessage, error)
	GetGroupMemory(groupId string) (string, error)
	SetGroupMemory(groupId, content string) error
	AppendGroupMemory(groupId, addition string) (string, error)
}

type UsageRecorder interface {
	InsertAPIUsage(entry models.APIUsage) error
}

type Config struct {
	GeminiAPIKey  string
	ChatModel     string
	ThinkingLevel string
	MaxAgentSteps int
	Sandbox       sandbox.Runner
	Memory        MemoryStore
	Usage         UsageRecorder
}

type contentGenerator interface {
	GenerateContent(ctx context.Context, model string, contents []*genai.Content, config *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error)
}

type LLMProvider struct {
	client        *genai.Client
	generator     contentGenerator
	ChatModel     string
	ThinkingLevel genai.ThinkingLevel
	MaxAgentSteps int
	Sandbox       sandbox.Runner
	Memory        MemoryStore
	Usage         UsageRecorder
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

	maxSteps := config.MaxAgentSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxAgentSteps
	}

	return &LLMProvider{
		client:        client,
		generator:     client.Models,
		ChatModel:     chatModel,
		ThinkingLevel: parseThinkingLevel(config.ThinkingLevel),
		MaxAgentSteps: maxSteps,
		Sandbox:       config.Sandbox,
		Memory:        config.Memory,
		Usage:         config.Usage,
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

func (p *LLMProvider) recordUsage(resp *genai.GenerateContentResponse) {
	if p.Usage == nil || resp == nil {
		return
	}
	usage, ok := UsageFromMetadata(p.ChatModel, resp.UsageMetadata)
	if !ok {
		return
	}
	if err := p.Usage.InsertAPIUsage(usage); err != nil {
		log.Printf("failed to record API usage: %v", err)
	}
}

func (p *LLMProvider) loadGroupMemory(groupId string) string {
	if p.Memory == nil || strings.TrimSpace(groupId) == "" {
		return ""
	}
	mem, err := p.Memory.GetGroupMemory(groupId)
	if err != nil {
		log.Printf("failed to load group memory: %v", err)
		return ""
	}
	mem = strings.TrimSpace(mem)
	if len(mem) > maxPromptMemoryBytes {
		mem = mem[:maxPromptMemoryBytes] + "\n... [truncated; call read_memory to inspect full file]"
	}
	return mem
}

func (p *LLMProvider) GenerateResponse(groupId string, recentMessages []models.Message, images []models.Image, systemPrompt, initialPrompt string, allowTools bool) models.Response {
	prompt := buildPrompt(recentMessages, initialPrompt)
	groupMemory := p.loadGroupMemory(groupId)

	if allowTools && (p.Sandbox != nil || p.Memory != nil) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()

		response, err := p.runAgentLoop(ctx, groupId, systemPrompt, groupMemory, prompt, images)
		if err != nil {
			return models.Response{Text: fmt.Sprintf("Error generating response: %v", err)}
		}
		log.Printf("Generated Agent Response (attachments=%d): %s", len(response.Attachments), response.Text)
		return response
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	response, err := p.generateChatOnly(ctx, systemPrompt, groupMemory, prompt, images)
	if err != nil {
		return models.Response{Text: fmt.Sprintf("Error generating response: %v", err)}
	}

	log.Println("Generated Response: " + response)
	return models.Response{Text: response}
}

func (p *LLMProvider) generateChatOnly(ctx context.Context, systemPrompt, groupMemory, prompt string, images []models.Image) (string, error) {
	contents := []*genai.Content{buildUserContent(prompt, images)}
	cfg := &genai.GenerateContentConfig{
		ThinkingConfig: p.thinkingConfig(),
		Tools: []*genai.Tool{
			{GoogleSearch: &genai.GoogleSearch{}},
		},
	}
	fullSystem := buildSystemPromptWithMemory(systemPrompt, groupMemory)
	if fullSystem != "" {
		cfg.SystemInstruction = genai.NewContentFromText(fullSystem, genai.RoleUser)
	}

	resp, err := p.generator.GenerateContent(ctx, p.ChatModel, contents, cfg)
	if err != nil {
		return "", err
	}
	p.recordUsage(resp)

	if thoughts := extractThoughts(resp); thoughts != "" {
		log.Printf("[chat] thinking: %s", compactLogText(thoughts, 400))
	}

	text := strings.TrimSpace(resp.Text())
	if text == "" {
		return "", fmt.Errorf("gemini returned an empty response")
	}
	return text, nil
}

func buildSystemPromptWithMemory(basePrompt, groupMemory string) string {
	basePrompt = strings.TrimSpace(basePrompt)
	groupMemory = strings.TrimSpace(groupMemory)
	if groupMemory == "" {
		return basePrompt
	}
	memBlock := "Persistent group memory (important facts about people in this chat):\n" + groupMemory
	if basePrompt == "" {
		return memBlock
	}
	return basePrompt + "\n\n" + memBlock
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

func buildPrompt(recentMessages []models.Message, initialPrompt string) string {
	var b strings.Builder
	b.WriteString("Recent messages:\n")
	for _, m := range recentMessages {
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
