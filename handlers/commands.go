package handlers

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode"

	"signal/sandbox"
)

const MaxContextMessages = 200

type Command struct {
	Name string
	Args string
}

type CommandHandler struct {
	history   *HistoryHandler
	settings  *SettingsHandler
	allowlist *AllowlistHandler
	sandbox   sandbox.Runner
}

func NewCommandHandler(history *HistoryHandler, settings *SettingsHandler, allowlist *AllowlistHandler, sb sandbox.Runner) *CommandHandler {
	return &CommandHandler{
		history:   history,
		settings:  settings,
		allowlist: allowlist,
		sandbox:   sb,
	}
}

func ParseCommand(text string) (Command, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return Command{}, false
	}

	body := strings.TrimSpace(strings.TrimPrefix(trimmed, "/"))
	if body == "" {
		return Command{}, false
	}

	index := strings.IndexFunc(body, unicode.IsSpace)
	if index == -1 {
		return Command{Name: strings.ToLower(body)}, true
	}

	return Command{
		Name: strings.ToLower(body[:index]),
		Args: strings.TrimSpace(body[index:]),
	}, true
}

func (h *CommandHandler) Handle(groupId, sender string, command Command) (string, bool) {
	switch command.Name {
	case "help":
		return h.helpText(groupId), true
	case "history":
		return h.updateHistoryLimit(groupId, command.Args), true
	case "relevant":
		return "Vector similarity lookup was replaced by agentic message search and /memory. Use /history <n> to control recent context or /memory to inspect saved group facts.", true
	case "system-prompt":
		return h.updateSystemPrompt(groupId, command.Args), true
	case "settings":
		return h.settingsText(groupId), true
	case "reset":
		return h.reset(groupId), true
	case "memory":
		return h.handleMemoryCommand(groupId, sender, command.Args), true
	case "budget":
		return h.handleBudgetCommand(sender, command.Args), true
	case "allow":
		return h.allowUser(sender, command.Args), true
	case "disallow":
		return h.disallowUser(sender, command.Args), true
	case "allowed":
		return h.listAllowedUsers(), true
	case "sandbox":
		return h.sandboxStatus(sender), true
	case "sandbox-reset":
		return h.resetSandbox(sender), true
	case "agent-log", "logs":
		return h.agentLogs(groupId, sender, command.Args), true
	case "ping":
		return "Pong! 🏓", true
	default:
		return fmt.Sprintf("Unknown command /%s. Use /help to see available commands.", command.Name), true
	}
}

func (h *CommandHandler) handleMemoryCommand(groupId, sender, args string) string {
	if h.history == nil {
		return "Group memory is not configured."
	}

	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		content, err := h.history.GetGroupMemory(groupId)
		if err != nil {
			log.Printf("Failed to read group memory: %v", err)
			return "Failed to read group memory."
		}
		if strings.TrimSpace(content) == "" {
			return "Group memory is empty. Tell @gemini facts to remember, or use /memory add <fact>."
		}
		return truncateForSignal("Group memory:\n"+content, 1900)
	}

	parts := strings.SplitN(trimmed, " ", 2)
	sub := strings.ToLower(strings.TrimSpace(parts[0]))
	rest := ""
	if len(parts) == 2 {
		rest = strings.TrimSpace(parts[1])
	}

	switch sub {
	case "clear":
		if h.allowlist != nil && !h.allowlist.IsAdmin(sender) {
			return "Only the bot admin can clear the group memory."
		}
		if err := h.history.ClearGroupMemory(groupId); err != nil {
			return "Failed to clear group memory."
		}
		return "Group memory cleared."

	case "add":
		if h.allowlist != nil && !h.allowlist.IsAllowed(sender) {
			return "You are not on the agent allowlist."
		}
		if rest == "" {
			return "Usage: /memory add <fact>"
		}
		if _, err := h.history.AppendGroupMemory(groupId, "- "+rest); err != nil {
			return "Failed to update group memory."
		}
		return "Saved to group memory."

	default:
		return "Usage: /memory, /memory add <fact>, or /memory clear (admin)"
	}
}

func (h *CommandHandler) handleBudgetCommand(sender, args string) string {
	if h.history == nil {
		return "Budget tracking is not configured."
	}

	trimmed := strings.TrimSpace(args)
	if trimmed != "" {
		fields := strings.Fields(trimmed)
		sub := strings.ToLower(fields[0])
		switch sub {
		case "limit":
			if h.allowlist != nil && !h.allowlist.IsAdmin(sender) {
				return "Only the bot admin can change the monthly budget limit."
			}
			if len(fields) != 2 {
				return "Usage: /budget limit <usd> (for example: /budget limit 10)"
			}
			val, err := strconv.ParseFloat(strings.TrimPrefix(fields[1], "$"), 64)
			if err != nil || val <= 0 || val > 10000 {
				return "Usage: /budget limit <usd> (must be > 0)"
			}
			if err := h.history.SetBudgetLimit(val); err != nil {
				return "Failed to update monthly budget limit."
			}
			return fmt.Sprintf("Monthly budget limit set to $%.2f.", val)

		case "set-spent":
			if h.allowlist != nil && !h.allowlist.IsAdmin(sender) {
				return "Only the bot admin can calibrate monthly spend."
			}
			if len(fields) != 2 {
				return "Usage: /budget set-spent <usd> (for example: /budget set-spent 1.50)"
			}
			val, err := strconv.ParseFloat(strings.TrimPrefix(fields[1], "$"), 64)
			if err != nil || val < 0 || val > 10000 {
				return "Usage: /budget set-spent <usd> (must be >= 0)"
			}
			if err := h.history.CalibrateMonthlySpent("", val); err != nil {
				return "Failed to calibrate monthly spend."
			}
			return fmt.Sprintf("Calibrated this month's spend to $%.2f.", val)

		default:
			return "Usage: /budget, /budget limit <usd>, or /budget set-spent <usd>"
		}
	}

	report, err := h.history.GetBudgetReport("")
	if err != nil {
		log.Printf("Failed to load budget report: %v", err)
		return "Failed to load budget report."
	}

	pct := 0.0
	if report.LimitUSD > 0 {
		pct = (report.TotalSpentUSD / report.LimitUSD) * 100
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("Monthly API Budget (%s)\n", report.YearMonth))
	b.WriteString(fmt.Sprintf("Estimated spent: $%.4f / $%.2f (%.1f%%)\n", report.TotalSpentUSD, report.LimitUSD, pct))
	if report.RemainingUSD >= 0 {
		b.WriteString(fmt.Sprintf("Estimated remaining: ~$%.4f\n", report.RemainingUSD))
	} else {
		b.WriteString(fmt.Sprintf("Over budget by: ~$%.4f\n", -report.RemainingUSD))
	}
	if report.OffsetUSD != 0 {
		b.WriteString(fmt.Sprintf("(Bot tracked: $%.4f, manual calibration: %+.4f)\n", report.TrackedCostUSD, report.OffsetUSD))
	}
	if len(report.Models) > 0 {
		b.WriteString(fmt.Sprintf("API calls: %d (%s)\n", report.CallCount, strings.Join(report.Models, ", ")))
	} else {
		b.WriteString(fmt.Sprintf("API calls: %d\n", report.CallCount))
	}
	b.WriteString(fmt.Sprintf("Tokens: %s in (%s cached) | %s out (%s thinking)\n",
		formatTokenCount(report.InputTokens),
		formatTokenCount(report.CachedTokens),
		formatTokenCount(report.OutputTokens),
		formatTokenCount(report.ThoughtsTokens),
	))
	b.WriteString("Note: Tracked locally from Gemini API usage metadata (Google has no live credit balance API; verify at aistudio.google.com/billing).")
	return b.String()
}

func formatTokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000.0)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000.0)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func truncateForSignal(text string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "\n... [truncated]"
}

func (h *CommandHandler) allowUser(sender, args string) string {
	if h.allowlist == nil {
		return "Allowlist is not configured."
	}
	if !h.allowlist.IsAdmin(sender) {
		return "Only the bot admin can modify the allowlist."
	}
	if strings.TrimSpace(args) == "" {
		return "Usage: /allow <phone_number> (for example: /allow 6475551234)"
	}

	normalized, err := h.allowlist.Allow(args, sender)
	if err != nil {
		return fmt.Sprintf("Failed to add number: %v", err)
	}
	return fmt.Sprintf("Added %s to the agent allowlist.", normalized)
}

func (h *CommandHandler) disallowUser(sender, args string) string {
	if h.allowlist == nil {
		return "Allowlist is not configured."
	}
	if !h.allowlist.IsAdmin(sender) {
		return "Only the bot admin can modify the allowlist."
	}
	if strings.TrimSpace(args) == "" {
		return "Usage: /disallow <phone_number>"
	}

	normalized, removed, err := h.allowlist.Disallow(args)
	if err != nil {
		return fmt.Sprintf("Failed to remove number: %v", err)
	}
	if !removed {
		return fmt.Sprintf("%s is not on the agent allowlist.", normalized)
	}
	return fmt.Sprintf("Removed %s from the agent allowlist.", normalized)
}

func (h *CommandHandler) listAllowedUsers() string {
	if h.allowlist == nil {
		return "Allowlist is not configured."
	}

	users, err := h.allowlist.List()
	if err != nil {
		log.Printf("Failed to list allowed users: %v", err)
		return "Failed to load the allowlist."
	}
	if len(users) == 0 {
		return "No users are currently on the agent allowlist."
	}

	admin := h.allowlist.AdminPhone()
	var b strings.Builder
	b.WriteString("Agent allowlist:\n")
	for _, phone := range users {
		b.WriteString("- ")
		b.WriteString(phone)
		if phone == admin {
			b.WriteString(" (admin)")
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

func (h *CommandHandler) sandboxStatus(sender string) string {
	if h.sandbox == nil {
		return "Agent sandbox is not enabled."
	}
	if h.allowlist != nil && !h.allowlist.IsAllowed(sender) {
		return "You are not on the agent allowlist."
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	status, err := h.sandbox.Status(ctx)
	if err != nil {
		return fmt.Sprintf("Failed to check sandbox status: %v", err)
	}

	state := "stopped"
	if status.Running {
		state = "running"
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("Sandbox (%s): %s\n", status.ContainerName, state))
	if status.MaxDiskMB > 0 {
		b.WriteString(fmt.Sprintf("Disk: %d MB / %d MB\n", status.DiskUsedMB, status.MaxDiskMB))
	} else {
		b.WriteString(fmt.Sprintf("Disk: %d MB\n", status.DiskUsedMB))
	}
	if status.MemoryLimit != "" {
		b.WriteString(fmt.Sprintf("Memory limit: %s\n", status.MemoryLimit))
	}
	if status.CPULimit != "" {
		b.WriteString(fmt.Sprintf("CPU limit: %s\n", status.CPULimit))
	}
	if !status.Running && status.Detail != "" {
		b.WriteString("Detail: " + status.Detail + "\n")
	}
	return strings.TrimSpace(b.String())
}

func (h *CommandHandler) resetSandbox(sender string) string {
	if h.sandbox == nil {
		return "Agent sandbox is not enabled."
	}
	if h.allowlist != nil && !h.allowlist.IsAdmin(sender) {
		return "Only the bot admin can reset the sandbox workspace."
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := h.sandbox.ResetWorkspace(ctx); err != nil {
		return fmt.Sprintf("Failed to reset sandbox workspace: %v", err)
	}
	return "Sandbox workspace cleared."
}

func (h *CommandHandler) agentLogs(groupId, sender, args string) string {
	if h.allowlist != nil && !h.allowlist.IsAllowed(sender) {
		return "You are not on the agent allowlist."
	}
	if h.history == nil {
		return "Agent logs are not available."
	}

	limit := 1
	if strings.TrimSpace(args) != "" {
		parsed, err := strconv.Atoi(strings.TrimSpace(args))
		if err != nil || parsed < 1 || parsed > 5 {
			return "Usage: /agent-log [1-5]"
		}
		limit = parsed
	}

	entries, err := h.history.GetRecentAgentLogs(groupId, limit)
	if err != nil {
		return "Failed to read agent logs."
	}
	if len(entries) == 0 {
		return "No agent activity logged yet."
	}

	var b strings.Builder
	for i, entry := range entries {
		if i > 0 {
			b.WriteString("\n---\n")
		}
		b.WriteString(fmt.Sprintf("Run #%d (%s)\nPrompt: %s\n%s",
			entry.ID,
			entry.CreatedAt.UTC().Format("2006-01-02 15:04:05 UTC"),
			summarize(entry.Prompt, 120),
			entry.Trace,
		))
	}

	return truncateForSignal(b.String(), 1900)
}

func (h *CommandHandler) updateHistoryLimit(groupId, args string) string {
	if args == "" {
		return fmt.Sprintf(
			"History context is %d recent messages. Use /history <0-%d> to change it.",
			h.settings.Get(groupId).HistoryLimit,
			MaxContextMessages,
		)
	}

	limit, ok := parseLimit(args)
	if !ok {
		return fmt.Sprintf("Usage: /history <0-%d>", MaxContextMessages)
	}

	if err := h.settings.SetHistoryLimit(groupId, limit); err != nil {
		log.Printf("Failed to update history limit: %v", err)
		return "Failed to update the history context."
	}

	return fmt.Sprintf("History context set to %d recent messages.", limit)
}

func (h *CommandHandler) updateSystemPrompt(groupId, args string) string {
	if args == "" {
		return "Current system prompt:\n" + h.settings.Get(groupId).SystemPrompt
	}

	if err := h.settings.SetSystemPrompt(groupId, args); err != nil {
		log.Printf("Failed to update system prompt: %v", err)
		return "Failed to update the system prompt."
	}

	return "System prompt updated. Use /system-prompt without arguments to view it."
}

func (h *CommandHandler) settingsText(groupId string) string {
	settings := h.settings.Get(groupId)
	return fmt.Sprintf(
		"Settings:\nHistory limit: %d\nSystem prompt: %s",
		settings.HistoryLimit,
		summarize(settings.SystemPrompt, 200),
	)
}

func (h *CommandHandler) helpText(groupId string) string {
	settings := h.settings.Get(groupId)
	return fmt.Sprintf(`Available commands:
/history <n> - recent messages sent to the AI (current: %d)
/system-prompt <prompt> - set the system prompt, or view it without arguments
/memory [add <fact> | clear] - view or edit saved group facts
/budget [limit <usd> | set-spent <usd>] - view estimated monthly API spend
/settings - show the current settings
/reset - restore the default settings
/allow <phone> - allow a phone number to use agent tools (admin only)
/disallow <phone> - remove a phone number from agent tools (admin only)
/allowed - list phone numbers allowed to use agent tools
/sandbox - show Docker sandbox status and resource usage
/sandbox-reset - wipe files in the sandbox workspace (admin only)
/agent-log [1-5] - show recent agent thoughts and tool calls
/ping - check whether the bot is online`, settings.HistoryLimit)
}

func (h *CommandHandler) reset(groupId string) string {
	if err := h.settings.Reset(groupId); err != nil {
		log.Printf("Failed to reset settings: %v", err)
		return "Failed to reset the settings."
	}
	return "Settings reset to defaults."
}

func parseLimit(args string) (int, bool) {
	limit, err := strconv.Atoi(args)
	if err != nil || limit < 0 || limit > MaxContextMessages {
		return 0, false
	}
	return limit, true
}

func summarize(text string, max int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "..."
}
