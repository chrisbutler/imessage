package bluebubbles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var apiHTTPClient = &http.Client{Timeout: 45 * time.Second}
var mediaHTTPClient = &http.Client{Timeout: 3 * time.Minute}

func (bb *blueBubbles) requestContext() context.Context {
	if bb.ctx != nil {
		return bb.ctx
	}
	return context.Background()
}
func (bb *blueBubbles) client(media bool) *http.Client {
	if media {
		if bb.mediaClient != nil {
			return bb.mediaClient
		}
		return mediaHTTPClient
	}
	if bb.httpClient != nil {
		return bb.httpClient
	}
	return apiHTTPClient
}

// net/http and websocket errors can include the password-bearing request URL.
func safeTransportError(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return fmt.Errorf("BlueBubbles %s request failed: %w", u.Op, u.Err)
	}
	return err
}
func (bb *blueBubbles) jsonRequest(method, path string, query map[string]string, body io.Reader, contentType string, target interface{}, media bool) error {
	req, err := http.NewRequestWithContext(bb.requestContext(), method, bb.apiURL(path, query), body)
	if err != nil {
		return errors.New("invalid BlueBubbles request URL")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	response, err := bb.client(media).Do(req)
	if err != nil {
		return safeTransportError(err)
	}
	defer response.Body.Close()
	// Metadata should never consume unbounded memory on a broken response.
	data, err := io.ReadAll(io.LimitReader(response.Body, (32<<20)+1))
	if err != nil {
		return fmt.Errorf("reading BlueBubbles response: %w", err)
	}
	if len(data) > 32<<20 {
		return errors.New("BlueBubbles JSON response exceeds 32 MiB")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		detail := string(data)
		if len(detail) > 1024 {
			detail = detail[:1024]
		}
		if secret := bb.bridge.GetConnectorConfig().BlueBubblesPassword; secret != "" {
			detail = strings.ReplaceAll(detail, secret, "[redacted]")
		}
		return fmt.Errorf("BlueBubbles returned HTTP %d: %s", response.StatusCode, detail)
	}
	var envelope struct {
		Status  int             `json:"status"`
		Message string          `json:"message"`
		Error   json.RawMessage `json:"error"`
	}
	if err = json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("invalid BlueBubbles JSON response: %w", err)
	}
	if (envelope.Status != 0 && (envelope.Status < 200 || envelope.Status >= 300)) || (len(envelope.Error) > 0 && string(envelope.Error) != "null") {
		return fmt.Errorf("BlueBubbles API failure (status %d): %s %s", envelope.Status, envelope.Message, envelope.Error)
	}
	if target == nil {
		return nil
	}
	return json.Unmarshal(data, target)
}
