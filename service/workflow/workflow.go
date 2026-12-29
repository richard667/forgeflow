package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/utils"
)

const (
	defaultListLimit = 20
	maxListLimit     = 100
	pgUniqueViolCode = "23505"
)

// Workflow 表示领域层的 Workflow 模板模型（与 dal/gen 持久层模型解耦）。
type Workflow struct {
	ID            int64
	Key           string
	Name          string
	Description   string
	Status        consts.WorkflowStatus
	Definition    json.RawMessage
	Version       int32
	WorkerID      *int64
	WorkspacePath string
	WorkspaceMode string
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// CreateInput 定义创建 Workflow 模板的输入参数。
type CreateInput struct {
	Key           string
	Name          string
	Description   string
	Definition    json.RawMessage
	WorkerID      *int64
	WorkspacePath string
	WorkspaceMode string
	CreatedBy     string
}

// UpdateInput 定义更新 Workflow 模板的输入参数。
type UpdateInput struct {
	ID              int64
	Name            string
	Description     string
	Status          consts.WorkflowStatus
	Definition      json.RawMessage
	WorkerID        *int64
	WorkspacePath   string
	WorkspaceMode   string
	ExpectedVersion *int32
}

// ListFilter 定义动态查询与游标分页条件。
type ListFilter struct {
	Status  *consts.WorkflowStatus
	Keyword string
	Cursor  string
	Limit   int
}

// ListResult 定义分页列表结果。
type ListResult struct {
	Items      []Workflow
	NextCursor string
}

// WorkflowService 定义 Workflow 模板领域服务接口。
type WorkflowService interface {
	Create(ctx context.Context, in CreateInput) (Workflow, error)
	GetByID(ctx context.Context, id int64) (Workflow, error)
	List(ctx context.Context, filter ListFilter) (ListResult, error)
	Update(ctx context.Context, in UpdateInput) (Workflow, error)
}

type workflowService struct{}

// NewWorkflowService 构造 Workflow 领域服务。
func NewWorkflowService() WorkflowService {
	return &workflowService{}
}

// Create 创建初始状态为 draft、版本为 1 的 Workflow 模板；key 留空时自动生成全局唯一随机 key。
func (s *workflowService) Create(ctx context.Context, in CreateInput) (Workflow, error) {
	key := strings.TrimSpace(in.Key)
	if key == "" {
		key = utils.GenerateRandomKey("wf")
	} else if len(key) < 2 || len(key) > 64 {
		return Workflow{}, errcode.InvalidParam("key must be 2-64 chars")
	}
	trimmedName := strings.TrimSpace(in.Name)
	if trimmedName == "" || len([]rune(trimmedName)) > 128 {
		return Workflow{}, errcode.InvalidParam("name is required and must be 1-128 characters after trimming")
	}
	if err := validateJSONObject(in.Definition); err != nil {
		return Workflow{}, errcode.InvalidParam(err.Error())
	}
	wsMode, err := NormalizeWorkspaceMode(in.WorkspaceMode)
	if err != nil {
		return Workflow{}, errcode.InvalidParam(err.Error())
	}
	if _, err := LookupBoundWorkerMeta(ctx, in.WorkerID); err != nil {
		return Workflow{}, err
	}

	row, err := dal.Get().CreateWorkflow(ctx, gen.CreateWorkflowParams{
		Key:           key,
		Name:          trimmedName,
		Description:   strings.TrimSpace(in.Description),
		Status:        int16(consts.WorkflowStatusDraft),
		Definition:    in.Definition,
		WorkerID:      in.WorkerID,
		WorkspacePath: strings.TrimSpace(in.WorkspacePath),
		WorkspaceMode: wsMode,
		CreatedBy:     in.CreatedBy,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Workflow{}, errcode.Conflict("workflow key already exists")
		}
		return Workflow{}, fmt.Errorf("create workflow: %w", err)
	}
	return toDomain(row), nil
}

// GetByID 按主键查询 Workflow 模板。
func (s *workflowService) GetByID(ctx context.Context, id int64) (Workflow, error) {
	if id <= 0 {
		return Workflow{}, errcode.InvalidParam("invalid workflow id")
	}
	row, err := dal.Get().GetWorkflowByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Workflow{}, errcode.NotFound("workflow not found")
		}
		return Workflow{}, fmt.Errorf("get workflow %d: %w", id, err)
	}
	return toDomain(row), nil
}

// List 使用 squirrel 动态拼接可选过滤条件，并按 (created_at DESC, id DESC) 做 keyset 游标分页。
func (s *workflowService) List(ctx context.Context, filter ListFilter) (ListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return ListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	qb := psql.Select(
		"id", "key", "name", "description", "status", "definition", "version",
		"worker_id", "workspace_path", "workspace_mode",
		"created_by", "created_at", "updated_at",
	).From("workflows")

	if filter.Status != nil {
		qb = qb.Where(sq.Eq{"status": int16(*filter.Status)})
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		pattern := "%" + kw + "%"
		qb = qb.Where(sq.Or{
			sq.ILike{"key": pattern},
			sq.ILike{"name": pattern},
		})
	}
	if filter.Cursor != "" {
		cur, err := utils.DecodeCursor(filter.Cursor)
		if err != nil {
			return ListResult{}, errcode.InvalidParam("invalid cursor")
		}
		qb = qb.Where("(created_at, id) < (?, ?)", cur.CreatedAt, cur.ID)
	}

	qb = qb.OrderBy("created_at DESC", "id DESC").Limit(uint64(limit + 1))

	querySQL, args, err := qb.ToSql()
	if err != nil {
		return ListResult{}, fmt.Errorf("build list workflows sql: %w", err)
	}

	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("query workflows: %w", err)
	}
	defer rows.Close()

	items := make([]Workflow, 0, limit)
	for rows.Next() {
		var r gen.Workflow
		if err := rows.Scan(
			&r.ID, &r.Key, &r.Name, &r.Description, &r.Status,
			&r.Definition, &r.Version, &r.WorkerID, &r.WorkspacePath, &r.WorkspaceMode,
			&r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return ListResult{}, fmt.Errorf("scan workflow row: %w", err)
		}
		items = append(items, toDomain(r))
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate workflow rows: %w", err)
	}

	var nextCursor string
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		nextCursor, err = utils.EncodeCursor(last.CreatedAt, last.ID)
		if err != nil {
			return ListResult{}, fmt.Errorf("encode workflow next cursor: %w", err)
		}
	}

	return ListResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// Update 更新 Workflow 模板并自增版本号。
func (s *workflowService) Update(ctx context.Context, in UpdateInput) (Workflow, error) {
	if in.ID <= 0 {
		return Workflow{}, errcode.InvalidParam("invalid workflow id")
	}
	trimmedName := strings.TrimSpace(in.Name)
	if trimmedName == "" || len([]rune(trimmedName)) > 128 {
		return Workflow{}, errcode.InvalidParam("name is required and must be 1-128 characters after trimming")
	}
	if err := validateJSONObject(in.Definition); err != nil {
		return Workflow{}, errcode.InvalidParam(err.Error())
	}
	wsMode, err := NormalizeWorkspaceMode(in.WorkspaceMode)
	if err != nil {
		return Workflow{}, errcode.InvalidParam(err.Error())
	}
	if _, err := LookupBoundWorkerMeta(ctx, in.WorkerID); err != nil {
		return Workflow{}, err
	}
	if in.Status == consts.WorkflowStatusActive {
		if _, _, err := ResolveBindingsStrictFromDAL(ctx, in.WorkerID, in.Definition); err != nil {
			return Workflow{}, err
		}
	}

	// F16/R38: 支持可选 expected_version 乐观锁，防止多标签页并发编辑静默覆盖。
	if in.ExpectedVersion != nil {
		if *in.ExpectedVersion <= 0 {
			return Workflow{}, errcode.InvalidParam("expected_version must be positive")
		}
		row, err := dal.Get().UpdateWorkflowIfVersion(ctx, gen.UpdateWorkflowIfVersionParams{
			ID:            in.ID,
			Name:          trimmedName,
			Description:   strings.TrimSpace(in.Description),
			Status:        int16(in.Status),
			Definition:    in.Definition,
			WorkerID:      in.WorkerID,
			WorkspacePath: strings.TrimSpace(in.WorkspacePath),
			WorkspaceMode: wsMode,
			Version:       *in.ExpectedVersion,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				existing, gErr := dal.Get().GetWorkflowByID(ctx, in.ID)
				if gErr != nil {
					if errors.Is(gErr, pgx.ErrNoRows) {
						return Workflow{}, errcode.NotFound("workflow not found")
					}
					return Workflow{}, fmt.Errorf("lookup workflow %d after version mismatch: %w", in.ID, gErr)
				}
				return Workflow{}, errcode.Conflict(fmt.Sprintf("workflow version conflict: expected v%d, current is v%d", *in.ExpectedVersion, existing.Version))
			}
			return Workflow{}, fmt.Errorf("update workflow %d: %w", in.ID, err)
		}
		return toDomain(row), nil
	}

	row, err := dal.Get().UpdateWorkflow(ctx, gen.UpdateWorkflowParams{
		ID:            in.ID,
		Name:          trimmedName,
		Description:   strings.TrimSpace(in.Description),
		Status:        int16(in.Status),
		Definition:    in.Definition,
		WorkerID:      in.WorkerID,
		WorkspacePath: strings.TrimSpace(in.WorkspacePath),
		WorkspaceMode: wsMode,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Workflow{}, errcode.NotFound("workflow not found")
		}
		return Workflow{}, fmt.Errorf("update workflow %d: %w", in.ID, err)
	}
	return toDomain(row), nil
}

func toDomain(r gen.Workflow) Workflow {
	def := make(json.RawMessage, len(r.Definition))
	copy(def, r.Definition)
	return Workflow{
		ID:            r.ID,
		Key:           r.Key,
		Name:          r.Name,
		Description:   r.Description,
		Status:        consts.WorkflowStatus(r.Status),
		Definition:    def,
		Version:       r.Version,
		WorkerID:      r.WorkerID,
		WorkspacePath: r.WorkspacePath,
		WorkspaceMode: r.WorkspaceMode,
		CreatedBy:     r.CreatedBy,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}
}

func validateJSONObject(raw json.RawMessage) error {
	if len(raw) == 0 {
		return errors.New("definition must be a valid JSON object")
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return errors.New("definition must be a valid JSON object")
	}
	return nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolCode
}
