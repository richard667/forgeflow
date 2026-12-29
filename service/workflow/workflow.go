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
	defaultPageSize  = 20
	maxPageSize      = 100
	pgUniqueViolCode = "23505"
)

// Workflow 表示领域层的纯流程 Workflow 模板模型（与机器和仓库路径解耦，可选关联 default_project_id，Spec 001）。
type Workflow struct {
	ID               int64
	Key              string
	Name             string
	Description      string
	Status           consts.WorkflowStatus
	Definition       json.RawMessage
	Version          int32
	DefaultProjectID *int64
	CreatedBy        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// CreateInput 定义创建纯流程 Workflow 模板的输入参数。
type CreateInput struct {
	Key              string
	Name             string
	Description      string
	Definition       json.RawMessage
	DefaultProjectID *int64
	CreatedBy        string
}

// UpdateInput 定义更新纯流程 Workflow 模板的输入参数。
type UpdateInput struct {
	ID               int64
	Name             string
	Description      string
	Status           consts.WorkflowStatus
	Definition       json.RawMessage
	DefaultProjectID *int64
	ExpectedVersion  *int32
}

// ListFilter 定义动态查询与统一页码分页条件（RFC 004 / Spec 001 B5）。
type ListFilter struct {
	Status    *consts.WorkflowStatus
	Keyword   string
	ProjectID *int64
	Page      int
	PageSize  int
}

// ListResult 定义页码分页列表结果。
type ListResult struct {
	Items    []Workflow
	Total    int
	Page     int
	PageSize int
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

// Create 创建初始状态为 draft、版本为 1 的纯流程 Workflow 模板；key 留空时自动生成全局唯一随机 key（Spec 001 B3）。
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
	if err := validateDefaultProjectID(ctx, in.DefaultProjectID); err != nil {
		return Workflow{}, err
	}

	row, err := dal.Get().CreateWorkflow(ctx, gen.CreateWorkflowParams{
		Key:              key,
		Name:             trimmedName,
		Description:      strings.TrimSpace(in.Description),
		Status:           int16(consts.WorkflowStatusDraft),
		Definition:       in.Definition,
		DefaultProjectID: in.DefaultProjectID,
		CreatedBy:        in.CreatedBy,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Workflow{}, errcode.Conflict("workflow key already exists")
		}
		return Workflow{}, fmt.Errorf("create workflow: %w", err)
	}
	return toDomain(row), nil
}

// GetByID 按主键查询 Workflow 模板（Spec 001 B4）。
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

// List 使用 squirrel 动态拼接可选过滤条件（status / keyword / project_id），按 (created_at DESC, id DESC) 执行统一页码分页（Spec 001 B5）。
func (s *workflowService) List(ctx context.Context, filter ListFilter) (ListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return ListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	page := filter.Page
	if page == 0 {
		page = 1
	}
	if page < 0 {
		return ListResult{}, errcode.InvalidParam("page must be a positive integer")
	}
	pageSize := filter.PageSize
	if pageSize == 0 {
		pageSize = defaultPageSize
	}
	if pageSize < 1 || pageSize > maxPageSize {
		return ListResult{}, errcode.InvalidParam("page_size must be between 1 and 100")
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	countQB := psql.Select("COUNT(*)").From("workflows")
	qb := psql.Select(
		"id", "key", "name", "description", "status", "definition", "version",
		"default_project_id", "created_by", "created_at", "updated_at",
	).From("workflows")

	if filter.Status != nil {
		cond := sq.Eq{"status": int16(*filter.Status)}
		countQB = countQB.Where(cond)
		qb = qb.Where(cond)
	}
	if filter.ProjectID != nil {
		cond := sq.Eq{"default_project_id": *filter.ProjectID}
		countQB = countQB.Where(cond)
		qb = qb.Where(cond)
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		pattern := "%" + kw + "%"
		cond := sq.Or{
			sq.ILike{"key": pattern},
			sq.ILike{"name": pattern},
		}
		countQB = countQB.Where(cond)
		qb = qb.Where(cond)
	}

	countSQL, countArgs, err := countQB.ToSql()
	if err != nil {
		return ListResult{}, fmt.Errorf("build count workflows sql: %w", err)
	}
	var total int
	if err := pool.QueryRow(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return ListResult{}, fmt.Errorf("count workflows: %w", err)
	}

	offset := uint64((page - 1) * pageSize)
	qb = qb.OrderBy("created_at DESC", "id DESC").Limit(uint64(pageSize)).Offset(offset)

	querySQL, args, err := qb.ToSql()
	if err != nil {
		return ListResult{}, fmt.Errorf("build list workflows sql: %w", err)
	}

	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("query workflows: %w", err)
	}
	defer rows.Close()

	items := make([]Workflow, 0, pageSize)
	for rows.Next() {
		var r gen.Workflow
		if err := rows.Scan(
			&r.ID, &r.Key, &r.Name, &r.Description, &r.Status,
			&r.Definition, &r.Version, &r.DefaultProjectID,
			&r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return ListResult{}, fmt.Errorf("scan workflow row: %w", err)
		}
		items = append(items, toDomain(r))
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate workflow rows: %w", err)
	}

	return ListResult{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// Update 更新纯流程 Workflow 模板并自增版本号；发布为 active 时执行完整静态与 DAG 预检（Spec 001 B6）。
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
	if err := validateDefaultProjectID(ctx, in.DefaultProjectID); err != nil {
		return Workflow{}, err
	}
	if in.Status == consts.WorkflowStatusActive {
		// 发布纯模板时校验三节点定义、Agent 存在性、权限收紧、write_paths 与单 Run 线性可写约束（不绑定具体 Worker）。
		if _, _, err := ResolveBindingsFromDAL(ctx, nil, in.Definition); err != nil {
			return Workflow{}, err
		}
	}

	if in.ExpectedVersion != nil {
		if *in.ExpectedVersion <= 0 {
			return Workflow{}, errcode.InvalidParam("expected_version must be positive")
		}
		row, err := dal.Get().UpdateWorkflowIfVersion(ctx, gen.UpdateWorkflowIfVersionParams{
			ID:               in.ID,
			Name:             trimmedName,
			Description:      strings.TrimSpace(in.Description),
			Status:           int16(in.Status),
			Definition:       in.Definition,
			DefaultProjectID: in.DefaultProjectID,
			Version:          *in.ExpectedVersion,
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
		ID:               in.ID,
		Name:             trimmedName,
		Description:      strings.TrimSpace(in.Description),
		Status:           int16(in.Status),
		Definition:       in.Definition,
		DefaultProjectID: in.DefaultProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Workflow{}, errcode.NotFound("workflow not found")
		}
		return Workflow{}, fmt.Errorf("update workflow %d: %w", in.ID, err)
	}
	return toDomain(row), nil
}

func validateDefaultProjectID(ctx context.Context, projectID *int64) error {
	if projectID == nil {
		return nil
	}
	if *projectID <= 0 {
		return errcode.InvalidParam("invalid default_project_id")
	}
	if _, err := dal.Get().GetProjectByID(ctx, *projectID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcode.InvalidParam(fmt.Sprintf("default_project_id %d not found", *projectID))
		}
		return fmt.Errorf("lookup default_project_id %d: %w", *projectID, err)
	}
	return nil
}

func toDomain(r gen.Workflow) Workflow {
	def := make(json.RawMessage, len(r.Definition))
	copy(def, r.Definition)
	return Workflow{
		ID:               r.ID,
		Key:              r.Key,
		Name:             r.Name,
		Description:      r.Description,
		Status:           consts.WorkflowStatus(r.Status),
		Definition:       def,
		Version:          r.Version,
		DefaultProjectID: r.DefaultProjectID,
		CreatedBy:        r.CreatedBy,
		CreatedAt:        r.CreatedAt,
		UpdatedAt:        r.UpdatedAt,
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
