package sms

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const defaultBaseURL = "https://messaging-service.co.tz"

// Client sends messages through the NextSMS single-text endpoint.
type Client struct {
	token    string
	senderID string
	baseURL  string
	http     *http.Client
}

func NewClient(token, senderID, baseURL string) *Client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	return &Client{
		token:    token,
		senderID: senderID,
		baseURL:  strings.TrimRight(baseURL, "/"),
		http:     &http.Client{Timeout: 20 * time.Second},
	}
}

func (c *Client) Enabled() bool {
	return c != nil && c.token != "" && c.senderID != ""
}

// Send delivers one message and returns the provider's raw response body.
func (c *Client) Send(to, text, reference string) (string, error) {
	if !c.Enabled() {
		return "", errors.New("sms is not configured")
	}
	payload := map[string]interface{}{"from": c.senderID, "to": []string{to}, "text": text}
	if reference = sanitizeReference(reference); reference != "" {
		payload["reference"] = reference
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	request, err := http.NewRequest(http.MethodPost, c.baseURL+"/api/sms/v2/text/single", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return "", fmt.Errorf("send sms: %w", err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return string(raw), fmt.Errorf("provider returned status %d", response.StatusCode)
	}
	return string(raw), nil
}

var referenceUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// sanitizeReference fits the provider's 50 character, no-spaces rule.
func sanitizeReference(value string) string {
	value = referenceUnsafe.ReplaceAllString(value, "-")
	if len(value) > 50 {
		value = value[:50]
	}
	return value
}

// NormalizePhone converts common Tanzanian formats to 255XXXXXXXXX.
func NormalizePhone(value string) (string, bool) {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, value)
	switch {
	case strings.HasPrefix(digits, "255") && len(digits) == 12:
	case strings.HasPrefix(digits, "0") && len(digits) == 10:
		digits = "255" + digits[1:]
	case len(digits) == 9:
		digits = "255" + digits
	default:
		return "", false
	}
	return digits, true
}
