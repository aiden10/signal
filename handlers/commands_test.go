package handlers

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"signal/db"
	"signal/models"
	"signal/sandbox"
)

type recordingSender struct {
	messages            []string
	sentAttachments     [][]models.OutgoingAttachment
	timestamp           int64
	attachments         map[string][]byte
}

func (s *recordingSender) SendMessage(text, groupId string) (string, error) {
	return s.SendMessageWithAttachments(text, groupId, nil)
}

func (s *recordingSender) SendMessageWithAttachments(text, groupId string, attachments []models.OutgoingAttachment) (string, error) {
	s.messages = append(s.messages, text)
	s.sentAttachments = append(s.sentAttachments, attachments)
	s.timestamp++
	return strconv.FormatInt(s.timestamp, 10), nil
}

func (s *recordingSender) GetAttachment(id string) ([]byte, error) {
	if data, ok := s.attachments[id]; ok {
		return data, nil
	}
	return nil, fmt.Errorf("attachment %q not found", id)
}

type stubSandbox struct {
	resetCount int
}

func (s *stubSandbox) RunCommand(ctx context.Context, command, workdir string, timeoutSeconds int) (sandbox.CommandResult, error) {
	return sandbox.CommandResult{}, nil
}

func (s *stubSandbox) ReadFile(ctx context.Context, filePath string, maxBytes int) (string, error) {
	return "", nil
}

func (s *stubSandbox) ReadBinaryFile(ctx context.Context, filePath string, maxBytes int) ([]byte, error) {
	return nil, nil
}

func (s *stubSandbox) WriteFile(ctx context.Context, filePath, content string, appendMode bool) error {
	return nil
}

func (s *stubSandbox) ListFiles(ctx context.Context, dirPath string) (string, error) {
	return "", nil
}

func (s *stubSandbox) Status(ctx context.Context) (sandbox.StatusInfo, error) {
	return sandbox.StatusInfo{
		ContainerName: "signal-agent-sandbox",
		Running:       true,
		WorkspaceDir:  "/workspace",
		DiskUsedMB:    12,
		MaxDiskMB:     2048,
		MemoryLimit:   "1024 MB",
		CPULimit:      "1.00 cores",
	}, nil
}

func (s *stubSandbox) ResetWorkspace(ctx context.Context) error {
	s.resetCount++
	return nil
}

func (s *stubSandbox) LogEvent(ctx context.Context, message string) {}

const testAdminPhone = "+14165550100"

func newCommandTestHandler(t *testing.T) (*EventHandler, *recordingSender, *SettingsHandler, *AllowlistHandler, *stubSandbox) {
	t.Helper()

	database, err := db.NewDatabase(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})

	if err := database.Migrate(); err != nil {
		t.Fatalf("failed to migrate test database: %v", err)
	}

	history := NewHistoryHandler(database)
	settings := NewSettingsHandler(database)
	allowlist := NewAllowlistHandler(database, testAdminPhone)
	sb := &stubSandbox{}
	sender := &recordingSender{}
	return NewEventHandler(history, settings, allowlist, sb, nil, sender, "", testAdminPhone), sender, settings, allowlist, sb
}

func TestParseCommand(t *testing.T) {
	tests := []struct {
		text    string
		want    Command
		handled bool
	}{
		{text: "@gemini hello", handled: false},
		{text: "hello", handled: false},
		{text: "/", handled: false},
		{text: "  /help  ", want: Command{Name: "help"}, handled: true},
		{text: "/history 50", want: Command{Name: "history", Args: "50"}, handled: true},
		{text: "/allow 6475551234", want: Command{Name: "allow", Args: "6475551234"}, handled: true},
		{text: "/System-Prompt You are a pirate.", want: Command{Name: "system-prompt", Args: "You are a pirate."}, handled: true},
		{text: "/system-prompt\nYou are a pirate.\nAlways say arr.", want: Command{Name: "system-prompt", Args: "You are a pirate.\nAlways say arr."}, handled: true},
	}

	for _, test := range tests {
		got, handled := ParseCommand(test.text)
		if handled != test.handled {
			t.Errorf("ParseCommand(%q) handled = %v, want %v", test.text, handled, test.handled)
			continue
		}
		if got != test.want {
			t.Errorf("ParseCommand(%q) = %#v, want %#v", test.text, got, test.want)
		}
	}
}

func TestNormalizePhone(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"6475551234", "+16475551234"},
		{"647-555-1234", "+16475551234"},
		{"(647) 555-1234", "+16475551234"},
		{"16475551234", "+16475551234"},
		{"+16475551234", "+16475551234"},
		{"+447911123456", "+447911123456"},
	}

	for _, tc := range tests {
		got, err := NormalizePhone(tc.in, "1")
		if err != nil {
			t.Errorf("NormalizePhone(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizePhone(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAllowAndDisallowCommands(t *testing.T) {
	handler, sender, _, allowlist, _ := newCommandTestHandler(t)

	// Non-admin cannot modify allowlist
	if err := handler.HandleDataMessage("group", "+16475559999", "/allow 6475551234", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}
	if allowlist.IsAllowed("+16475551234") {
		t.Fatal("non-admin should not be able to add to allowlist")
	}

	// Admin can add using 10-digit local format
	if err := handler.HandleDataMessage("group", testAdminPhone, "/allow 647-555-1234", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}
	if !allowlist.IsAllowed("+16475551234") {
		t.Fatal("expected +16475551234 to be allowed")
	}
	if !allowlist.IsAllowed(testAdminPhone) {
		t.Fatal("admin should always be allowed")
	}

	// Admin cannot remove themselves
	if err := handler.HandleDataMessage("group", testAdminPhone, "/disallow "+testAdminPhone, true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}
	if !allowlist.IsAllowed(testAdminPhone) {
		t.Fatal("admin should still be allowed after disallow attempt")
	}

	// /allowed lists both admin and added friend
	if err := handler.HandleDataMessage("group", "+16475551234", "/allowed", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}
	lastMsg := sender.messages[len(sender.messages)-1]
	if !strings.Contains(lastMsg, testAdminPhone) || !strings.Contains(lastMsg, "+16475551234") {
		t.Errorf("/allowed output = %q, want both numbers", lastMsg)
	}

	// Admin can remove the friend
	if err := handler.HandleDataMessage("group", testAdminPhone, "/disallow 6475551234", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}
	if allowlist.IsAllowed("+16475551234") {
		t.Fatal("expected +16475551234 to be removed")
	}
}

func TestSandboxCommandsPermissions(t *testing.T) {
	handler, sender, _, _, sb := newCommandTestHandler(t)

	// Non-allowed user cannot inspect or reset sandbox
	_ = handler.HandleDataMessage("group", "+16475559999", "/sandbox", true)
	if !strings.Contains(sender.messages[len(sender.messages)-1], "not on the agent allowlist") {
		t.Errorf("expected allowlist denial, got %q", sender.messages[len(sender.messages)-1])
	}

	_ = handler.HandleDataMessage("group", "+16475559999", "/sandbox-reset", true)
	if sb.resetCount != 0 {
		t.Errorf("non-admin should not reset sandbox, resetCount = %d", sb.resetCount)
	}

	// Admin can inspect and reset sandbox
	_ = handler.HandleDataMessage("group", testAdminPhone, "/sandbox", true)
	if !strings.Contains(sender.messages[len(sender.messages)-1], "12 MB / 2048 MB") {
		t.Errorf("unexpected /sandbox output: %q", sender.messages[len(sender.messages)-1])
	}

	_ = handler.HandleDataMessage("group", testAdminPhone, "/sandbox-reset", true)
	if sb.resetCount != 1 {
		t.Errorf("expected resetCount = 1, got %d", sb.resetCount)
	}
}

func TestAgentLogCommand(t *testing.T) {
	handler, sender, _, _, _ := newCommandTestHandler(t)
	handler.History.RecordAgentLog("group", testAdminPhone, "plot y=x", "step 1 thinking: plotting\nstep 1 tool run_command -> exit=0")

	// Non-allowed user cannot read logs
	_ = handler.HandleDataMessage("group", "+16475559999", "/agent-log", true)
	if !strings.Contains(sender.messages[len(sender.messages)-1], "not on the agent allowlist") {
		t.Errorf("expected allowlist denial, got %q", sender.messages[len(sender.messages)-1])
	}

	// Admin can inspect logs
	_ = handler.HandleDataMessage("group", testAdminPhone, "/agent-log", true)
	got := sender.messages[len(sender.messages)-1]
	if !strings.Contains(got, "step 1 thinking: plotting") || !strings.Contains(got, "plot y=x") {
		t.Errorf("unexpected /agent-log output: %q", got)
	}
}

func TestMemoryAndBudgetCommands(t *testing.T) {
	handler, sender, _, _, _ := newCommandTestHandler(t)

	// Empty memory message
	_ = handler.HandleDataMessage("group", testAdminPhone, "/memory", true)
	if !strings.Contains(sender.messages[len(sender.messages)-1], "empty") {
		t.Errorf("expected empty memory notice, got %q", sender.messages[len(sender.messages)-1])
	}

	// Non-allowed user cannot add or clear memory
	_ = handler.HandleDataMessage("group", "+16475559999", "/memory add Secret", true)
	if !strings.Contains(sender.messages[len(sender.messages)-1], "not on the agent allowlist") {
		t.Errorf("expected allowlist denial, got %q", sender.messages[len(sender.messages)-1])
	}

	// Admin adds fact and reads it back
	_ = handler.HandleDataMessage("group", testAdminPhone, "/memory add Aiden likes espresso", true)
	_ = handler.HandleDataMessage("group", "+16475559999", "/memory", true)
	if !strings.Contains(sender.messages[len(sender.messages)-1], "Aiden likes espresso") {
		t.Errorf("expected saved fact in /memory, got %q", sender.messages[len(sender.messages)-1])
	}

	// Admin clears memory
	_ = handler.HandleDataMessage("group", testAdminPhone, "/memory clear", true)
	_ = handler.HandleDataMessage("group", testAdminPhone, "/memory", true)
	if !strings.Contains(sender.messages[len(sender.messages)-1], "empty") {
		t.Errorf("expected empty memory after clear, got %q", sender.messages[len(sender.messages)-1])
	}

	// Budget tracking & calibration
	_ = handler.History.database.InsertAPIUsage(models.APIUsage{
		Model:          "gemini-4-hydrogen",
		InputTokens:    100_000,
		CachedTokens:   20_000,
		OutputTokens:   10_000,
		ThoughtsTokens: 4_000,
		CostUSD:        0.25,
	})

	_ = handler.HandleDataMessage("group", testAdminPhone, "/budget", true)
	budgetOut := sender.messages[len(sender.messages)-1]
	if !strings.Contains(budgetOut, "$0.2500 / $10.00") || !strings.Contains(budgetOut, "$9.7500") {
		t.Errorf("unexpected /budget output: %q", budgetOut)
	}

	// Calibrate spend to $1.50 and verify remaining updates
	_ = handler.HandleDataMessage("group", testAdminPhone, "/budget set-spent 1.50", true)
	_ = handler.HandleDataMessage("group", testAdminPhone, "/budget", true)
	calibrated := sender.messages[len(sender.messages)-1]
	if !strings.Contains(calibrated, "$1.5000 / $10.00") || !strings.Contains(calibrated, "$8.5000") {
		t.Errorf("unexpected calibrated /budget output: %q", calibrated)
	}

	// Update limit to $20
	_ = handler.HandleDataMessage("group", testAdminPhone, "/budget limit 20", true)
	_ = handler.HandleDataMessage("group", testAdminPhone, "/budget", true)
	if !strings.Contains(sender.messages[len(sender.messages)-1], "/ $20.00") {
		t.Errorf("expected updated $20.00 limit, got %q", sender.messages[len(sender.messages)-1])
	}
}

func TestHistoryCommandUpdatesSettings(t *testing.T) {
	handler, sender, settings, _, _ := newCommandTestHandler(t)

	if err := handler.HandleDataMessage("group", "Alice", "/history 50", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}

	if got := settings.Get("group").HistoryLimit; got != 50 {
		t.Errorf("history limit = %d, want 50", got)
	}
	if len(sender.messages) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sender.messages))
	}
}

func TestSystemPromptCommandUpdatesSettings(t *testing.T) {
	handler, sender, settings, _, _ := newCommandTestHandler(t)
	prompt := "You are a pirate.\nAlways say arr."

	if err := handler.HandleDataMessage("group", "Alice", "/system-prompt "+prompt, true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}

	if got := settings.Get("group").SystemPrompt; got != prompt {
		t.Errorf("system prompt = %q, want %q", got, prompt)
	}
	if len(sender.messages) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sender.messages))
	}
}

func TestInvalidLimitDoesNotChangeSettings(t *testing.T) {
	handler, sender, settings, _, _ := newCommandTestHandler(t)

	for _, text := range []string{"/history nope", "/history -1", "/history 999"} {
		if err := handler.HandleDataMessage("group", "Alice", text, true); err != nil {
			t.Fatalf("HandleDataMessage failed: %v", err)
		}
	}

	got := settings.Get("group")
	if got.HistoryLimit != DefaultHistoryLimit {
		t.Errorf("history limit changed to %d, want default %d", got.HistoryLimit, DefaultHistoryLimit)
	}
	if len(sender.messages) != 3 {
		t.Fatalf("sent %d messages, want 3", len(sender.messages))
	}
}

func TestResetCommandRestoresDefaults(t *testing.T) {
	handler, _, settings, _, _ := newCommandTestHandler(t)

	if err := handler.HandleDataMessage("group", "Alice", "/history 5", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}
	if err := handler.HandleDataMessage("group", "Alice", "/system-prompt Be nice.", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}
	if err := handler.HandleDataMessage("group", "Alice", "/reset", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}

	got := settings.Get("group")
	if got != DefaultSettings() {
		t.Errorf("settings = %#v, want %#v", got, DefaultSettings())
	}
}

func TestUnknownCommandIsHandled(t *testing.T) {
	handler, sender, _, _, _ := newCommandTestHandler(t)

	if err := handler.HandleDataMessage("group", "Alice", "/does-not-exist", true); err != nil {
		t.Fatalf("HandleDataMessage failed: %v", err)
	}

	if len(sender.messages) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sender.messages))
	}
}
