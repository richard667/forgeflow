package skill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/utils"
)

const pgUniqueViolCode = "23505"

var skillKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,63}$`)

// SkillFile 表示 Skill 附带的脚本或参考文档文件。
type SkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Skill 表示遵循 SKILL.md 规范的平台托管技能领域模型（Spec 005）。
type Skill struct {
	ID          int64
	Key         string
	Name        string
	Description string
	Content     string
	Files       []SkillFile
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// CreateInput 定义创建 Skill 的输入参数。
type CreateInput struct {
	Key         string
	Name        string
	Description string
	Content     string
	Files       []SkillFile
	CreatedBy   string
}

// UpdateInput 定义更新 Skill 的输入参数。
type UpdateInput struct {
	ID          int64
	Name        string
	Description string
	Content     string
	Files       []SkillFile
}

// ListFilter 定义 Skill 列表过滤条件。
type ListFilter struct {
	Keyword string
}

// ListResult 定义全量 Skill 列表结果。
type ListResult struct {
	Items []Skill
	Total int
}

// SkillService 定义 Skill 管理领域服务接口。
type SkillService interface {
	Create(ctx context.Context, in CreateInput) (Skill, error)
	GetByID(ctx context.Context, id int64) (Skill, error)
	GetByKey(ctx context.Context, key string) (Skill, error)
	List(ctx context.Context, filter ListFilter) (ListResult, error)
	Update(ctx context.Context, in UpdateInput) (Skill, error)
	Delete(ctx context.Context, id int64) error
}

type skillService struct{}

// NewSkillService 构造 Skill 管理领域服务。
func NewSkillService() SkillService {
	return &skillService{}
}

// Create 创建标准 Skill（Spec 005 B1）；key 留空时自动生成全局唯一随机 key。
func (s *skillService) Create(ctx context.Context, in CreateInput) (Skill, error) {
	key := strings.TrimSpace(in.Key)
	if key == "" {
		key = utils.GenerateRandomKey("skill")
	}
	if !skillKeyPattern.MatchString(key) {
		return Skill{}, errcode.InvalidParam("key must be 2-64 chars of letters, digits, '-' or '_'")
	}
	name, content, filesJSON, err := validateSkillFields(in.Name, in.Content, in.Files)
	if err != nil {
		return Skill{}, errcode.InvalidParam(err.Error())
	}

	row, err := dal.Get().CreateSkill(ctx, gen.CreateSkillParams{
		Key:         key,
		Name:        name,
		Description: strings.TrimSpace(in.Description),
		Content:     content,
		Files:       filesJSON,
		CreatedBy:   in.CreatedBy,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Skill{}, errcode.Conflict("skill key already exists")
		}
		return Skill{}, fmt.Errorf("create skill: %w", err)
	}
	return toDomain(row), nil
}

// GetByID 按 ID 查询 Skill（Spec 005 B3）。
func (s *skillService) GetByID(ctx context.Context, id int64) (Skill, error) {
	if id <= 0 {
		return Skill{}, errcode.InvalidParam("invalid skill id")
	}
	row, err := dal.Get().GetSkillByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Skill{}, errcode.NotFound("skill not found")
		}
		return Skill{}, fmt.Errorf("get skill %d: %w", id, err)
	}
	return toDomain(row), nil
}

// GetByKey 按唯一 key 查询 Skill。
func (s *skillService) GetByKey(ctx context.Context, key string) (Skill, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return Skill{}, errcode.InvalidParam("skill key is required")
	}
	row, err := dal.Get().GetSkillByKey(ctx, k)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Skill{}, errcode.NotFound(fmt.Sprintf("skill %q not found", k))
		}
		return Skill{}, fmt.Errorf("get skill %q: %w", k, err)
	}
	return toDomain(row), nil
}

// List 按 (created_at DESC, id DESC) 返回全部匹配 Skill（Spec 005 B2）。
func (s *skillService) List(ctx context.Context, filter ListFilter) (ListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return ListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	qb := psql.Select(
		"id", "key", "name", "description", "content", "files", "created_by", "created_at", "updated_at",
	).From("skills")

	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		pattern := "%" + kw + "%"
		qb = qb.Where(sq.Or{
			sq.ILike{"key": pattern},
			sq.ILike{"name": pattern},
			sq.ILike{"description": pattern},
		})
	}
	qb = qb.OrderBy("created_at DESC", "id DESC")

	querySQL, args, err := qb.ToSql()
	if err != nil {
		return ListResult{}, fmt.Errorf("build list skills sql: %w", err)
	}

	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("query skills: %w", err)
	}
	defer rows.Close()

	items := make([]Skill, 0)
	for rows.Next() {
		var r gen.Skill
		if err := rows.Scan(
			&r.ID, &r.Key, &r.Name, &r.Description, &r.Content, &r.Files,
			&r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return ListResult{}, fmt.Errorf("scan skill row: %w", err)
		}
		items = append(items, toDomain(r))
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate skill rows: %w", err)
	}
	return ListResult{Items: items, Total: len(items)}, nil
}

// Update 更新指定 Skill（Spec 005 B3）。
func (s *skillService) Update(ctx context.Context, in UpdateInput) (Skill, error) {
	if in.ID <= 0 {
		return Skill{}, errcode.InvalidParam("invalid skill id")
	}
	name, content, filesJSON, err := validateSkillFields(in.Name, in.Content, in.Files)
	if err != nil {
		return Skill{}, errcode.InvalidParam(err.Error())
	}

	row, err := dal.Get().UpdateSkill(ctx, gen.UpdateSkillParams{
		ID:          in.ID,
		Name:        name,
		Description: strings.TrimSpace(in.Description),
		Content:     content,
		Files:       filesJSON,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Skill{}, errcode.NotFound("skill not found")
		}
		return Skill{}, fmt.Errorf("update skill %d: %w", in.ID, err)
	}
	return toDomain(row), nil
}

// Delete 删除指定 Skill 并级联清理关联关系（Spec 005 B4）。
func (s *skillService) Delete(ctx context.Context, id int64) error {
	if id <= 0 {
		return errcode.InvalidParam("invalid skill id")
	}
	affected, err := dal.Get().DeleteSkill(ctx, id)
	if err != nil {
		return fmt.Errorf("delete skill %d: %w", id, err)
	}
	if affected == 0 {
		return errcode.NotFound("skill not found")
	}
	return nil
}

func validateSkillFields(name, content string, files []SkillFile) (string, string, []byte, error) {
	n := strings.TrimSpace(name)
	if n == "" || utf8.RuneCountInString(n) > 128 {
		return "", "", nil, errors.New("name is required and must be <= 128 chars")
	}
	c := strings.TrimSpace(content)
	if c == "" {
		return "", "", nil, errors.New("content (SKILL.md) is required")
	}

	normalized := make([]SkillFile, 0, len(files))
	// F17: 路径树去重与父子冲突校验忽略大小写，兼容 macOS/Windows 不区分大小写文件系统。
	seen := make(map[string]string, len(files)+1)
	seen["skill.md"] = "SKILL.md"
	for _, f := range files {
		cleanPath, err := sanitizeSkillRelativePath(f.Path)
		if err != nil {
			return "", "", nil, err
		}
		lowerPath := strings.ToLower(cleanPath)
		if existing, dup := seen[lowerPath]; dup {
			return "", "", nil, fmt.Errorf("duplicate or reserved skill file path %q (conflicts with %q)", cleanPath, existing)
		}
		// R36/F17: 校验路径树冲突（避免 a 与 a/b、Ref 与 ref/a 或 skill.md/foo 同存导致物化目录/文件冲突）。
		for existingLower, existingOrig := range seen {
			if strings.HasPrefix(lowerPath, existingLower+"/") || strings.HasPrefix(existingLower, lowerPath+"/") {
				return "", "", nil, fmt.Errorf("skill file path %q conflicts with %q", cleanPath, existingOrig)
			}
		}
		seen[lowerPath] = cleanPath
		normalized = append(normalized, SkillFile{
			Path:    cleanPath,
			Content: f.Content,
		})
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return "", "", nil, fmt.Errorf("marshal skill files: %w", err)
	}
	return n, c, raw, nil
}

func sanitizeSkillRelativePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("skill file path cannot be empty")
	}
	if strings.Contains(p, "\\") {
		return "", fmt.Errorf("skill file path %q must use forward slashes", p)
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("skill file path %q must be relative", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("skill file path %q contains path traversal '..'", p)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "../") || cleaned == ".." || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid skill file path %q", p)
	}
	if strings.EqualFold(cleaned, "SKILL.md") {
		return "", errors.New("SKILL.md must be provided in top-level content field, not in files")
	}
	return cleaned, nil
}

func toDomain(r gen.Skill) Skill {
	files := make([]SkillFile, 0)
	if len(r.Files) > 0 {
		_ = json.Unmarshal(r.Files, &files)
	}
	return Skill{
		ID:          r.ID,
		Key:         r.Key,
		Name:        r.Name,
		Description: r.Description,
		Content:     r.Content,
		Files:       files,
		CreatedBy:   r.CreatedBy,
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolCode
}
