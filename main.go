package main

import (
	"context"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"signal/db"
	"signal/handlers"
	"signal/llm"
	"signal/models"
	"signal/sandbox"
)

func loadDotEnv(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(raw), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		if os.Getenv(key) == "" {
			_ = os.Setenv(key, val)
		}
	}
	return nil
}

func envString(keys ...string) string {
	for _, key := range keys {
		if val := strings.TrimSpace(os.Getenv(key)); val != "" {
			return val
		}
	}
	return ""
}

func envInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	val, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return val
}

func envFloat(key string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	val, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return fallback
	}
	return val
}

func envBool(key string, fallback bool) bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if raw == "" {
		return fallback
	}
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func main() {
	logger := log.Default()
	_ = loadDotEnv(".env")

	serverURL := os.Getenv("SERVER_URL")
	socketURL := os.Getenv("SOCKET_URL")
	phone := os.Getenv("PHONE_NUMBER")
	targetGroup := os.Getenv("GROUP_ID")

	if socketURL == "" {
		logger.Fatal("SOCKET_URL is required")
	}
	if serverURL == "" {
		logger.Fatal("SERVER_URL is required")
	}

	database, err := db.NewDatabase("memory.db")
	if err != nil {
		log.Fatal("Failed to open database: ", err)
	}
	if err := database.Migrate(); err != nil {
		log.Fatal("Failed to migrate database: ", err)
	}

	var sb sandbox.Runner
	if envBool("SANDBOX_ENABLED", true) {
		timeoutSec := envInt("SANDBOX_COMMAND_TIMEOUT", int(sandbox.DefaultCommandTimeout/time.Second))
		sb = sandbox.NewDockerSandbox(sandbox.Config{
			ContainerName:  os.Getenv("SANDBOX_CONTAINER_NAME"),
			WorkspaceDir:   os.Getenv("SANDBOX_WORKSPACE_DIR"),
			DockerBinary:   os.Getenv("SANDBOX_DOCKER_BIN"),
			UseSudo:        envBool("SANDBOX_USE_SUDO", false),
			MaxDiskMB:      envInt("SANDBOX_MAX_DISK_MB", sandbox.DefaultMaxDiskMB),
			DefaultTimeout: time.Duration(timeoutSec) * time.Second,
		})
	}

	ctx := context.Background()
	llmProvider, err := llm.NewLLMProvider(ctx, llm.Config{
		GeminiAPIKey:  os.Getenv("GEMINI_API_KEY"),
		ChatModel:     envString("LLM_MODEL", "GEMINI_MODEL"),
		ThinkingLevel: os.Getenv("GEMINI_THINKING_LEVEL"),
		MaxAgentSteps: envInt("AGENT_MAX_STEPS", llm.DefaultMaxAgentSteps),
		Sandbox:       sb,
		Memory:        database,
		Usage:         database,
	})
	if err != nil {
		logger.Fatal(err)
	}

	history := handlers.NewHistoryHandler(database)
	if budget := envFloat("MONTHLY_BUDGET_USD", handlers.DefaultMonthlyBudgetUSD); budget > 0 {
		history.SetDefaultMonthlyBudget(budget)
	}
	settings := handlers.NewSettingsHandler(database)
	allowlist := handlers.NewAllowlistHandler(database, phone)
	sender := models.NewSignalClient(serverURL, phone, targetGroup, logger)
	eventHandler := handlers.NewEventHandler(history, settings, allowlist, sb, llmProvider, sender, targetGroup, phone)
	socketHandler := handlers.NewSocketHandler(socketURL, eventHandler, logger)

	logger.Printf("starting socket handler (model=%s, thinking=%s, sandbox=%v)...", llmProvider.ChatModel, llmProvider.ThinkingLevel, sb != nil)
	socketHandler.Start()
}
