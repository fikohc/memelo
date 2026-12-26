package functional_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"time"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"golang.org/x/net/http2"
)

// h2cClient creates an HTTP client that speaks HTTP/2 cleartext (h2c).
func h2cClient() *http.Client {
	return &http.Client{
		Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				return net.Dial(network, addr)
			},
		},
	}
}

type TestClient struct {
	search    v1connect.SearchServiceClient
	recompute v1connect.RecomputeServiceClient
	tags      v1connect.TagServiceClient
}

func NewTestClient(addr string) *TestClient {
	c := h2cClient()
	return &TestClient{
		search:    v1connect.NewSearchServiceClient(c, addr),
		recompute: v1connect.NewRecomputeServiceClient(c, addr),
		tags:      v1connect.NewTagServiceClient(c, addr),
	}
}

// CreateMemeFromBytes creates an image meme as a Kafka caller would: the
// image is uploaded to the temp bucket, a create_meme job is submitted, and
// its published result is mapped to the response of the retired RPC.
func (c *TestClient) CreateMemeFromBytes(ctx context.Context, accountID string, imageData []byte) (*v1.CreateMemeResponse, error) {
	return c.createMeme(ctx, accountID, entity.ImageMetadataType, imageData)
}

func (c *TestClient) CreateVideoFromBytes(ctx context.Context, accountID string, videoData []byte) (*v1.CreateMemeResponse, error) {
	return c.createMeme(ctx, accountID, entity.VideoMetadataType, videoData)
}

func (c *TestClient) createMeme(ctx context.Context, accountID string, media entity.MetadataType, data []byte) (*v1.CreateMemeResponse, error) {
	accountId, err := uuid.Parse(accountID)
	if err != nil {
		return nil, err
	}
	input, err := putCallerInput(ctx, data)
	if err != nil {
		return nil, err
	}
	res, err := runJob(ctx, job.NewJob{Job: entity.Job{
		Id:        uuid.New(),
		Type:      entity.JobTypeCreateMeme,
		MediaType: media,
		AccountId: accountId,
		Params:    entity.JobParams{CreateMeme: &entity.CreateMemeParams{InputS3Path: input}},
		Reply:     true,
	}})
	if err != nil {
		return nil, err
	}
	status := v1.CreateMemeStatus_STATUS_NEW
	if res.Status == entity.JobStatusDuplicate {
		status = v1.CreateMemeStatus_STATUS_DUPLICATE
	}
	meme, err := c.search.GetMeme(ctx, &v1.GetMemeRequest{AccountIds: []string{accountID}, Id: res.Result.MemeId.String()})
	if err != nil {
		return nil, fmt.Errorf("get created meme: %w", err)
	}
	return &v1.CreateMemeResponse{Result: meme.GetResult(), Status: status}, nil
}

// UpdateMediaFromBytes replaces a meme's original or thumbnail by an
// update_media job, as a Kafka caller would, and returns the updated meme.
func (c *TestClient) UpdateMediaFromBytes(ctx context.Context, accountID, memeID string, media entity.MetadataType, field entity.MediaField, data []byte) (*v1.MemeDto, error) {
	accountId, err := uuid.Parse(accountID)
	if err != nil {
		return nil, err
	}
	memeId, err := uuid.Parse(memeID)
	if err != nil {
		return nil, err
	}
	input, err := putCallerInput(ctx, data)
	if err != nil {
		return nil, err
	}
	if _, err := runJob(ctx, updateMediaJob(accountId, memeId, media, field, input)); err != nil {
		return nil, err
	}
	meme, err := c.search.GetMeme(ctx, &v1.GetMemeRequest{AccountIds: []string{accountID}, Id: memeID})
	if err != nil {
		return nil, fmt.Errorf("get updated meme: %w", err)
	}
	return meme.GetResult(), nil
}

func updateMediaJob(accountId, memeId uuid.UUID, media entity.MetadataType, field entity.MediaField, input string) job.NewJob {
	return job.NewJob{Job: entity.Job{
		Id:        uuid.New(),
		Type:      entity.JobTypeUpdateMedia,
		MediaType: media,
		AccountId: accountId,
		Params: entity.JobParams{UpdateMedia: &entity.UpdateMediaParams{
			TargetImageId: memeId, Field: field, InputS3Path: input,
		}},
		Reply: true,
	}}
}

// putCallerInput uploads data to the temp bucket as a caller's object, which
// jobs never own.
func putCallerInput(ctx context.Context, data []byte) (string, error) {
	path := "caller/" + uuid.NewString()
	if _, err := testMinioClient.PutObject(ctx, testTempBucket, path, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{}); err != nil {
		return "", fmt.Errorf("upload caller input: %w", err)
	}
	return path, nil
}

// runJob submits a job and waits for its published result; a failed job is
// an error.
func runJob(ctx context.Context, nj job.NewJob) (*entity.Job, error) {
	if _, _, err := testEngine.Submit(ctx, nj); err != nil {
		return nil, fmt.Errorf("submit job: %w", err)
	}
	res, err := waitResult(ctx, nj.Job.Id, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	if res.Status == entity.JobStatusFailed {
		return res, fmt.Errorf("job %s failed: %s", res.Id, res.Error)
	}
	if res.Result.MemeId == nil {
		return res, fmt.Errorf("job %s finished %s without a meme", res.Id, res.Status)
	}
	return res, nil
}

// waitResult waits until the result of job id was published.
func waitResult(ctx context.Context, id uuid.UUID, timeout time.Duration) (*entity.Job, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if results := testReplies.Results(id); len(results) > 0 {
			return &results[len(results)-1], nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("no result of job %s within %s", id, timeout)
}

func (c *TestClient) SearchMeme(ctx context.Context, accountID, query string, pageSize int32) (*v1.SearchMemeResponse, error) {
	return c.SearchMemePage(ctx, accountID, query, pageSize, nil)
}

func (c *TestClient) SearchMemePage(ctx context.Context, accountID, query string, pageSize int32, cursor *v1.PipelinePagination) (*v1.SearchMemeResponse, error) {
	return c.SearchMemePageMulti(ctx, []string{accountID}, query, pageSize, cursor)
}

func (c *TestClient) SearchMemePageMulti(ctx context.Context, accountIDs []string, query string, pageSize int32, cursor *v1.PipelinePagination) (*v1.SearchMemeResponse, error) {
	return c.search.SearchMeme(ctx, &v1.SearchMemeRequest{
		AccountIds: accountIDs,
		Query:      query,
		PageSize:   pageSize,
		AfterId:    cursor,
	})
}

func (c *TestClient) SearchMemeWithType(ctx context.Context, accountID, query string, pageSize int32, mediaType *string) (*v1.SearchMemeResponse, error) {
	return c.search.SearchMeme(ctx, &v1.SearchMemeRequest{
		AccountIds: []string{accountID},
		Query:      query,
		PageSize:   pageSize,
		Type:       mediaType,
	})
}

func (c *TestClient) DeleteAll(ctx context.Context, accountID string) error {
	_, err := c.search.DeleteAll(ctx, &v1.DeleteAllRequest{AccountIds: []string{accountID}})
	return err
}

func (c *TestClient) DeleteMeme(ctx context.Context, accountID, memeID string) error {
	_, err := c.search.DeleteMeme(ctx, &v1.DeleteMemeRequest{AccountIds: []string{accountID}, Id: memeID})
	return err
}

func (c *TestClient) StartRecompute(ctx context.Context, req *v1.RecomputeRequest) (*v1.RecomputeJob, error) {
	return c.recompute.StartRecompute(ctx, req)
}

func (c *TestClient) GetRecomputeStatus(ctx context.Context, jobID string) (*v1.RecomputeJobStatus, error) {
	return c.recompute.GetRecomputeJobStatus(ctx, &v1.RecomputeJob{JobId: jobID})
}

func (c *TestClient) UpdateMeme(ctx context.Context, req *v1.UpdateMemeRequest) (*v1.UpdateMemeResponse, error) {
	return c.search.UpdateMeme(ctx, req)
}

func (c *TestClient) GetRandomMeme(ctx context.Context, accountID string, mediaType string) (*v1.GetRandomMemeResponse, error) {
	return c.GetRandomMemeMulti(ctx, []string{accountID}, mediaType)
}

func (c *TestClient) GetRandomMemeMulti(ctx context.Context, accountIDs []string, mediaType string) (*v1.GetRandomMemeResponse, error) {
	req := &v1.GetRandomMemeRequest{AccountIds: accountIDs}
	if mediaType != "" {
		req.Type = &mediaType
	}
	return c.search.GetRandomMeme(ctx, req)
}

func (c *TestClient) Recompute() v1connect.RecomputeServiceClient { return c.recompute }

func (c *TestClient) Tags() v1connect.TagServiceClient { return c.tags }

func (c *TestClient) SearchMemeWithTags(ctx context.Context, accountID, query string, pageSize int32, tags []string) (*v1.SearchMemeResponse, error) {
	return c.search.SearchMeme(ctx, &v1.SearchMemeRequest{
		AccountIds: []string{accountID},
		Query:      query,
		PageSize:   pageSize,
		Tags:       tags,
	})
}

func (c *TestClient) GetMeme(ctx context.Context, accountID, memeID string) (*v1.MemeDto, error) {
	resp, err := c.search.GetMeme(ctx, &v1.GetMemeRequest{AccountIds: []string{accountID}, Id: memeID})
	if err != nil {
		return nil, err
	}
	return resp.GetResult(), nil
}
