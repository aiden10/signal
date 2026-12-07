package models

import (
    "encoding/json"
    "io"
    "log"
    "net/http"
    "net/http/httptest"
    "testing"
)

func TestSignalClientSendMessageReturnsTimestamp(t *testing.T) {
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.URL.Path != "/v2/send" {
            t.Errorf("path = %q, want %q", r.URL.Path, "/v2/send")
        }

        var body struct {
            Message    string   `json:"message"`
            Number     string   `json:"number"`
            Recipients []string `json:"recipients"`
        }
        if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
            t.Errorf("failed to decode body: %v", err)
        }
        if body.Message != "hello" || body.Number != "+15550001111" || len(body.Recipients) != 1 {
            t.Errorf("body = %#v", body)
        }

        w.WriteHeader(http.StatusCreated)
        _ = json.NewEncoder(w).Encode(map[string]string{"timestamp": "12345"})
    }))
    defer server.Close()

    client := NewSignalClient(server.URL, "+15550001111", "", log.New(io.Discard, "", 0))
    timestamp, err := client.SendMessage("hello", "group")
    if err != nil {
        t.Fatalf("SendMessage failed: %v", err)
    }
    if timestamp != "12345" {
        t.Errorf("timestamp = %q, want %q", timestamp, "12345")
    }
}

func TestSignalClientGetAttachment(t *testing.T) {
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.URL.Path != "/v1/attachments/image.jpg" {
            t.Errorf("path = %q, want %q", r.URL.Path, "/v1/attachments/image.jpg")
        }
        _, _ = w.Write([]byte("image bytes"))
    }))
    defer server.Close()

    client := NewSignalClient(server.URL, "+15550001111", "", log.New(io.Discard, "", 0))
    data, err := client.GetAttachment("image.jpg")
    if err != nil {
        t.Fatalf("GetAttachment failed: %v", err)
    }
    if string(data) != "image bytes" {
        t.Errorf("data = %q, want %q", string(data), "image bytes")
    }
}

func TestFormatBase64Attachment(t *testing.T) {
    got := FormatBase64Attachment(OutgoingAttachment{
        Filename: "/workspace/output/chart.png",
        Data:     []byte("abc"),
    })
    want := "data:image/png;filename=chart.png;base64,YWJj"
    if got != want {
        t.Errorf("FormatBase64Attachment() = %q, want %q", got, want)
    }
}

func TestSignalClientSendMessageWithAttachments(t *testing.T) {
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        var body struct {
            Message           string   `json:"message"`
            Number            string   `json:"number"`
            Recipients        []string `json:"recipients"`
            Base64Attachments []string `json:"base64_attachments"`
        }
        if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
            t.Errorf("failed to decode body: %v", err)
        }
        if len(body.Base64Attachments) != 1 {
            t.Fatalf("base64_attachments = %d, want 1", len(body.Base64Attachments))
        }
        want := "data:image/png;filename=plot.png;base64,YWJj"
        if body.Base64Attachments[0] != want {
            t.Errorf("attachment = %q, want %q", body.Base64Attachments[0], want)
        }

        w.WriteHeader(http.StatusCreated)
        _ = json.NewEncoder(w).Encode(map[string]string{"timestamp": "99999"})
    }))
    defer server.Close()

    client := NewSignalClient(server.URL, "+15550001111", "", log.New(io.Discard, "", 0))
    timestamp, err := client.SendMessageWithAttachments("here is the chart", "group", []OutgoingAttachment{
        {Filename: "plot.png", Data: []byte("abc")},
    })
    if err != nil {
        t.Fatalf("SendMessageWithAttachments failed: %v", err)
    }
    if timestamp != "99999" {
        t.Errorf("timestamp = %q, want %q", timestamp, "99999")
    }
}
