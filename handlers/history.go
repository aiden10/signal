package handlers

import (
	"log"
	"strconv"
	"strings"
	"time"

	"signal/db"
	"signal/models"
)

const (
	DefaultMonthlyBudgetUSD = 10.0
	globalBudgetGroupID     = "__global__"
	settingBudgetLimitUSD   = "budget_limit_usd"
	settingBudgetOffsetPref = "budget_offset_"
)

type HistoryHandler struct {
	database               *db.Database
	defaultMonthlyBudget   float64
}

func NewHistoryHandler(database *db.Database) *HistoryHandler {
	return &HistoryHandler{
		database:             database,
		defaultMonthlyBudget: DefaultMonthlyBudgetUSD,
	}
}

func (h *HistoryHandler) SetDefaultMonthlyBudget(usd float64) {
	if h != nil && usd > 0 {
		h.defaultMonthlyBudget = usd
	}
}

func (h *HistoryHandler) Record(groupId, author, text string) {
	if h == nil || h.database == nil {
		return
	}
	_ = h.database.InsertMessage(groupId, author, text)
}

func (h *HistoryHandler) RecordBotMessage(groupId, timestamp string) error {
	parsed, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	if err != nil {
		return err
	}
	return h.database.InsertBotMessage(groupId, parsed)
}

func (h *HistoryHandler) IsBotMessage(groupId string, timestamp int64) bool {
	isBotMessage, err := h.database.IsBotMessage(groupId, timestamp)
	if err != nil {
		log.Printf("Error checking bot message: %v", err)
		return false
	}
	return isBotMessage
}

func (h *HistoryHandler) RecordAttachments(groupId string, timestamp int64, attachments []models.Attachment) error {
	return h.database.InsertMessageAttachments(groupId, timestamp, attachments)
}

func (h *HistoryHandler) GetAttachments(groupId string, timestamp int64) []models.Attachment {
	attachments, err := h.database.GetMessageAttachments(groupId, timestamp)
	if err != nil {
		log.Printf("Error getting message attachments: %v", err)
		return nil
	}
	return attachments
}

func (h *HistoryHandler) RecordAgentLog(groupId, sender, prompt, trace string) {
	if h == nil || h.database == nil || strings.TrimSpace(trace) == "" {
		return
	}
	if err := h.database.InsertAgentLog(groupId, sender, prompt, trace); err != nil {
		log.Printf("Error recording agent log: %v", err)
	}
}

func (h *HistoryHandler) GetRecentAgentLogs(groupId string, limit int) ([]db.AgentLogEntry, error) {
	if h == nil || h.database == nil {
		return nil, nil
	}
	return h.database.GetRecentAgentLogs(groupId, limit)
}

func (h *HistoryHandler) GetRecent(groupId string, recentLimit int) []models.Message {
	if h == nil || h.database == nil || recentLimit <= 0 {
		return nil
	}
	return h.database.GetRecentMessages(groupId, recentLimit)
}

func (h *HistoryHandler) GetGroupMemory(groupId string) (string, error) {
	if h == nil || h.database == nil {
		return "", nil
	}
	return h.database.GetGroupMemory(groupId)
}

func (h *HistoryHandler) AppendGroupMemory(groupId, fact string) (string, error) {
	if h == nil || h.database == nil {
		return "", nil
	}
	return h.database.AppendGroupMemory(groupId, fact)
}

func (h *HistoryHandler) ClearGroupMemory(groupId string) error {
	if h == nil || h.database == nil {
		return nil
	}
	return h.database.SetGroupMemory(groupId, "")
}

type BudgetReport struct {
	YearMonth      string
	LimitUSD       float64
	TrackedCostUSD float64
	OffsetUSD      float64
	TotalSpentUSD  float64
	RemainingUSD   float64
	CallCount      int
	InputTokens    int64
	CachedTokens   int64
	OutputTokens   int64
	ThoughtsTokens int64
	Models         []string
}

func (h *HistoryHandler) GetBudgetReport(yearMonth string) (BudgetReport, error) {
	if strings.TrimSpace(yearMonth) == "" {
		yearMonth = time.Now().UTC().Format("2006-01")
	}

	report := BudgetReport{
		YearMonth: yearMonth,
		LimitUSD:  h.defaultMonthlyBudget,
	}
	if report.LimitUSD <= 0 {
		report.LimitUSD = DefaultMonthlyBudgetUSD
	}
	if h == nil || h.database == nil {
		report.RemainingUSD = report.LimitUSD
		return report, nil
	}

	if globalSettings, err := h.database.GetSettings(globalBudgetGroupID); err == nil {
		if rawLimit, ok := globalSettings[settingBudgetLimitUSD]; ok {
			if parsed, err := strconv.ParseFloat(rawLimit, 64); err == nil && parsed > 0 {
				report.LimitUSD = parsed
			}
		}
		if rawOffset, ok := globalSettings[settingBudgetOffsetPref+yearMonth]; ok {
			if parsed, err := strconv.ParseFloat(rawOffset, 64); err == nil {
				report.OffsetUSD = parsed
			}
		}
	}

	summary, err := h.database.GetMonthlyAPIUsage(yearMonth)
	if err != nil {
		return report, err
	}

	report.TrackedCostUSD = summary.CostUSD
	report.TotalSpentUSD = summary.CostUSD + report.OffsetUSD
	if report.TotalSpentUSD < 0 {
		report.TotalSpentUSD = 0
	}
	report.RemainingUSD = report.LimitUSD - report.TotalSpentUSD
	report.CallCount = summary.CallCount
	report.InputTokens = summary.InputTokens
	report.CachedTokens = summary.CachedTokens
	report.OutputTokens = summary.OutputTokens
	report.ThoughtsTokens = summary.ThoughtsTokens
	report.Models = summary.Models
	return report, nil
}

func (h *HistoryHandler) SetBudgetLimit(limitUSD float64) error {
	if h == nil || h.database == nil {
		return nil
	}
	return h.database.SetSetting(globalBudgetGroupID, settingBudgetLimitUSD, strconv.FormatFloat(limitUSD, 'f', 4, 64))
}

func (h *HistoryHandler) CalibrateMonthlySpent(yearMonth string, actualSpentUSD float64) error {
	if h == nil || h.database == nil {
		return nil
	}
	if strings.TrimSpace(yearMonth) == "" {
		yearMonth = time.Now().UTC().Format("2006-01")
	}
	summary, err := h.database.GetMonthlyAPIUsage(yearMonth)
	if err != nil {
		return err
	}
	offset := actualSpentUSD - summary.CostUSD
	return h.database.SetSetting(globalBudgetGroupID, settingBudgetOffsetPref+yearMonth, strconv.FormatFloat(offset, 'f', 6, 64))
}
