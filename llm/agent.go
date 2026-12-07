package llm

import (
	"context"
	"fmt"
	"log"
	"path"
	"strings"
	"time"

	"google.golang.org/genai"
	"signal/models"
	"signal/sandbox"
)

const (
	maxAttachmentsPerReply  = 5
	maxTotalAttachmentBytes = 25 * 1024 * 1024
)

const agentSystemInstructions = `You have access to a persistent Debian Linux Docker sandbox container with outbound internet access.
Your persistent working directory is /workspace. Installed tools include bash, python3 (with Pillow and matplotlib), curl, wget, git, jq, rg, sqlite3, and standard GNU utilities.
Use your sandbox tools whenever running code, fetching live web data/APIs, inspecting or editing files, generating charts/images, doing calculations, or executing shell commands will help answer the user's request.
To send an image, chart, document, or any other file from the sandbox to the Signal chat, save it in /workspace and call send_file with its path. Attached files are delivered along with your final Signal message.
If the user is just chatting casually and does not need commands or tools, reply directly without calling tools.
Be mindful of disk space, memory, and command timeouts. Keep your final reply concise and suitable for a Signal message.`

func sandboxToolDeclarations() []*genai.Tool {
	return []*genai.Tool{
		{
			FunctionDeclarations: []*genai.FunctionDeclaration{
				{
					Name:        "run_command",
					Description: "Execute a bash command inside the isolated Docker sandbox container (default working directory /workspace, outbound internet access enabled).",
					Parameters: &genai.Schema{
						Type: genai.TypeObject,
						Properties: map[string]*genai.Schema{
							"command": {
								Type:        genai.TypeString,
								Description: "The bash command to run.",
							},
							"workdir": {
								Type:        genai.TypeString,
								Description: "Optional working directory (relative to /workspace or an absolute path). Defaults to /workspace.",
							},
							"timeout_seconds": {
								Type:        genai.TypeInteger,
								Description: "Optional timeout in seconds (1 to 120, default 30).",
							},
						},
						Required: []string{"command"},
					},
				},
				{
					Name:        "read_file",
					Description: "Read the text contents of a file inside the sandbox container.",
					Parameters: &genai.Schema{
						Type: genai.TypeObject,
						Properties: map[string]*genai.Schema{
							"path": {
								Type:        genai.TypeString,
								Description: "File path relative to /workspace or absolute path.",
							},
							"max_bytes": {
								Type:        genai.TypeInteger,
								Description: "Optional maximum bytes to read (default 32000).",
							},
						},
						Required: []string{"path"},
					},
				},
				{
					Name:        "write_file",
					Description: "Write or append text content to a file inside the sandbox container. Parent directories are created automatically.",
					Parameters: &genai.Schema{
						Type: genai.TypeObject,
						Properties: map[string]*genai.Schema{
							"path": {
								Type:        genai.TypeString,
								Description: "File path relative to /workspace or absolute path.",
							},
							"content": {
								Type:        genai.TypeString,
								Description: "Text content to write.",
							},
							"append": {
								Type:        genai.TypeBoolean,
								Description: "If true, append to the file instead of overwriting it.",
							},
						},
						Required: []string{"path", "content"},
					},
				},
				{
					Name:        "list_files",
					Description: "List files and directories inside a path in the sandbox container.",
					Parameters: &genai.Schema{
						Type: genai.TypeObject,
						Properties: map[string]*genai.Schema{
							"path": {
								Type:        genai.TypeString,
								Description: "Directory path relative to /workspace or absolute path. Defaults to /workspace.",
							},
						},
					},
				},
				{
					Name:        "send_file",
					Description: "Attach an image or file from the sandbox container to be sent in your Signal reply (max 5 files, 25 MB total).",
					Parameters: &genai.Schema{
						Type: genai.TypeObject,
						Properties: map[string]*genai.Schema{
							"path": {
								Type:        genai.TypeString,
								Description: "Path to the file inside the sandbox container (relative to /workspace or absolute).",
							},
							"filename": {
								Type:        genai.TypeString,
								Description: "Optional filename to display in Signal. Defaults to the file's basename.",
							},
						},
						Required: []string{"path"},
					},
				},
				{
					Name:        "sandbox_status",
					Description: "Check the sandbox container's status, disk usage, memory limit, and CPU limit.",
					Parameters: &genai.Schema{
						Type:       genai.TypeObject,
						Properties: map[string]*genai.Schema{},
					},
				},
			},
		},
	}
}

func buildAgentSystemPrompt(basePrompt string) string {
	basePrompt = strings.TrimSpace(basePrompt)
	if basePrompt == "" {
		return agentSystemInstructions
	}
	return basePrompt + "\n\n" + agentSystemInstructions
}

func (p *LLMProvider) runAgentLoop(ctx context.Context, systemPrompt, prompt string, images []models.Image) (models.Response, error) {
	runStart := time.Now()
	contents := []*genai.Content{buildUserContent(prompt, images)}
	fullSystemPrompt := buildAgentSystemPrompt(systemPrompt)

	cfg := &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText(fullSystemPrompt, genai.RoleUser),
		ThinkingConfig:    p.thinkingConfig(),
		Tools:             sandboxToolDeclarations(),
	}

	maxSteps := p.MaxAgentSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxAgentSteps
	}

	var traceLines []string
	recordTrace := func(line string) {
		traceLines = append(traceLines, line)
		log.Printf("[agent] %s", line)
		if p.Sandbox != nil {
			p.Sandbox.LogEvent(ctx, "[agent] "+line)
		}
	}

	var queuedAttachments []models.OutgoingAttachment
	totalAttachmentBytes := 0
	usedTools := false

	for step := 0; step < maxSteps; step++ {
		resp, err := p.generator.GenerateContent(ctx, p.ChatModel, contents, cfg)
		if err != nil {
			recordTrace(fmt.Sprintf("step %d error: %v", step+1, err))
			return models.Response{}, err
		}

		if thoughts := extractThoughts(resp); thoughts != "" {
			recordTrace(fmt.Sprintf("step %d thinking: %s", step+1, compactLogText(thoughts, 500)))
		}

		calls := resp.FunctionCalls()
		if len(calls) == 0 {
			text := strings.TrimSpace(resp.Text())
			if text == "" && len(queuedAttachments) == 0 {
				return models.Response{}, fmt.Errorf("gemini returned an empty response")
			}
			if usedTools || len(traceLines) > 0 {
				recordTrace(fmt.Sprintf("done in %s (steps=%d, attachments=%d)",
					time.Since(runStart).Round(time.Millisecond), step+1, len(queuedAttachments)))
			}
			return models.Response{
				Text:        text,
				Attachments: queuedAttachments,
				Trace:       strings.Join(traceLines, "\n"),
			}, nil
		}

		usedTools = true

		if len(resp.Candidates) > 0 && resp.Candidates[0].Content != nil {
			modelContent := resp.Candidates[0].Content
			if modelContent.Role == "" {
				modelContent.Role = genai.RoleModel
			}
			contents = append(contents, modelContent)
		}

		responseParts := make([]*genai.Part, 0, len(calls))
		for _, call := range calls {
			callStart := time.Now()
			recordTrace(fmt.Sprintf("step %d tool %s(%s)", step+1, call.Name, summarizeToolArgs(call.Name, call.Args)))
			result := p.executeToolCall(ctx, call, &queuedAttachments, &totalAttachmentBytes)
			recordTrace(fmt.Sprintf("step %d tool %s -> %s (%s)",
				step+1, call.Name, summarizeToolResult(result), time.Since(callStart).Round(time.Millisecond)))

			responseParts = append(responseParts, &genai.Part{
				FunctionResponse: &genai.FunctionResponse{
					ID:       call.ID,
					Name:     call.Name,
					Response: result,
				},
			})
		}

		contents = append(contents, genai.NewContentFromParts(responseParts, genai.RoleUser))
	}

	// Max tool steps reached: ask for a final summary without tools.
	recordTrace(fmt.Sprintf("reached max steps (%d), requesting summary", maxSteps))
	contents = append(contents, genai.NewContentFromText(
		"You have reached the maximum number of tool calls for this request. Summarize what you did and any results so far.",
		genai.RoleUser,
	))
	finalCfg := &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText(fullSystemPrompt, genai.RoleUser),
		ThinkingConfig:    p.thinkingConfig(),
	}
	resp, err := p.generator.GenerateContent(ctx, p.ChatModel, contents, finalCfg)
	if err != nil {
		return models.Response{}, err
	}
	if thoughts := extractThoughts(resp); thoughts != "" {
		recordTrace(fmt.Sprintf("summary thinking: %s", compactLogText(thoughts, 500)))
	}
	text := strings.TrimSpace(resp.Text())
	if text == "" && len(queuedAttachments) == 0 {
		text = "Reached the maximum number of agent steps without a final response."
	}
	recordTrace(fmt.Sprintf("done after max steps in %s (attachments=%d)",
		time.Since(runStart).Round(time.Millisecond), len(queuedAttachments)))
	return models.Response{
		Text:        text,
		Attachments: queuedAttachments,
		Trace:       strings.Join(traceLines, "\n"),
	}, nil
}

func extractThoughts(resp *genai.GenerateContentResponse) string {
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
		return ""
	}
	var parts []string
	for _, part := range resp.Candidates[0].Content.Parts {
		if part != nil && part.Thought && strings.TrimSpace(part.Text) != "" {
			parts = append(parts, strings.TrimSpace(part.Text))
		}
	}
	return strings.Join(parts, "\n")
}

func compactLogText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func summarizeToolArgs(name string, args map[string]any) string {
	switch name {
	case "run_command":
		cmd := compactLogText(stringArg(args, "command"), 200)
		if dir := strings.TrimSpace(stringArg(args, "workdir")); dir != "" {
			return fmt.Sprintf("cmd=%q workdir=%q", cmd, dir)
		}
		return fmt.Sprintf("cmd=%q", cmd)
	case "write_file":
		return fmt.Sprintf("path=%q bytes=%d append=%v", stringArg(args, "path"), len(stringArg(args, "content")), boolArg(args, "append"))
	case "read_file":
		return fmt.Sprintf("path=%q", stringArg(args, "path"))
	case "list_files":
		return fmt.Sprintf("path=%q", stringArg(args, "path"))
	case "send_file":
		return fmt.Sprintf("path=%q filename=%q", stringArg(args, "path"), stringArg(args, "filename"))
	default:
		return ""
	}
}

func summarizeToolResult(result map[string]any) string {
	if errMsg, ok := result["error"].(string); ok && errMsg != "" {
		return "error: " + compactLogText(errMsg, 200)
	}
	if exitCode, ok := result["exit_code"].(int); ok {
		timedOut, _ := result["timed_out"].(bool)
		stdout, _ := result["stdout"].(string)
		stderr, _ := result["stderr"].(string)
		summary := fmt.Sprintf("exit=%d", exitCode)
		if timedOut {
			summary += " timed_out=true"
		}
		if strings.TrimSpace(stdout) != "" {
			summary += " stdout=" + fmt.Sprintf("%q", compactLogText(stdout, 180))
		}
		if strings.TrimSpace(stderr) != "" {
			summary += " stderr=" + fmt.Sprintf("%q", compactLogText(stderr, 180))
		}
		return summary
	}
	if output, ok := result["output"].(string); ok {
		return compactLogText(output, 180)
	}
	return "ok"
}

func (p *LLMProvider) executeToolCall(
	ctx context.Context,
	call *genai.FunctionCall,
	queuedAttachments *[]models.OutgoingAttachment,
	totalAttachmentBytes *int,
) map[string]any {
	if p.Sandbox == nil {
		return map[string]any{"error": "sandbox is not configured"}
	}

	switch call.Name {
	case "run_command":
		command := stringArg(call.Args, "command")
		workdir := stringArg(call.Args, "workdir")
		timeoutSeconds := intArg(call.Args, "timeout_seconds")

		res, err := p.Sandbox.RunCommand(ctx, command, workdir, timeoutSeconds)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{
			"stdout":    res.Stdout,
			"stderr":    res.Stderr,
			"exit_code": res.ExitCode,
			"timed_out": res.TimedOut,
		}

	case "read_file":
		filePath := stringArg(call.Args, "path")
		maxBytes := intArg(call.Args, "max_bytes")

		content, err := p.Sandbox.ReadFile(ctx, filePath, maxBytes)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"output": content}

	case "write_file":
		filePath := stringArg(call.Args, "path")
		content := stringArg(call.Args, "content")
		appendMode := boolArg(call.Args, "append")

		if err := p.Sandbox.WriteFile(ctx, filePath, content, appendMode); err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"output": fmt.Sprintf("wrote %d bytes to %s", len(content), filePath)}

	case "list_files":
		dirPath := stringArg(call.Args, "path")

		listing, err := p.Sandbox.ListFiles(ctx, dirPath)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"output": listing}

	case "send_file":
		filePath := stringArg(call.Args, "path")
		displayName := strings.TrimSpace(stringArg(call.Args, "filename"))
		if displayName == "" {
			displayName = path.Base(strings.ReplaceAll(strings.TrimSpace(filePath), "\\", "/"))
		}

		if len(*queuedAttachments) >= maxAttachmentsPerReply {
			return map[string]any{"error": fmt.Sprintf("maximum of %d attachments per reply reached", maxAttachmentsPerReply)}
		}

		remaining := maxTotalAttachmentBytes - *totalAttachmentBytes
		if remaining <= 0 {
			return map[string]any{"error": fmt.Sprintf("total attachment size limit (%d bytes) reached", maxTotalAttachmentBytes)}
		}
		readLimit := remaining
		if readLimit > sandbox.DefaultMaxBinaryBytes {
			readLimit = sandbox.DefaultMaxBinaryBytes
		}

		data, err := p.Sandbox.ReadBinaryFile(ctx, filePath, readLimit)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		if *totalAttachmentBytes+len(data) > maxTotalAttachmentBytes {
			return map[string]any{"error": fmt.Sprintf("attaching %s (%d bytes) exceeds total attachment size limit (%d bytes)", displayName, len(data), maxTotalAttachmentBytes)}
		}

		mimeType := models.DetectAttachmentMIME(displayName, "", data)
		*queuedAttachments = append(*queuedAttachments, models.OutgoingAttachment{
			Filename:    displayName,
			ContentType: mimeType,
			Data:        data,
		})
		*totalAttachmentBytes += len(data)

		return map[string]any{
			"output": fmt.Sprintf("Queued %s (%d bytes, %s) to be delivered with your final Signal reply.", displayName, len(data), mimeType),
		}

	case "sandbox_status":
		status, err := p.Sandbox.Status(ctx)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{
			"container_name": status.ContainerName,
			"running":        status.Running,
			"workspace_dir":  status.WorkspaceDir,
			"disk_used_mb":   status.DiskUsedMB,
			"max_disk_mb":    status.MaxDiskMB,
			"memory_limit":   status.MemoryLimit,
			"cpu_limit":      status.CPULimit,
		}

	default:
		return map[string]any{"error": fmt.Sprintf("unknown tool: %s", call.Name)}
	}
}

func stringArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	if v, ok := args[key].(string); ok {
		return v
	}
	return ""
}

func intArg(args map[string]any, key string) int {
	if args == nil {
		return 0
	}
	switch v := args[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func boolArg(args map[string]any, key string) bool {
	if args == nil {
		return false
	}
	if v, ok := args[key].(bool); ok {
		return v
	}
	return false
}
