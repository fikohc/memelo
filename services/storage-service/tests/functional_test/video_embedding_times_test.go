package functional_test

import (
	"testing"
)

// A video's embeddings carry the time range of their slice and follow the
// slices' order, with video embeddings and with frame embeddings alike.
func TestCreateVideo_EmbeddingsHaveSliceTimesInOrder(t *testing.T) {
	for _, frames := range []bool{false, true} {
		name := "video embedder"
		if frames {
			name = "frame embedder"
		}
		t.Run(name, func(t *testing.T) {
			resetState(t)
			acct := accountID("e7001")
			testMockEmb.EmbedVideoAsFrames(frames)

			// 40s at a 15s interval with overlap: three slices or more.
			id := createVideo(t, acct, sizedMP4(t, 40, 4, 4))
			doc := memeDoc(t, acct, id)
			if doc == nil {
				t.Fatal("video not saved")
			}
			slices := doc.ResultPerVideoSlices
			if len(slices) < 3 {
				t.Fatalf("slices = %d, want at least 3", len(slices))
			}
			if len(doc.EmbeddingList) != len(slices) {
				t.Fatalf("embeddings = %d, want one per slice (%d)", len(doc.EmbeddingList), len(slices))
			}
			for i, e := range doc.EmbeddingList {
				sl := slices[i]
				if e.TimeStart != sl.SliceStartTime || e.TimeEnd != sl.SliceEndTime {
					t.Errorf("embedding %d: %d-%d s, want slice %d's %d-%d s",
						i, e.TimeStart, e.TimeEnd, sl.SliceNumber, sl.SliceStartTime, sl.SliceEndTime)
				}
			}
			if doc.EmbeddingList[len(slices)-1].TimeEnd == 0 {
				t.Error("last embedding has no end time")
			}
		})
	}
}
