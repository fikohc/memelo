package gapi

import (
	"context"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
)

// The questions of testCandidates: q0000 "is it a cat?" (yes: "a cat";
// no: "no cat"), q0001 dog, q0002 pepe.
var testBase = decision.NewBase(decision.Templates{Question: "is it a {name}?", TrueDesc: "a {name}", FalseDesc: "no {name}"}, 10)

var testCandidates = []ocr.TagCandidate{{Name: "cat"}, {Name: "dog"}, {Name: "pepe"}}

const testPresignedUrl = "https://s3.test/img.jpg?sig=1"

// s3Data is S3-backed data with a presigned URL; gcs: it is in Google Cloud
// Storage, which Gemini fetches.
type s3Data struct {
	temp.Data
	gcs bool
}

func (s s3Data) IsGsSupported() bool                           { return s.gcs }
func (s3Data) GetS3Path(context.Context) (string, error)       { return "", nil }
func (s3Data) GetS3Url(context.Context) (string, error)        { return "", nil }
func (s3Data) GetPresignedUrl(context.Context) (string, error) { return testPresignedUrl, nil }

// inlineImage has no URL: it is sent as base64 "QUJD".
func inlineImage() temp.Data { return temp.DataBytes([]byte("ABC")) }

// urlImage is in GCS: it is sent by testPresignedUrl.
func urlImage() temp.Data { return s3Data{Data: temp.DataBytes([]byte("ABC")), gcs: true} }

// minioImage is in another S3 store, which Gemini can't reach: it is sent
// as base64 "QUJD".
func minioImage() temp.Data { return s3Data{Data: temp.DataBytes([]byte("ABC"))} }

// probs are the scores by tag name.
func probs(scores []ocr.TagScore) map[string]float64 {
	m := make(map[string]float64, len(scores))
	for _, s := range scores {
		m[s.Name] = s.Probability
	}
	return m
}
