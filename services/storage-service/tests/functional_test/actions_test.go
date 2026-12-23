package functional_test //nolint

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/fikohc/memelo/storage-service/api"
	"github.com/fikohc/memelo/storage-service/entity"
)

// testActionWindow is the ActionMaxInFlight of the test server.
const testActionWindow = 2

func actionCall(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, testAddr+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func startAction(t *testing.T, name, body string) string {
	t.Helper()
	code, out := actionCall(t, http.MethodPost, "/actions/"+name, body)
	if code != http.StatusAccepted {
		t.Fatalf("start %s: %d %s", name, code, out)
	}
	var r api.ActionStartResponse
	if err := json.Unmarshal(out, &r); err != nil || r.JobId == "" {
		t.Fatalf("start %s: %s (%v)", name, out, err)
	}
	return r.JobId
}

// waitForAction polls an action job until it is finished; maxUnfinished is
// the most unfinished children seen meanwhile.
func waitForAction(t *testing.T, id string) (st api.ActionStatusResponse, maxUnfinished int) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		code, out := actionCall(t, http.MethodGet, "/actions/jobs/"+id, "")
		if code != http.StatusOK {
			t.Fatalf("status: %d %s", code, out)
		}
		st = api.ActionStatusResponse{}
		if err := json.Unmarshal(out, &st); err != nil {
			t.Fatalf("status: %s (%v)", out, err)
		}
		maxUnfinished = max(maxUnfinished, st.Children.Unfinished)
		if entity.JobStatus(st.Status).Terminal() {
			return st, maxUnfinished
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("action job %s did not finish: %+v", id, st)
	return st, maxUnfinished
}

func TestAction_ComputeTags_TagsEveryImageWithinWindow(t *testing.T) {
	resetState(t)
	acctA, acctB := accountID("ac001"), accountID("ac002")
	var images []string
	for i := range 3 {
		images = append(images, createImage(t, acctA, minimalJPEG(i+1)))
	}
	images = append(images, createImage(t, acctB, minimalJPEG(9)))
	video := createVideo(t, acctA, minimalMP4(t, 1))
	// An edited meme is tagged too and keeps its edit.
	editCaption(t, acctA, images[0], "mine")

	createTag(t, "cat", "", nil)
	testTagger.SetScores(map[string]float64{"cat": 0.9})

	st, maxUnfinished := waitForAction(t, startAction(t, "compute-tags", ""))
	if st.Status != string(entity.JobStatusDone) || st.Action != "compute-tags" {
		t.Fatalf("status = %+v", st)
	}
	if st.Listed != 4 || st.Children.Total != 4 || st.Children.Done != 4 || !st.Exhausted {
		t.Fatalf("children = %+v, listed %d: want the 4 images done", st.Children, st.Listed)
	}
	if maxUnfinished > testActionWindow {
		t.Errorf("unfinished children reached %d, window is %d", maxUnfinished, testActionWindow)
	}
	for i, id := range images {
		acct := acctA
		if i == 3 {
			acct = acctB
		}
		if tags := memeTags(t, acct, id); !slices.Equal(tags, []string{"cat"}) {
			t.Errorf("image %s tags = %v, want [cat]", id, tags)
		}
	}
	if tags := memeTags(t, acctA, video); len(tags) != 0 {
		t.Errorf("video tags = %v, want none", tags)
	}
	if doc := memeDoc(t, acctA, images[0]); !doc.Edited || doc.ResultData == nil || doc.ResultData.Caption != "mine" {
		t.Errorf("the edited meme lost its edit")
	}
}

func TestAction_ComputeTags_Filters(t *testing.T) {
	resetState(t)
	acctA, acctB := accountID("ac003"), accountID("ac004")
	createTag(t, "cat", "", nil)
	createTag(t, "dog", "", nil)

	testTagger.SetScores(map[string]float64{"dog": 0.9})
	tagged := createImage(t, acctA, minimalJPEG(1))
	testTagger.SetScores(nil)
	untagged := createImage(t, acctA, minimalJPEG(2))
	other := createImage(t, acctB, minimalJPEG(3))

	testTagger.SetScores(map[string]float64{"cat": 0.9})
	st, _ := waitForAction(t, startAction(t, "compute-tags", `{"account_id":"`+acctA+`","only_untagged":true}`))
	if st.Status != string(entity.JobStatusDone) || st.Children.Total != 1 {
		t.Fatalf("status = %+v, want one child: the untagged meme of account A", st)
	}
	if tags := memeTags(t, acctA, untagged); !slices.Equal(tags, []string{"cat"}) {
		t.Errorf("untagged meme tags = %v, want [cat]", tags)
	}
	if tags := memeTags(t, acctA, tagged); !slices.Equal(tags, []string{"dog"}) {
		t.Errorf("tagged meme tags = %v, want its [dog] kept", tags)
	}
	if tags := memeTags(t, acctB, other); len(tags) != 0 {
		t.Errorf("other account's meme tags = %v, want none", tags)
	}
}

func TestAction_NothingToDo_Done(t *testing.T) {
	resetState(t)
	st, _ := waitForAction(t, startAction(t, "compute-tags", "{}"))
	if st.Status != string(entity.JobStatusDone) || st.Children.Total != 0 {
		t.Fatalf("status = %+v, want done with no children", st)
	}
}

func TestAction_BadRequests(t *testing.T) {
	resetState(t)
	cases := []struct {
		name, method, path, body string
		code                     int
	}{
		{"unknown action", http.MethodPost, "/actions/nope", "{}", http.StatusNotFound},
		{"body not JSON", http.MethodPost, "/actions/compute-tags", "{", http.StatusBadRequest},
		{"bad params", http.MethodPost, "/actions/compute-tags", `{"account_id":"x"}`, http.StatusBadRequest},
		{"unknown job", http.MethodGet, "/actions/jobs/" + accountID("ac0ff"), "", http.StatusNotFound},
		{"bad job id", http.MethodGet, "/actions/jobs/x", "", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code, out := actionCall(t, tc.method, tc.path, tc.body); code != tc.code {
				t.Fatalf("code = %d (%s), want %d", code, out, tc.code)
			}
		})
	}

	testTagger.SetEnabled(false)
	if code, out := actionCall(t, http.MethodPost, "/actions/compute-tags", "{}"); code != http.StatusBadRequest {
		t.Fatalf("tagging off: code = %d (%s), want 400", code, out)
	}

	code, out := actionCall(t, http.MethodGet, "/actions", "")
	var list api.ActionListResponse
	if code != http.StatusOK || json.Unmarshal(out, &list) != nil || !slices.Contains(list.Actions, "compute-tags") {
		t.Fatalf("list = %d %s", code, out)
	}
}
