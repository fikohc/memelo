package audd

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	auddsdk "github.com/AudDMusic/audd-go"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/conf"
)

// fakeAudio is S3-backed audio with a fixed presigned URL.
type fakeAudio struct{ temp.Data }

func (fakeAudio) IsGsSupported() bool                       { return false }
func (fakeAudio) GetS3Path(context.Context) (string, error) { return "jobs/x/a.mp3", nil }
func (fakeAudio) GetS3Url(context.Context) (string, error)  { return "s3://tmp/jobs/x/a.mp3", nil }
func (fakeAudio) GetPresignedUrl(context.Context) (string, error) {
	return "https://s3.test/a.mp3?sig=1", nil
}

// roundTrip answers every request with body and records the request form.
type roundTrip struct {
	body string
	form url.Values
}

func (rt *roundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.ParseMultipartForm(1 << 20); err != nil {
		if err := req.ParseForm(); err != nil {
			return nil, err
		}
	}
	rt.form = req.Form
	if req.MultipartForm != nil {
		rt.form = req.MultipartForm.Value
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(rt.body)),
		Request:    req,
	}, nil
}

func newTestRecognizer(body string) (*AuddRecognizer, *roundTrip) {
	rt := &roundTrip{body: body}
	r := newAuddRecognizer(
		&conf.AuddConfig{ApiToken: "token", Return: "spotify"},
		auddsdk.WithHTTPClient(&http.Client{Transport: rt}),
		auddsdk.WithMaxAttempts(1),
	)
	return r, rt
}

func TestRecognize_Match(t *testing.T) {
	r, rt := newTestRecognizer(`{"status":"success","result":{"artist":"Imagine Dragons","title":"Warriors","album":"Warriors","song_link":"https://lis.tn/Warriors","timecode":"00:10"}}`)

	got, err := r.Recognize(context.Background(), fakeAudio{temp.DataBytes(nil)})
	if err != nil {
		t.Fatalf("Recognize: %v", err)
	}
	if got == nil || got.Name() != "Imagine Dragons - Warriors" || got.SongLink != "https://lis.tn/Warriors" {
		t.Fatalf("got %+v", got)
	}
	if u := firstValue(rt.form, "url"); u != "https://s3.test/a.mp3?sig=1" {
		t.Fatalf("url sent = %q", u)
	}
	if v := firstValue(rt.form, "return"); v != "spotify" {
		t.Fatalf("return sent = %q", v)
	}
}

func TestRecognize_NoMatch(t *testing.T) {
	r, _ := newTestRecognizer(`{"status":"success","result":null}`)

	got, err := r.Recognize(context.Background(), fakeAudio{temp.DataBytes(nil)})
	if err != nil || got != nil {
		t.Fatalf("got %+v, %v; want nil, nil", got, err)
	}
}

func TestRecognize_Error(t *testing.T) {
	r, _ := newTestRecognizer(`{"status":"error","error":{"error_code":900,"error_message":"Recognition failed: authorization failed: wrong api_token."}}`)

	if _, err := r.Recognize(context.Background(), fakeAudio{temp.DataBytes(nil)}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestEnabled(t *testing.T) {
	if newAuddRecognizer(&conf.AuddConfig{}).Enabled() {
		t.Fatal("enabled without a token")
	}
	if newAuddRecognizer(nil).Enabled() {
		t.Fatal("enabled without config")
	}
	if r, _ := newTestRecognizer(`{}`); !r.Enabled() {
		t.Fatal("disabled with a token")
	}
}

func firstValue(form url.Values, key string) string {
	if v := form[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}
