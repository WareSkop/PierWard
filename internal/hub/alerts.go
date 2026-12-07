package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"pierward/internal/logging"
)

// AlertEvent represents a notification emitted on backup failures or critical system events.
type AlertEvent struct {
	Title     string         `json:"title"`
	Severity  string         `json:"severity"` // info | warning | critical
	Message   string         `json:"message"`
	StackName string         `json:"stack_name,omitempty"`
	AgentID   string         `json:"agent_id,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
	Timestamp string         `json:"timestamp"`
}

// SendAlert delivers ev to the configured notification channel (webhook, ntfy, discord).
func SendAlert(ctx context.Context, ch NotificationChannelRecord, bearerOrSecret string, ev AlertEvent) error {
	if strings.TrimSpace(ch.Endpoint) == "" {
		return errors.New("notification endpoint is empty")
	}
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	ev.Message = logging.RedactString(ev.Message)

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var (
		body        []byte
		contentType = "application/json"
		err         error
	)

	switch strings.ToLower(strings.TrimSpace(ch.Type)) {
	case "webhook":
		body, err = json.Marshal(ev)
	case "discord":
		payload := map[string]any{
			"content": fmt.Sprintf("**[%s] %s**\n%s", strings.ToUpper(ev.Severity), ev.Title, ev.Message),
		}
		body, err = json.Marshal(payload)
	case "ntfy":
		contentType = "text/plain; charset=utf-8"
		body = []byte(ev.Message)
	default:
		return fmt.Errorf("unsupported notification channel type %q", ch.Type)
	}
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(runCtx, http.MethodPost, ch.Endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build alert request: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	if strings.EqualFold(ch.Type, "ntfy") {
		req.Header.Set("Title", ev.Title)
		if ev.Severity == "critical" {
			req.Header.Set("Priority", "urgent")
		}
	}
	if strings.TrimSpace(bearerOrSecret) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearerOrSecret))
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send alert: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		respText, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("alert endpoint returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respText)))
	}
	return nil
}
