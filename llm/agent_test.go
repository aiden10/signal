package llm

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/genai"
	"signal/models"
	"signal/sandbox"
)

type fakeGenerator struct {
	responses []*genai.GenerateContentResponse
	calls     int
	configs   []*genai.GenerateContentConfig
	contents  [][]*genai.Content
}

func (f *fakeGenerator) GenerateContent(ctx context.Context, model string, contents []*genai.Content, config *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
	idx := f.calls
	f.calls++
	f.configs = append(f.configs, config)
	copied := make([]*genai.Content, len(contents))
	copy(copied, contents)
	f.contents = append(f.contents, copied)

	if idx >= len(f.responses) {
		return nil, fmt.Errorf("unexpected GenerateContent call #%d", idx+1)
	}
	return f.responses[idx], nil
}

type fakeSandbox struct {
	commands    []string
	files       map[string]string
	binaryFiles map[string][]byte
	logs        []string
}

func (f *fakeSandbox) RunCommand(ctx context.Context, command, workdir string, timeoutSeconds int) (sandbox.CommandResult, error) {
	f.commands = append(f.commands, command)
	return sandbox.CommandResult{Stdout: "command output\n", ExitCode: 0}, nil
}

func (f *fakeSandbox) ReadFile(ctx context.Context, filePath string, maxBytes int) (string, error) {
	if content, ok := f.files[filePath]; ok {
		return content, nil
	}
	return "", fmt.Errorf("not found")
}

func (f *fakeSandbox) ReadBinaryFile(ctx context.Context, filePath string, maxBytes int) ([]byte, error) {
	if data, ok := f.binaryFiles[filePath]; ok {
		return data, nil
	}
	if content, ok := f.files[filePath]; ok {
		return []byte(content), nil
	}
	return nil, fmt.Errorf("not found")
}

func (f *fakeSandbox) WriteFile(ctx context.Context, filePath, content string, appendMode bool) error {
	if f.files == nil {
		f.files = map[string]string{}
	}
	if appendMode {
		f.files[filePath] += content
	} else {
		f.files[filePath] = content
	}
	return nil
}

func (f *fakeSandbox) ListFiles(ctx context.Context, dirPath string) (string, error) {
	return "total 0\n", nil
}

func (f *fakeSandbox) Status(ctx context.Context) (sandbox.StatusInfo, error) {
	return sandbox.StatusInfo{ContainerName: "box", Running: true, DiskUsedMB: 10, MaxDiskMB: 2048}, nil
}

func (f *fakeSandbox) ResetWorkspace(ctx context.Context) error {
	f.files = map[string]string{}
	return nil
}

func (f *fakeSandbox) LogEvent(ctx context.Context, message string) {
	f.logs = append(f.logs, message)
}

func TestGenerateResponseChatOnlyUsesGoogleSearchAndNoSandboxTools(t *testing.T) {
	gen := &fakeGenerator{
		responses: []*genai.GenerateContentResponse{
			{
				Candidates: []*genai.Candidate{
					{Content: genai.NewContentFromText("just chatting", genai.RoleModel)},
				},
			},
		},
	}
	sb := &fakeSandbox{}
	provider := &LLMProvider{
		generator:     gen,
		ChatModel:     DefaultChatModel,
		ThinkingLevel: DefaultThinkingLevel,
		Sandbox:       sb,
	}

	got := provider.GenerateResponse(nil, nil, []models.Image{{ContentType: "image/png", Data: []byte("abc")}}, "be helpful", "hi", false)
	if got.Text != "just chatting" {
		t.Fatalf("response = %q, want %q", got.Text, "just chatting")
	}
	if gen.calls != 1 {
		t.Fatalf("calls = %d, want 1", gen.calls)
	}
	if gen.configs[0].ThinkingConfig == nil || gen.configs[0].ThinkingConfig.ThinkingLevel != genai.ThinkingLevelLow {
		t.Errorf("expected ThinkingLevelLow, got %#v", gen.configs[0].ThinkingConfig)
	}
	if len(gen.configs[0].Tools) != 1 || gen.configs[0].Tools[0].GoogleSearch == nil {
		t.Errorf("expected GoogleSearch tool in chat-only mode, got %#v", gen.configs[0].Tools)
	}
	if len(gen.contents[0][0].Parts) != 2 {
		t.Errorf("expected text + image parts, got %d parts", len(gen.contents[0][0].Parts))
	}
}

func TestAgentLoopExecutesToolCallsAndReturnsFinalText(t *testing.T) {
	gen := &fakeGenerator{
		responses: []*genai.GenerateContentResponse{
			{
				Candidates: []*genai.Candidate{
					{
						Content: genai.NewContentFromParts([]*genai.Part{
							{
								FunctionCall: &genai.FunctionCall{
									ID:   "call-1",
									Name: "run_command",
									Args: map[string]any{"command": "uname -a"},
								},
							},
						}, genai.RoleModel),
					},
				},
			},
			{
				Candidates: []*genai.Candidate{
					{Content: genai.NewContentFromText("It is running Linux!", genai.RoleModel)},
				},
			},
		},
	}
	sb := &fakeSandbox{}
	provider := &LLMProvider{
		generator:     gen,
		ChatModel:     DefaultChatModel,
		ThinkingLevel: DefaultThinkingLevel,
		MaxAgentSteps: 5,
		Sandbox:       sb,
	}

	got := provider.GenerateResponse(nil, nil, nil, "be concise", "check the os", true)
	if got.Text != "It is running Linux!" {
		t.Fatalf("response = %q, want %q", got.Text, "It is running Linux!")
	}
	if gen.configs[0].ThinkingConfig == nil || gen.configs[0].ThinkingConfig.ThinkingLevel != genai.ThinkingLevelLow {
		t.Errorf("expected ThinkingLevelLow in agent mode, got %#v", gen.configs[0].ThinkingConfig)
	}
	if len(sb.commands) != 1 || sb.commands[0] != "uname -a" {
		t.Fatalf("sandbox commands = %#v, want [uname -a]", sb.commands)
	}
	if gen.calls != 2 {
		t.Fatalf("calls = %d, want 2", gen.calls)
	}

	// Verify second turn includes user prompt, model function call, and function response with matching ID.
	secondTurnContents := gen.contents[1]
	if len(secondTurnContents) != 3 {
		t.Fatalf("second turn contents len = %d, want 3", len(secondTurnContents))
	}
	fnResp := secondTurnContents[2].Parts[0].FunctionResponse
	if fnResp == nil || fnResp.ID != "call-1" || fnResp.Name != "run_command" {
		t.Fatalf("unexpected function response: %#v", fnResp)
	}
	if fnResp.Response["stdout"] != "command output\n" {
		t.Errorf("function response stdout = %#v", fnResp.Response["stdout"])
	}
}

func TestAgentLoopCapsStepsAndSummarizes(t *testing.T) {
	toolTurn := &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{
			{
				Content: genai.NewContentFromParts([]*genai.Part{
					{
						FunctionCall: &genai.FunctionCall{
							Name: "list_files",
							Args: map[string]any{},
						},
					},
				}, genai.RoleModel),
			},
		},
	}
	gen := &fakeGenerator{
		responses: []*genai.GenerateContentResponse{
			toolTurn,
			toolTurn,
			{
				Candidates: []*genai.Candidate{
					{Content: genai.NewContentFromText("Summary after hitting limit.", genai.RoleModel)},
				},
			},
		},
	}
	provider := &LLMProvider{
		generator:     gen,
		ChatModel:     DefaultChatModel,
		MaxAgentSteps: 2,
		Sandbox:       &fakeSandbox{},
	}

	got := provider.GenerateResponse(nil, nil, nil, "", "loop forever", true)
	if !strings.Contains(got.Text, "Summary after hitting limit.") {
		t.Fatalf("response = %q, want summary", got.Text)
	}
	if gen.calls != 3 {
		t.Fatalf("calls = %d, want 3 (2 steps + 1 summary)", gen.calls)
	}
	if len(gen.configs[2].Tools) != 0 {
		t.Errorf("final summary turn should not provide tools, got %d", len(gen.configs[2].Tools))
	}
}

func TestDefaultModelAndThinkingLevelParsing(t *testing.T) {
	if DefaultChatModel != "gemini-4-hydrogen" {
		t.Errorf("DefaultChatModel = %q, want gemini-4-hydrogen", DefaultChatModel)
	}

	tests := []struct {
		in   string
		want genai.ThinkingLevel
	}{
		{"", genai.ThinkingLevelLow},
		{"low", genai.ThinkingLevelLow},
		{"MEDIUM", genai.ThinkingLevelMedium},
		{"high", genai.ThinkingLevelHigh},
		{"xhigh", genai.ThinkingLevel("XHIGH")},
		{"off", genai.ThinkingLevelUnspecified},
	}

	for _, tc := range tests {
		if got := parseThinkingLevel(tc.in); got != tc.want {
			t.Errorf("parseThinkingLevel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAgentLoopSendFileQueuesAttachment(t *testing.T) {
	pngData := []byte{0x89, 0x50, 0x4E, 0x47}
	gen := &fakeGenerator{
		responses: []*genai.GenerateContentResponse{
			{
				Candidates: []*genai.Candidate{
					{
						Content: genai.NewContentFromParts([]*genai.Part{
							{
								FunctionCall: &genai.FunctionCall{
									ID:   "send-1",
									Name: "send_file",
									Args: map[string]any{"path": "plots/graph.png"},
								},
							},
						}, genai.RoleModel),
					},
				},
			},
			{
				Candidates: []*genai.Candidate{
					{Content: genai.NewContentFromText("Here's your graph!", genai.RoleModel)},
				},
			},
		},
	}
	sb := &fakeSandbox{
		binaryFiles: map[string][]byte{
			"plots/graph.png": pngData,
		},
	}
	provider := &LLMProvider{
		generator:     gen,
		ChatModel:     DefaultChatModel,
		ThinkingLevel: DefaultThinkingLevel,
		MaxAgentSteps: 5,
		Sandbox:       sb,
	}

	got := provider.GenerateResponse(nil, nil, nil, "", "plot y=x^2", true)
	if got.Text != "Here's your graph!" {
		t.Fatalf("text = %q, want %q", got.Text, "Here's your graph!")
	}
	if len(got.Attachments) != 1 {
		t.Fatalf("attachments = %d, want 1", len(got.Attachments))
	}
	if got.Attachments[0].Filename != "graph.png" {
		t.Errorf("filename = %q, want graph.png", got.Attachments[0].Filename)
	}
	if got.Attachments[0].ContentType != "image/png" {
		t.Errorf("contentType = %q, want image/png", got.Attachments[0].ContentType)
	}
	if string(got.Attachments[0].Data) != string(pngData) {
		t.Errorf("data mismatch")
	}
}

func TestAgentLoopLogsThoughtsAndToolCalls(t *testing.T) {
	gen := &fakeGenerator{
		responses: []*genai.GenerateContentResponse{
			{
				Candidates: []*genai.Candidate{
					{
						Content: genai.NewContentFromParts([]*genai.Part{
							{Text: "I should check the date first.", Thought: true},
							{
								FunctionCall: &genai.FunctionCall{
									ID:   "call-1",
									Name: "run_command",
									Args: map[string]any{"command": "date"},
								},
							},
						}, genai.RoleModel),
					},
				},
			},
			{
				Candidates: []*genai.Candidate{
					{
						Content: genai.NewContentFromParts([]*genai.Part{
							{Text: "Got the date, replying cleanly.", Thought: true},
							{Text: "Today is Sunday!"},
						}, genai.RoleModel),
					},
				},
			},
		},
	}
	sb := &fakeSandbox{}
	provider := &LLMProvider{
		generator:     gen,
		ChatModel:     DefaultChatModel,
		ThinkingLevel: DefaultThinkingLevel,
		MaxAgentSteps: 5,
		Sandbox:       sb,
	}

	got := provider.GenerateResponse(nil, nil, nil, "", "what day is it?", true)
	if got.Text != "Today is Sunday!" {
		t.Fatalf("text = %q, want %q (thoughts must not leak into text)", got.Text, "Today is Sunday!")
	}
	if !strings.Contains(got.Trace, "I should check the date first.") {
		t.Errorf("trace missing step 1 thought: %q", got.Trace)
	}
	if !strings.Contains(got.Trace, `tool run_command(cmd="date")`) {
		t.Errorf("trace missing tool call: %q", got.Trace)
	}
	if len(sb.logs) < 4 {
		t.Errorf("expected sandbox container log events, got %d: %#v", len(sb.logs), sb.logs)
	}
	if gen.configs[0].ThinkingConfig == nil || !gen.configs[0].ThinkingConfig.IncludeThoughts {
		t.Errorf("expected IncludeThoughts=true, got %#v", gen.configs[0].ThinkingConfig)
	}
}
