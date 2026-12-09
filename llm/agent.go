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

const sandboxSystemInstructions = `You have access to a persistent Debian Linux Docker sandbox container with outbound internet access.
Your persistent working directory is /workspace. Installed tools include bash, python3 (with Playwright + headless Chromium, Pillow, and matplotlib), curl, wget, git, jq, rg, sqlite3, and standard GNU utilities.
When launching Chromium via Playwright in Docker, pass args=["--disable-dev-shm-usage"] if needed for memory efficiency.
Use your sandbox tools whenever running code, fetching live web data/APIs, browsing/screenshotting pages with Playwright, inspecting or editing files, generating charts/images, doing calculations, or executing shell commands will help answer the user's request.
To send an image, chart, document, or any other file from the sandbox to the Signal chat, save it in /workspace and call send_file with its path. Attached files are delivered along with your final Signal message.`

const memorySystemInstructions = `You have access to the chat's message history search tools (search_messages, get_messages_around) and a persistent group memory file (read_memory, update_memory).
- Whenever someone asks about or references past conversations not in the recent messages, use search_messages (and get_messages_around for surrounding context) to look it up yourself.
- Keep the persistent group memory file organized by person (including phone-number-to-name mappings, nicknames, preferences, jobs/schools, birthdays, inside jokes, and ongoing projects) plus key group facts.
- Proactively call update_memory whenever you learn an important long-term fact about someone in the chat, or when someone asks you to remember/forget something. Do not save trivial one-off chatter.`

const generalAgentGuidelines = `If the user is just chatting casually and does not need tools, reply directly without calling tools.
Be mindful of disk space, memory, and command timeouts. Keep your final reply concise and suitable for a Signal message.`

func (p *LLMProvider) agentToolDeclarations() []*genai.Tool {
	var decls []*genai.FunctionDeclaration

	if p.Sandbox != nil {
		decls = append(decls,
			&genai.FunctionDeclaration{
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
			&genai.FunctionDeclaration{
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
			&genai.FunctionDeclaration{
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
			&genai.FunctionDeclaration{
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
			&genai.FunctionDeclaration{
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
			&genai.FunctionDeclaration{
				Name:        "sandbox_status",
				Description: "Check the sandbox container's status, disk usage, memory limit, and CPU limit.",
				Parameters: &genai.Schema{
					Type:       genai.TypeObject,
					Properties: map[string]*genai.Schema{},
				},
			},
		)
	}

	if p.Memory != nil {
		decls = append(decls,
			&genai.FunctionDeclaration{
				Name:        "search_messages",
				Description: "Search previous messages in this Signal group chat by keyword(s) and/or author. Returns matching message IDs, timestamps, authors, and text.",
				Parameters: &genai.Schema{
					Type: genai.TypeObject,
					Properties: map[string]*genai.Schema{
						"query": {
							Type:        genai.TypeString,
							Description: "Space-separated keywords to match (case-insensitive, all terms must appear). Leave empty to list recent messages by an author.",
						},
						"author": {
							Type:        genai.TypeString,
							Description: "Optional author filter (phone number or partial name/number, case-insensitive).",
						},
						"limit": {
							Type:        genai.TypeInteger,
							Description: "Optional maximum results to return (default 20, max 50).",
						},
					},
				},
			},
			&genai.FunctionDeclaration{
				Name:        "get_messages_around",
				Description: "Read messages immediately before and after a specific message ID found via search_messages to see the surrounding conversation.",
				Parameters: &genai.Schema{
					Type: genai.TypeObject,
					Properties: map[string]*genai.Schema{
						"message_id": {
							Type:        genai.TypeInteger,
							Description: "The numeric message ID to center around.",
						},
						"before": {
							Type:        genai.TypeInteger,
							Description: "Number of messages before message_id (default 5, max 25).",
						},
						"after": {
							Type:        genai.TypeInteger,
							Description: "Number of messages after message_id (default 5, max 25).",
						},
					},
					Required: []string{"message_id"},
				},
			},
			&genai.FunctionDeclaration{
				Name:        "read_memory",
				Description: "Read the full persistent group memory document containing important facts about everyone in this chat.",
				Parameters: &genai.Schema{
					Type:       genai.TypeObject,
					Properties: map[string]*genai.Schema{},
				},
			},
			&genai.FunctionDeclaration{
				Name:        "update_memory",
				Description: "Update the persistent group memory document (stored safely outside the sandbox). Use mode='append' to add new facts or mode='replace' to rewrite/reorganize/remove outdated facts.",
				Parameters: &genai.Schema{
					Type: genai.TypeObject,
					Properties: map[string]*genai.Schema{
						"content": {
							Type:        genai.TypeString,
							Description: "The text to append or the full updated memory content.",
						},
						"mode": {
							Type:        genai.TypeString,
							Description: "'append' (default) to add to the end, or 'replace' to overwrite the entire memory file cleanly.",
						},
					},
					Required: []string{"content"},
				},
			},
		)
	}

	if len(decls) == 0 {
		return nil
	}
	return []*genai.Tool{{FunctionDeclarations: decls}}
}

func (p *LLMProvider) buildAgentSystemPrompt(basePrompt, groupMemory string) string {
	var sections []string
	if base := strings.TrimSpace(basePrompt); base != "" {
		sections = append(sections, base)
	}
	if p.Sandbox != nil {
		sections = append(sections, sandboxSystemInstructions)
	}
	if p.Memory != nil {
		sections = append(sections, memorySystemInstructions)
	}
	sections = append(sections, generalAgentGuidelines)
	if mem := strings.TrimSpace(groupMemory); mem != "" {
		sections = append(sections, "Current persistent group memory:\n"+mem)
	}
	return strings.Join(sections, "\n\n")
}

func (p *LLMProvider) runAgentLoop(ctx context.Context, groupId, systemPrompt, groupMemory, prompt string, images []models.Image) (models.Response, error) {
	runStart := time.Now()
	contents := []*genai.Content{buildUserContent(prompt, images)}
	fullSystemPrompt := p.buildAgentSystemPrompt(systemPrompt, groupMemory)

	cfg := &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText(fullSystemPrompt, genai.RoleUser),
		ThinkingConfig:    p.thinkingConfig(),
		Tools:             p.agentToolDeclarations(),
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
		p.recordUsage(resp)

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
			result := p.executeToolCall(ctx, groupId, call, &queuedAttachments, &totalAttachmentBytes)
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
	p.recordUsage(resp)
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

func (p *LLMProvider) executeToolCall(
	ctx context.Context,
	groupId string,
	call *genai.FunctionCall,
	queuedAttachments *[]models.OutgoingAttachment,
	totalAttachmentBytes *int,
) map[string]any {
	switch call.Name {
	case "search_messages":
		if p.Memory == nil {
			return map[string]any{"error": "message history store is not configured"}
		}
		query := stringArg(call.Args, "query")
		author := stringArg(call.Args, "author")
		limit := intArg(call.Args, "limit")
		if limit <= 0 {
			limit = 20
		}

		matches, err := p.Memory.SearchMessages(groupId, query, author, limit)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		if len(matches) == 0 {
			return map[string]any{"output": "No matching messages found."}
		}
		return map[string]any{"output": formatStoredMessages(matches)}

	case "get_messages_around":
		if p.Memory == nil {
			return map[string]any{"error": "message history store is not configured"}
		}
		messageID := intArg(call.Args, "message_id")
		if messageID <= 0 {
			return map[string]any{"error": "message_id must be a positive integer"}
		}
		before := intArg(call.Args, "before")
		if _, hasBefore := call.Args["before"]; !hasBefore {
			before = 5
		}
		after := intArg(call.Args, "after")
		if _, hasAfter := call.Args["after"]; !hasAfter {
			after = 5
		}

		msgs, err := p.Memory.GetMessagesAround(groupId, messageID, before, after)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		if len(msgs) == 0 {
			return map[string]any{"output": "No messages found around that ID."}
		}
		return map[string]any{"output": formatStoredMessages(msgs)}

	case "read_memory":
		if p.Memory == nil {
			return map[string]any{"error": "group memory is not configured"}
		}
		content, err := p.Memory.GetGroupMemory(groupId)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		if strings.TrimSpace(content) == "" {
			return map[string]any{"output": "(Group memory is currently empty.)"}
		}
		return map[string]any{"output": content}

	case "update_memory":
		if p.Memory == nil {
			return map[string]any{"error": "group memory is not configured"}
		}
		content := strings.TrimSpace(stringArg(call.Args, "content"))
		mode := strings.ToLower(strings.TrimSpace(stringArg(call.Args, "mode")))
		if mode == "" {
			mode = "append"
		}

		switch mode {
		case "append":
			if content == "" {
				return map[string]any{"error": "content cannot be empty when appending"}
			}
			existing, err := p.Memory.GetGroupMemory(groupId)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			if len(existing)+len(content)+1 > maxStoredMemoryBytes {
				return map[string]any{
					"error": fmt.Sprintf("appending would exceed the %d byte memory limit; call read_memory and update_memory with mode='replace' to condense older notes", maxStoredMemoryBytes),
				}
			}
			updated, err := p.Memory.AppendGroupMemory(groupId, content)
			if err != nil {
				return map[string]any{"error": err.Error()}
			}
			return map[string]any{"output": fmt.Sprintf("Appended to group memory (total %d bytes).", len(updated))}

		case "replace":
			if len(content) > maxStoredMemoryBytes {
				return map[string]any{"error": fmt.Sprintf("memory content exceeds %d byte limit", maxStoredMemoryBytes)}
			}
			if err := p.Memory.SetGroupMemory(groupId, content); err != nil {
				return map[string]any{"error": err.Error()}
			}
			return map[string]any{"output": fmt.Sprintf("Replaced group memory (total %d bytes).", len(content))}

		default:
			return map[string]any{"error": fmt.Sprintf("invalid mode %q: expected 'append' or 'replace'", mode)}
		}

	case "run_command":
		if p.Sandbox == nil {
			return map[string]any{"error": "sandbox is not configured"}
		}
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
		if p.Sandbox == nil {
			return map[string]any{"error": "sandbox is not configured"}
		}
		filePath := stringArg(call.Args, "path")
		maxBytes := intArg(call.Args, "max_bytes")

		content, err := p.Sandbox.ReadFile(ctx, filePath, maxBytes)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"output": content}

	case "write_file":
		if p.Sandbox == nil {
			return map[string]any{"error": "sandbox is not configured"}
		}
		filePath := stringArg(call.Args, "path")
		content := stringArg(call.Args, "content")
		appendMode := boolArg(call.Args, "append")

		if err := p.Sandbox.WriteFile(ctx, filePath, content, appendMode); err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"output": fmt.Sprintf("wrote %d bytes to %s", len(content), filePath)}

	case "list_files":
		if p.Sandbox == nil {
			return map[string]any{"error": "sandbox is not configured"}
		}
		dirPath := stringArg(call.Args, "path")

		listing, err := p.Sandbox.ListFiles(ctx, dirPath)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"output": listing}

	case "send_file":
		if p.Sandbox == nil {
			return map[string]any{"error": "sandbox is not configured"}
		}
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
		if p.Sandbox == nil {
			return map[string]any{"error": "sandbox is not configured"}
		}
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

func formatStoredMessages(msgs []models.StoredMessage) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(fmt.Sprintf("[#%d | %s] %s: %s\n", m.ID, m.CreatedAt, m.Author, m.Text))
	}
	return strings.TrimSpace(b.String())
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
	case "search_messages":
		return fmt.Sprintf("query=%q author=%q limit=%d", stringArg(args, "query"), stringArg(args, "author"), intArg(args, "limit"))
	case "get_messages_around":
		return fmt.Sprintf("id=%d before=%d after=%d", intArg(args, "message_id"), intArg(args, "before"), intArg(args, "after"))
	case "update_memory":
		mode := stringArg(args, "mode")
		if mode == "" {
			mode = "append"
		}
		return fmt.Sprintf("mode=%q bytes=%d", mode, len(stringArg(args, "content")))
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
