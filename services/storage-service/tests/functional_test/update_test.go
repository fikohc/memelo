package functional_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
)

func fetchURL(t *testing.T, url string) []byte {
	t.Helper()
	resp, err := http.Get(url) //nolint:noctx
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: expected 200, got %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body %s: %v", url, err)
	}
	return data
}

// TestUpdateMemeTextField verifies that updating a single LLM-extracted text
// field persists the new value, recomputes OcrResult, and does not trigger LLM
// re-extraction.
func TestUpdateMemeTextField(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("ab001")

	createResp, err := c.CreateMemeFromBytes(ctx, acct, minimalJPEG(1))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	id := createResp.GetResult().GetId()

	testMockEx.Reset()

	newText := "hello updated world"
	updateResp, err := c.UpdateMeme(ctx, &v1.UpdateMemeRequest{
		AccountIds:   []string{acct},
		Id:           id,
		OnScreenText: &newText,
	})
	if err != nil {
		t.Fatalf("update meme: %v", err)
	}

	result := updateResp.GetResult()
	if got := result.GetOnScreenText(); got != newText {
		t.Errorf("OnScreenText: got %q, want %q", got, newText)
	}
	if ocr := result.GetOcrResult(); !strings.Contains(ocr, newText) {
		t.Errorf("OcrResult %q does not contain updated text %q", ocr, newText)
	}
	if n := testMockEx.CallCount(); n != 0 {
		t.Errorf("LLM extractor must not be called during text-only update, got %d calls", n)
	}
}
