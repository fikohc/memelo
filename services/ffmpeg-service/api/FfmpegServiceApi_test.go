package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/fikohc/memelo/ffmpeg-service/api"
	"github.com/fikohc/memelo/ffmpeg-service/entity"
	"github.com/fikohc/memelo/ffmpeg-service/service"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/google/uuid"
)

// fakeJobService is an in-memory FfmpegJobService double so this test exercises
// only the api layer's request validation and response mapping.
type fakeJobService struct {
	service.FfmpegJobService
	mu   sync.Mutex
	jobs map[uuid.UUID]*entity.FfmpegJob
}

func newFakeJobService() *fakeJobService {
	return &fakeJobService{jobs: map[uuid.UUID]*entity.FfmpegJob{}}
}

func (f *fakeJobService) CreateJob(_ context.Context, req entity.JobRequest) (uuid.UUID, error) {
	return f.add(&entity.FfmpegJob{
		Action: req.Action,
		Status: entity.JobStatusCompleted,
		Result: entity.JobResult{OutputS3Path: "out.jpg"},
	}), nil
}

func (f *fakeJobService) GetJob(_ context.Context, jobId uuid.UUID) (*entity.FfmpegJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job, ok := f.jobs[jobId]
	if !ok {
		return nil, service.ErrJobNotFound
	}
	return job, nil
}

func (f *fakeJobService) add(job *entity.FfmpegJob) uuid.UUID {
	f.mu.Lock()
	defer f.mu.Unlock()
	job.Id = uuid.New()
	f.jobs[job.Id] = job
	return job.Id
}

func startTestApi(t *testing.T) (v1connect.FfmpegServiceClient, *fakeJobService) {
	t.Helper()
	jobService := newFakeJobService()
	apiHandler, err := api.NewFfmpegServiceApi(jobService)
	if err != nil {
		t.Fatalf("NewFfmpegServiceApi: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle(v1connect.NewFfmpegServiceHandler(apiHandler))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return v1connect.NewFfmpegServiceClient(http.DefaultClient, srv.URL), jobService
}

func TestSubmitJob_RequiresInputPath(t *testing.T) {
	cl, _ := startTestApi(t)
	_, err := cl.SubmitJob(context.Background(), &v1.SubmitFfmpegJobRequest{
		Action: &v1.SubmitFfmpegJobRequest_ExtractThumbnail{},
	})
	assertInvalidArgument(t, err)
}

func TestSubmitJob_RequiresAction(t *testing.T) {
	cl, _ := startTestApi(t)
	_, err := cl.SubmitJob(context.Background(), &v1.SubmitFfmpegJobRequest{
		InputS3Path: "in.mp4",
	})
	assertInvalidArgument(t, err)
}

func TestSubmitJob_RejectsInvalidSliceInterval(t *testing.T) {
	cl, _ := startTestApi(t)
	_, err := cl.SubmitJob(context.Background(), &v1.SubmitFfmpegJobRequest{
		InputS3Path: "in.mp4",
		Action: &v1.SubmitFfmpegJobRequest_SliceVideo{
			SliceVideo: &v1.SliceVideoAction{IntervalSeconds: 1, OverlapSeconds: 1},
		},
	})
	assertInvalidArgument(t, err)
}

func TestSubmitJob_AndGetJobStatus(t *testing.T) {
	cl, _ := startTestApi(t)
	ctx := context.Background()

	submitResp, err := cl.SubmitJob(ctx, &v1.SubmitFfmpegJobRequest{
		InputS3Path: "in.mp4",
		Action:      &v1.SubmitFfmpegJobRequest_ExtractThumbnail{},
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	if submitResp.JobId == "" {
		t.Fatal("expected a non-empty job id")
	}

	statusResp, err := cl.GetJobStatus(ctx, &v1.GetFfmpegJobStatusRequest{JobId: submitResp.JobId})
	if err != nil {
		t.Fatalf("GetJobStatus: %v", err)
	}
	if statusResp.State != v1.FfmpegJobState_FFMPEG_JOB_STATE_DONE {
		t.Fatalf("state = %v, want DONE", statusResp.State)
	}
	if statusResp.GetOutputS3Path() != "out.jpg" {
		t.Fatalf("output_s3_path = %q, want out.jpg", statusResp.GetOutputS3Path())
	}
}

func TestGetJobStatus_RequiresJobId(t *testing.T) {
	cl, _ := startTestApi(t)
	_, err := cl.GetJobStatus(context.Background(), &v1.GetFfmpegJobStatusRequest{})
	assertInvalidArgument(t, err)
}

func TestGetJobStatus_NotFound(t *testing.T) {
	cl, _ := startTestApi(t)
	_, err := cl.GetJobStatus(context.Background(), &v1.GetFfmpegJobStatusRequest{JobId: uuid.NewString()})
	var connectErr *connect.Error
	if err == nil {
		t.Fatal("expected an error for an unknown job id")
	}
	if !asConnectError(err, &connectErr) || connectErr.Code() != connect.CodeNotFound {
		t.Fatalf("expected CodeNotFound, got %v", err)
	}
}

func TestGetJobStatus_RejectsInvalidJobId(t *testing.T) {
	cl, _ := startTestApi(t)
	_, err := cl.GetJobStatus(context.Background(), &v1.GetFfmpegJobStatusRequest{JobId: "not-a-uuid"})
	assertInvalidArgument(t, err)
}

func TestGetJobStatus_MapsJobStates(t *testing.T) {
	cl, jobs := startTestApi(t)
	ctx := context.Background()
	future := time.Now().Add(time.Minute)
	past := time.Now().Add(-time.Minute)

	tests := []struct {
		name string
		job  *entity.FfmpegJob
		want v1.FfmpegJobState
	}{
		{"created without lease", &entity.FfmpegJob{Status: entity.JobStatusCreated}, v1.FfmpegJobState_FFMPEG_JOB_STATE_PENDING},
		{"created with expired lease", &entity.FfmpegJob{Status: entity.JobStatusCreated, LockedUntil: &past}, v1.FfmpegJobState_FFMPEG_JOB_STATE_PENDING},
		{"created with live lease", &entity.FfmpegJob{Status: entity.JobStatusCreated, LockedUntil: &future}, v1.FfmpegJobState_FFMPEG_JOB_STATE_RUNNING},
		{"failed", &entity.FfmpegJob{Status: entity.JobStatusFailed, Error: "boom"}, v1.FfmpegJobState_FFMPEG_JOB_STATE_FAILED},
		{"cleaned", &entity.FfmpegJob{Status: entity.JobStatusCleaned}, v1.FfmpegJobState_FFMPEG_JOB_STATE_CLEANED},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := cl.GetJobStatus(ctx, &v1.GetFfmpegJobStatusRequest{JobId: jobs.add(tt.job).String()})
			if err != nil {
				t.Fatalf("GetJobStatus: %v", err)
			}
			if resp.State != tt.want {
				t.Errorf("state = %v, want %v", resp.State, tt.want)
			}
			if resp.GetError() != tt.job.Error {
				t.Errorf("error = %q, want %q", resp.GetError(), tt.job.Error)
			}
		})
	}
}

func TestGetJobStatus_ReturnsSlicesOfCompletedJob(t *testing.T) {
	cl, jobs := startTestApi(t)
	jobId := jobs.add(&entity.FfmpegJob{
		Action: entity.ActionSliceVideo,
		Status: entity.JobStatusCompleted,
		Result: entity.JobResult{Slices: []entity.SliceResult{{S3Path: "a.mp4", StartTime: 0, EndTime: 3}, {S3Path: "b.mp4", StartTime: 2, EndTime: 5}}},
	})

	resp, err := cl.GetJobStatus(context.Background(), &v1.GetFfmpegJobStatusRequest{JobId: jobId.String()})
	if err != nil {
		t.Fatalf("GetJobStatus: %v", err)
	}
	if resp.OutputS3Path != nil {
		t.Errorf("output_s3_path = %q, want unset for slice_video", resp.GetOutputS3Path())
	}
	if len(resp.Slices) != 2 || resp.Slices[1].GetS3Path() != "b.mp4" || resp.Slices[1].GetStartTimeSeconds() != 2 || resp.Slices[1].GetEndTimeSeconds() != 5 {
		t.Errorf("slices = %v, want a.mp4 [0,3] and b.mp4 [2,5]", resp.Slices)
	}
}

func assertInvalidArgument(t *testing.T, err error) {
	t.Helper()
	var connectErr *connect.Error
	if err == nil {
		t.Fatal("expected an error")
	}
	if !asConnectError(err, &connectErr) || connectErr.Code() != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument, got %v", err)
	}
}

func asConnectError(err error, target **connect.Error) bool {
	ce, ok := err.(*connect.Error)
	if ok {
		*target = ce
	}
	return ok
}
