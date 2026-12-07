package models

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type SignalClient struct {
	BaseURL     string
	PhoneNumber string
	TargetGroup string
	Logger      *log.Logger
	HTTPClient  *http.Client

	mu     sync.Mutex
	wsConn *websocket.Conn
}

func NewSignalClient(baseURL, phoneNumber, targetGroup string, logger *log.Logger) *SignalClient {
	return &SignalClient{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		PhoneNumber: phoneNumber,
		TargetGroup: targetGroup,
		Logger:      logger,
		HTTPClient:  &http.Client{Timeout: 45 * time.Second},
	}
}

func (c *SignalClient) SendMessage(text, groupId string) (string, error) {
	return c.SendMessageWithAttachments(text, groupId, nil)
}

func (c *SignalClient) SendMessageWithAttachments(text, groupId string, attachments []OutgoingAttachment) (string, error) {
	body := map[string]any{
		"message":    text,
		"number":     c.PhoneNumber,
		"recipients": []string{groupId},
	}

	if len(attachments) > 0 {
		encoded := make([]string, 0, len(attachments))
		for _, att := range attachments {
			if len(att.Data) == 0 {
				continue
			}
			encoded = append(encoded, FormatBase64Attachment(att))
		}
		if len(encoded) > 0 {
			body["base64_attachments"] = encoded
		}
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("marshal body: %w", err)
	}

	endpoint := c.BaseURL + "/v2/send"

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	log.Printf("Sending message to %s (chars=%d, attachments=%d)", endpoint, len(text), len(attachments))

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		if msg := strings.TrimSpace(string(errBody)); msg != "" {
			return "", fmt.Errorf("send failed: %s: %s", resp.Status, msg)
		}
		return "", fmt.Errorf("send failed: %s", resp.Status)
	}

	var result struct {
		Timestamp string `json:"timestamp"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		log.Printf("failed to decode send response: %v", err)
		return "", nil
	}

	return result.Timestamp, nil
}

func FormatBase64Attachment(att OutgoingAttachment) string {
	mimeType := DetectAttachmentMIME(att.Filename, att.ContentType, att.Data)
	encoded := base64.StdEncoding.EncodeToString(att.Data)
	filename := sanitizeAttachmentFilename(att.Filename)
	if filename != "" {
		return fmt.Sprintf("data:%s;filename=%s;base64,%s", mimeType, filename, encoded)
	}
	return fmt.Sprintf("data:%s;base64,%s", mimeType, encoded)
}

func DetectAttachmentMIME(filename, explicitType string, data []byte) string {
	if clean := stripMIMEParams(explicitType); clean != "" {
		return clean
	}
	if ext := strings.ToLower(path.Ext(strings.TrimSpace(filename))); ext != "" {
		if byExt := stripMIMEParams(mime.TypeByExtension(ext)); byExt != "" {
			return byExt
		}
	}
	if len(data) > 0 {
		if detected := stripMIMEParams(http.DetectContentType(data)); detected != "" {
			return detected
		}
	}
	return "application/octet-stream"
}

func stripMIMEParams(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if idx := strings.Index(raw, ";"); idx != -1 {
		raw = strings.TrimSpace(raw[:idx])
	}
	return raw
}

func sanitizeAttachmentFilename(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	base := path.Base(strings.ReplaceAll(raw, "\\", "/"))
	if base == "." || base == "/" {
		return ""
	}
	var b strings.Builder
	for _, r := range base {
		if r == ';' || r == ',' || r < 32 {
			b.WriteRune('_')
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func (c *SignalClient) GetAttachment(id string) ([]byte, error) {
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("attachment id is empty")
	}

	endpoint := c.BaseURL + "/v1/attachments/" + url.PathEscape(id)
	resp, err := c.HTTPClient.Get(endpoint)
	if err != nil {
		return nil, fmt.Errorf("get attachment: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("get attachment failed: %s", resp.Status)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read attachment: %w", err)
	}
	return data, nil
}
