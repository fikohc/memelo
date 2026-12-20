package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/fikohc/memelo/storage-service/ocr"
)

// maxErrorBody caps the part of an error response kept in the error.
const maxErrorBody = 2048

// PostJSON posts body as JSON and decodes a 2xx response into out. A status
// retrying can't fix (bad request, unknown model) wraps ocr.ErrNoTags; any
// other failure (rate limit, server error, auth or credit problems, network)
// is retried by the job.
func PostJSON(ctx context.Context, client *http.Client, url string, headers map[string]string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("post decisions: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		err := fmt.Errorf("decisions answered %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
		if !Retryable(resp.StatusCode) {
			return fmt.Errorf("%w: %w", ocr.ErrNoTags, err)
		}
		return err
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode decisions response: %w", err)
	}
	return nil
}

// Retryable tells whether a failed request may succeed when sent again.
// A bad request or an unknown model won't; a rate limit, a server error, or
// a key without permission or credits may, once fixed.
func Retryable(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return false
	}
	return true
}
