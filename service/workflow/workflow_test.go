package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
)

type stubQuerier struct {
	gen.Querier
	createFn  func(ctx context.Context, arg gen.CreateWorkflowParams) (gen.Workflow, error)
	getByIDFn func(ctx context.Context, id int64) (gen.Workflow, error)
	updateFn  func(ctx context.Context, arg gen.UpdateWorkflowParams) (gen.Workflow, error)
}

func (s *stubQuerier) CreateWorkflow(ctx context.Context, arg gen.CreateWorkflowParams) (gen.Workflow, error) {
	return s.createFn(ctx, arg)
}

func (s *stubQuerier) GetWorkflowByID(ctx context.Context, id int64) (gen.Workflow, error) {
	return s.getByIDFn(ctx, id)
}

func (s *stubQuerier) GetWorkflowByKey(_ context.Context, _ string) (gen.Workflow, error) {
	return gen.Workflow{}, pgx.ErrNoRows
}

func (s *stubQuerier) UpdateWorkflow(ctx context.Context, arg gen.UpdateWorkflowParams) (gen.Workflow, error) {
	return s.updateFn(ctx, arg)
}

func (s *stubQuerier) DeleteWorkflow(_ context.Context, _ int64) (int64, error) {
	return 0, nil
}

func TestWorkflowService_Create(t *testing.T) {
	now := time.Now().UTC()
	reset := dal.SetForTest(&stubQuerier{
		createFn: func(_ context.Context, arg gen.CreateWorkflowParams) (gen.Workflow, error) {
			if arg.Key == "dup-key" {
				return gen.Workflow{}, &pgconn.PgError{Code: pgUniqueViolCode}
			}
			return gen.Workflow{
				ID:         1,
				Key:        arg.Key,
				Name:       arg.Name,
				Status:     arg.Status,
				Definition: arg.Definition,
				Version:    1,
				CreatedBy:  arg.CreatedBy,
				CreatedAt:  now,
				UpdatedAt:  now,
			}, nil
		},
	})
	defer reset()

	svc := NewWorkflowService()

	t.Run("valid", func(t *testing.T) {
		got, err := svc.Create(context.Background(), CreateInput{
			Key:        "ci-pipeline",
			Name:       "CI 流水线",
			Definition: json.RawMessage(`{"steps":[]}`),
			CreatedBy:  "alice",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.ID != 1 || got.Status != consts.WorkflowStatusDraft || got.Version != 1 {
			t.Fatalf("unexpected workflow: %+v", got)
		}
	})

	t.Run("invalid_definition", func(t *testing.T) {
		_, err := svc.Create(context.Background(), CreateInput{
			Key:        "bad",
			Name:       "bad",
			Definition: json.RawMessage(`["not-an-object"]`),
		})
		var bizErr *errcode.Error
		if !errors.As(err, &bizErr) || bizErr.Code != errcode.CodeInvalidParam {
			t.Fatalf("expected CodeInvalidParam, got %v", err)
		}
	})

	t.Run("duplicate_key", func(t *testing.T) {
		_, err := svc.Create(context.Background(), CreateInput{
			Key:        "dup-key",
			Name:       "dup",
			Definition: json.RawMessage(`{}`),
		})
		var bizErr *errcode.Error
		if !errors.As(err, &bizErr) || bizErr.Code != errcode.CodeConflict {
			t.Fatalf("expected CodeConflict, got %v", err)
		}
	})
}

func TestWorkflowService_GetByID_NotFound(t *testing.T) {
	reset := dal.SetForTest(&stubQuerier{
		getByIDFn: func(_ context.Context, _ int64) (gen.Workflow, error) {
			return gen.Workflow{}, pgx.ErrNoRows
		},
	})
	defer reset()

	svc := NewWorkflowService()
	_, err := svc.GetByID(context.Background(), 42)
	var bizErr *errcode.Error
	if !errors.As(err, &bizErr) || bizErr.Code != errcode.CodeNotFound {
		t.Fatalf("expected CodeNotFound, got %v", err)
	}
}
