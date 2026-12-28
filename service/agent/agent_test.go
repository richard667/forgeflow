package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
)

type stubAgentQuerier struct {
	gen.Querier
	createFn func(ctx context.Context, arg gen.CreateAgentParams) (gen.Agent, error)
	getIDFn  func(ctx context.Context, id int64) (gen.Agent, error)
	deleteFn func(ctx context.Context, id int64) (int64, error)
}

func (s *stubAgentQuerier) CreateAgent(ctx context.Context, arg gen.CreateAgentParams) (gen.Agent, error) {
	return s.createFn(ctx, arg)
}

func (s *stubAgentQuerier) GetAgentByID(ctx context.Context, id int64) (gen.Agent, error) {
	return s.getIDFn(ctx, id)
}

func (s *stubAgentQuerier) DeleteAgent(ctx context.Context, id int64) (int64, error) {
	return s.deleteFn(ctx, id)
}

func TestAgentService_CreateAndValidation(t *testing.T) {
	now := time.Now().UTC()
	reset := dal.SetForTest(&stubAgentQuerier{
		createFn: func(_ context.Context, arg gen.CreateAgentParams) (gen.Agent, error) {
			if arg.Key == "dup-agent" {
				return gen.Agent{}, &pgconn.PgError{Code: pgUniqueViolCode}
			}
			return gen.Agent{
				ID:                  1,
				Key:                 arg.Key,
				Name:                arg.Name,
				RoleType:            arg.RoleType,
				Provider:            arg.Provider,
				Model:               arg.Model,
				ApiKeyEnv:           arg.ApiKeyEnv,
				SystemPrompt:        arg.SystemPrompt,
				DefaultOutputFormat: arg.DefaultOutputFormat,
				CreatedBy:           arg.CreatedBy,
				CreatedAt:           now,
				UpdatedAt:           now,
			}, nil
		},
		getIDFn: func(_ context.Context, _ int64) (gen.Agent, error) {
			return gen.Agent{}, pgx.ErrNoRows
		},
		deleteFn: func(_ context.Context, _ int64) (int64, error) {
			return 0, nil
		},
	})
	defer reset()

	svc := NewAgentService()

	t.Run("valid_defaults", func(t *testing.T) {
		got, err := svc.Create(context.Background(), CreateInput{
			Key:          "spec-reviewer",
			Name:         "Spec 评审专家",
			Provider:     "anthropic",
			Model:        "claude-sonnet-4-20250514",
			APIKeyEnv:    "ANTHROPIC_API_KEY",
			SystemPrompt: "review spec",
			CreatedBy:    "admin",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.RoleType != "agent" || got.DefaultOutputFormat != "text" {
			t.Fatalf("unexpected defaults: %+v", got)
		}
	})

	t.Run("duplicate_key", func(t *testing.T) {
		_, err := svc.Create(context.Background(), CreateInput{
			Key:          "dup-agent",
			Name:         "Dup",
			Provider:     "huggingface",
			Model:        "Qwen/Qwen2.5-Coder-32B-Instruct",
			SystemPrompt: "hi",
		})
		var bizErr *errcode.Error
		if !errors.As(err, &bizErr) || bizErr.Code != errcode.CodeConflict {
			t.Fatalf("expected conflict, got %v", err)
		}
	})

	t.Run("invalid_provider", func(t *testing.T) {
		_, err := svc.Create(context.Background(), CreateInput{
			Key:          "bad-provider",
			Name:         "Bad",
			Provider:     "unknown",
			Model:        "m",
			SystemPrompt: "hi",
		})
		var bizErr *errcode.Error
		if !errors.As(err, &bizErr) || bizErr.Code != errcode.CodeInvalidParam {
			t.Fatalf("expected invalid param, got %v", err)
		}
	})

	t.Run("not_found_on_get_and_delete", func(t *testing.T) {
		if _, err := svc.GetByID(context.Background(), 99); err == nil {
			t.Fatalf("expected not found")
		}
		if err := svc.Delete(context.Background(), 99); err == nil {
			t.Fatalf("expected not found on delete")
		}
	})
}
