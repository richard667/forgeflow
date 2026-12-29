package worker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"github.com/richard667/forgeflow/pkg/discovery"
)

const (
	defaultEnrollTTL = 15 * time.Minute
)

// Worker 表示已注册的本地或远程执行节点领域模型（Spec 004）。
type Worker struct {
	ID              int64
	Name            string
	Status          string // online | offline | revoked
	IsBuiltin       bool
	Revoked         bool
	Labels          []string
	HostInfo        map[string]any
	WorkRoot        string
	Runtimes        []discovery.RuntimeInfo
	LastHeartbeatAt time.Time
	CreatedBy       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// CreateEnrollTokenInput 定义生成一次性接入 Token 的请求参数。
type CreateEnrollTokenInput struct {
	Note      string
	Labels    []string
	ServerURL string
	CreatedBy string
}

// EnrollTokenResult 表示新生成的一次性接入 Token 与启动命令。
type EnrollTokenResult struct {
	ID             int64
	Token          string
	Note           string
	Labels         []string
	ExpiresAt      time.Time
	InstallCommand string
}

// EnrollInput 定义远程 Worker 使用一次性 Token 完成注册的输入参数。
type EnrollInput struct {
	EnrollToken string
	Name        string
	Labels      []string
	HostInfo    map[string]any
	WorkRoot    string
	Runtimes    []discovery.RuntimeInfo
}

// EnrollResult 表示 Worker 注册成功返回的持久化凭证与节点信息。
type EnrollResult struct {
	WorkerID    int64
	WorkerToken string
	Worker      Worker
}

// HeartbeatInput 定义 Worker 心跳与 CLI 发现上报输入。
type HeartbeatInput struct {
	WorkerID int64
	Labels   []string
	HostInfo map[string]any
	WorkRoot string
	Runtimes []discovery.RuntimeInfo
}

// ListFilter 定义节点列表查询过滤条件。
type ListFilter struct {
	Status  string
	Keyword string
}

// ListResult 定义全量节点列表返回结果。
type ListResult struct {
	Items []Worker
	Total int
}

// WorkerService 定义 Worker 节点管理领域服务接口。
type WorkerService interface {
	CreateEnrollToken(ctx context.Context, in CreateEnrollTokenInput) (EnrollTokenResult, error)
	Enroll(ctx context.Context, in EnrollInput) (EnrollResult, error)
	Authenticate(ctx context.Context, workerID int64, rawToken string) (Worker, error)
	Heartbeat(ctx context.Context, in HeartbeatInput) (Worker, error)
	EnsureBuiltinLocal(ctx context.Context, name, workRoot string, labels []string, hostInfo map[string]any, runtimes []discovery.RuntimeInfo) (EnrollResult, error)
	GetByID(ctx context.Context, id int64) (Worker, error)
	List(ctx context.Context, filter ListFilter) (ListResult, error)
	Revoke(ctx context.Context, id int64) (Worker, error)
	Delete(ctx context.Context, id int64) error
}

type workerService struct{}

// NewWorkerService 构造 Worker 领域服务。
func NewWorkerService() WorkerService {
	return &workerService{}
}

// CreateEnrollToken 生成一次性节点接入 Token 及复制即可运行的启动命令（Spec 004 B1）。
func (s *workerService) CreateEnrollToken(ctx context.Context, in CreateEnrollTokenInput) (EnrollTokenResult, error) {
	rawToken, err := generateSecureToken("ffet_")
	if err != nil {
		return EnrollTokenResult{}, fmt.Errorf("generate enroll token: %w", err)
	}
	labels := normalizeStringSlice(in.Labels)
	labelsJSON, _ := json.Marshal(labels)
	expiresAt := time.Now().Add(defaultEnrollTTL)

	row, err := dal.Get().CreateWorkerEnrollToken(ctx, gen.CreateWorkerEnrollTokenParams{
		TokenHash: hashToken(rawToken),
		Note:      strings.TrimSpace(in.Note),
		Labels:    labelsJSON,
		ExpiresAt: expiresAt,
		CreatedBy: in.CreatedBy,
	})
	if err != nil {
		return EnrollTokenResult{}, fmt.Errorf("store enroll token: %w", err)
	}

	serverURL := strings.TrimSpace(in.ServerURL)
	if serverURL == "" && config.Get() != nil {
		serverURL = strings.TrimSpace(config.Get().Worker.PublicURL)
	}
	if serverURL == "" {
		addr := ":8080"
		if config.Get() != nil && config.Get().Server.Addr != "" {
			addr = config.Get().Server.Addr
		}
		if strings.HasPrefix(addr, ":") {
			serverURL = "http://127.0.0.1" + addr
		} else {
			serverURL = "http://" + addr
		}
	}

	cmdParts := []string{
		"forgeflow-worker",
		"--server", serverURL,
		"--enroll-token", rawToken,
	}
	if len(labels) > 0 {
		cmdParts = append(cmdParts, "--labels", strings.Join(labels, ","))
	}

	return EnrollTokenResult{
		ID:             row.ID,
		Token:          rawToken,
		Note:           row.Note,
		Labels:         labels,
		ExpiresAt:      row.ExpiresAt,
		InstallCommand: strings.Join(cmdParts, " "),
	}, nil
}

// Enroll 消费一次性接入 Token 注册 Worker 并签发持久 Worker 凭证（Spec 004 B2）。
func (s *workerService) Enroll(ctx context.Context, in EnrollInput) (EnrollResult, error) {
	tok := strings.TrimSpace(in.EnrollToken)
	if tok == "" {
		return EnrollResult{}, errcode.InvalidParam("enroll_token is required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 128 {
		return EnrollResult{}, errcode.InvalidParam("name is required and must be <= 128 chars")
	}

	tokenRow, err := dal.Get().GetWorkerEnrollTokenByHash(ctx, hashToken(tok))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return EnrollResult{}, errcode.InvalidParam("invalid or unknown enroll_token")
		}
		return EnrollResult{}, fmt.Errorf("lookup enroll token: %w", err)
	}
	if tokenRow.UsedAt != nil {
		return EnrollResult{}, errcode.InvalidParam("enroll_token has already been used")
	}
	if time.Now().After(tokenRow.ExpiresAt) {
		return EnrollResult{}, errcode.InvalidParam("enroll_token has expired")
	}

	var presetLabels []string
	_ = json.Unmarshal(tokenRow.Labels, &presetLabels)
	labels := mergeStringSlices(presetLabels, in.Labels)
	labelsJSON, _ := json.Marshal(labels)

	hostInfo := in.HostInfo
	if hostInfo == nil {
		hostInfo = map[string]any{}
	}
	hostJSON, _ := json.Marshal(hostInfo)

	runtimes := normalizeRuntimes(in.Runtimes)
	runtimesJSON, _ := json.Marshal(runtimes)

	workerToken, err := generateSecureToken("ffwk_")
	if err != nil {
		return EnrollResult{}, fmt.Errorf("generate worker token: %w", err)
	}

	var created gen.Worker
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		w, cErr := q.CreateWorker(ctx, gen.CreateWorkerParams{
			Name:      name,
			TokenHash: hashToken(workerToken),
			IsBuiltin: false,
			Labels:    labelsJSON,
			HostInfo:  hostJSON,
			WorkRoot:  strings.TrimSpace(in.WorkRoot),
			Runtimes:  runtimesJSON,
			CreatedBy: tokenRow.CreatedBy,
		})
		if cErr != nil {
			return cErr
		}
		consumed, uErr := q.ConsumeWorkerEnrollToken(ctx, gen.ConsumeWorkerEnrollTokenParams{
			ID:           tokenRow.ID,
			UsedWorkerID: &w.ID,
		})
		if uErr != nil {
			return uErr
		}
		if consumed == 0 {
			return errcode.InvalidParam("enroll_token has already been used or expired")
		}
		created = w
		return nil
	})
	if err != nil {
		var bizErr *errcode.Error
		if errors.As(err, &bizErr) {
			return EnrollResult{}, err
		}
		return EnrollResult{}, fmt.Errorf("enroll worker: %w", err)
	}

	return EnrollResult{
		WorkerID:    created.ID,
		WorkerToken: workerToken,
		Worker:      toDomain(created),
	}, nil
}

// Authenticate 校验 Worker 持久凭证是否有效且未被吊销（Spec 004 B3/E1）。
func (s *workerService) Authenticate(ctx context.Context, workerID int64, rawToken string) (Worker, error) {
	if workerID <= 0 || strings.TrimSpace(rawToken) == "" {
		return Worker{}, errcode.Unauthorized("missing or invalid worker credentials")
	}
	row, err := dal.Get().GetWorkerByID(ctx, workerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Worker{}, errcode.Unauthorized("invalid worker credentials")
		}
		return Worker{}, fmt.Errorf("authenticate worker %d: %w", workerID, err)
	}
	if row.Revoked {
		return Worker{}, errcode.Unauthorized("worker credentials have been revoked")
	}
	gotHash := hashToken(strings.TrimSpace(rawToken))
	if subtle.ConstantTimeCompare([]byte(gotHash), []byte(row.TokenHash)) != 1 {
		return Worker{}, errcode.Unauthorized("invalid worker credentials")
	}
	return toDomain(row), nil
}

// Heartbeat 刷新 Worker 心跳与本机发现的 CLI Runtime 列表（Spec 004 B3）。
func (s *workerService) Heartbeat(ctx context.Context, in HeartbeatInput) (Worker, error) {
	if in.WorkerID <= 0 {
		return Worker{}, errcode.InvalidParam("invalid worker id")
	}
	labelsJSON, _ := json.Marshal(normalizeStringSlice(in.Labels))
	hostInfo := in.HostInfo
	if hostInfo == nil {
		hostInfo = map[string]any{}
	}
	hostJSON, _ := json.Marshal(hostInfo)
	runtimesJSON, _ := json.Marshal(normalizeRuntimes(in.Runtimes))

	row, err := dal.Get().UpdateWorkerHeartbeat(ctx, gen.UpdateWorkerHeartbeatParams{
		ID:       in.WorkerID,
		Labels:   labelsJSON,
		HostInfo: hostJSON,
		WorkRoot: strings.TrimSpace(in.WorkRoot),
		Runtimes: runtimesJSON,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Worker{}, errcode.Unauthorized("worker not found or revoked")
		}
		return Worker{}, fmt.Errorf("update worker heartbeat %d: %w", in.WorkerID, err)
	}
	return toDomain(row), nil
}

// EnsureBuiltinLocal 确保内置本地 Worker 注册或更新凭证并上报本机 CLI。
func (s *workerService) EnsureBuiltinLocal(
	ctx context.Context,
	name, workRoot string,
	labels []string,
	hostInfo map[string]any,
	runtimes []discovery.RuntimeInfo,
) (EnrollResult, error) {
	workerToken, err := generateSecureToken("ffwk_")
	if err != nil {
		return EnrollResult{}, fmt.Errorf("generate builtin worker token: %w", err)
	}
	labelsJSON, _ := json.Marshal(normalizeStringSlice(labels))
	if hostInfo == nil {
		hostInfo = map[string]any{}
	}
	hostJSON, _ := json.Marshal(hostInfo)
	runtimesJSON, _ := json.Marshal(normalizeRuntimes(runtimes))

	existing, err := dal.Get().GetBuiltinWorker(ctx)
	if err == nil {
		updated, uErr := dal.Get().UpdateBuiltinWorkerCredential(ctx, gen.UpdateBuiltinWorkerCredentialParams{
			ID:        existing.ID,
			Name:      name,
			TokenHash: hashToken(workerToken),
			Labels:    labelsJSON,
			HostInfo:  hostJSON,
			WorkRoot:  workRoot,
			Runtimes:  runtimesJSON,
		})
		if uErr != nil {
			return EnrollResult{}, fmt.Errorf("update builtin local worker: %w", uErr)
		}
		return EnrollResult{
			WorkerID:    updated.ID,
			WorkerToken: workerToken,
			Worker:      toDomain(updated),
		}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return EnrollResult{}, fmt.Errorf("lookup builtin worker: %w", err)
	}

	created, err := dal.Get().CreateWorker(ctx, gen.CreateWorkerParams{
		Name:      name,
		TokenHash: hashToken(workerToken),
		IsBuiltin: true,
		Labels:    labelsJSON,
		HostInfo:  hostJSON,
		WorkRoot:  workRoot,
		Runtimes:  runtimesJSON,
		CreatedBy: "system",
	})
	if err != nil {
		return EnrollResult{}, fmt.Errorf("create builtin local worker: %w", err)
	}
	return EnrollResult{
		WorkerID:    created.ID,
		WorkerToken: workerToken,
		Worker:      toDomain(created),
	}, nil
}

// GetByID 按 ID 查询 Worker 详情（Spec 004 B4）。
func (s *workerService) GetByID(ctx context.Context, id int64) (Worker, error) {
	if id <= 0 {
		return Worker{}, errcode.InvalidParam("invalid worker id")
	}
	row, err := dal.Get().GetWorkerByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Worker{}, errcode.NotFound("worker not found")
		}
		return Worker{}, fmt.Errorf("get worker %d: %w", id, err)
	}
	return toDomain(row), nil
}

// List 查询全部 Worker 列表并按心跳实时计算 online/offline/revoked 状态（Spec 004 B4）。
func (s *workerService) List(ctx context.Context, filter ListFilter) (ListResult, error) {
	pool := dal.Pool()
	if pool == nil {
		return ListResult{}, errcode.ServiceUnavailable("database pool not initialized", nil)
	}

	statusFilter := strings.TrimSpace(filter.Status)
	if statusFilter != "" && statusFilter != "online" && statusFilter != "offline" && statusFilter != "revoked" {
		return ListResult{}, errcode.InvalidParam(fmt.Sprintf("invalid worker status filter: %q", statusFilter))
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	qb := psql.Select(
		"id", "name", "token_hash", "is_builtin", "revoked", "labels", "host_info",
		"work_root", "runtimes", "last_heartbeat_at", "created_by", "created_at", "updated_at",
	).From("workers")

	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		qb = qb.Where(sq.ILike{"name": "%" + kw + "%"})
	}
	qb = qb.OrderBy("created_at DESC", "id DESC")

	querySQL, args, err := qb.ToSql()
	if err != nil {
		return ListResult{}, fmt.Errorf("build list workers sql: %w", err)
	}

	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("query workers: %w", err)
	}
	defer rows.Close()

	items := make([]Worker, 0)
	for rows.Next() {
		var r gen.Worker
		if err := rows.Scan(
			&r.ID, &r.Name, &r.TokenHash, &r.IsBuiltin, &r.Revoked, &r.Labels, &r.HostInfo,
			&r.WorkRoot, &r.Runtimes, &r.LastHeartbeatAt, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return ListResult{}, fmt.Errorf("scan worker row: %w", err)
		}
		w := toDomain(r)
		if statusFilter != "" && w.Status != statusFilter {
			continue
		}
		items = append(items, w)
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, fmt.Errorf("iterate worker rows: %w", err)
	}

	return ListResult{Items: items, Total: len(items)}, nil
}

// Revoke 吊销指定 Worker 的访问凭证并同步取消该节点上滞留的排队/在途任务（R05 / Spec 004 B4）。
func (s *workerService) Revoke(ctx context.Context, id int64) (Worker, error) {
	if id <= 0 {
		return Worker{}, errcode.InvalidParam("invalid worker id")
	}
	var revokedRow gen.Worker
	err := dal.WithTx(ctx, func(q gen.Querier) error {
		row, rErr := q.RevokeWorker(ctx, id)
		if rErr != nil {
			return rErr
		}
		if cErr := q.CancelWorkerTasksByWorkerID(ctx, id); cErr != nil {
			return fmt.Errorf("cancel tasks for revoked worker %d: %w", id, cErr)
		}
		revokedRow = row
		return nil
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Worker{}, errcode.NotFound("worker not found")
		}
		return Worker{}, fmt.Errorf("revoke worker %d: %w", id, err)
	}
	return toDomain(revokedRow), nil
}

// Delete 删除指定 Worker；在同一事务内校验内置节点与全部引用（含 workflows/agents/active_runs/assistant_sessions，R05/R26/F17）。
func (s *workerService) Delete(ctx context.Context, id int64) error {
	if id <= 0 {
		return errcode.InvalidParam("invalid worker id")
	}

	var affected int64
	err := dal.WithTx(ctx, func(q gen.Querier) error {
		w, lErr := q.GetWorkerByID(ctx, id)
		if lErr != nil {
			if errors.Is(lErr, pgx.ErrNoRows) {
				return errcode.NotFound("worker not found")
			}
			return fmt.Errorf("lookup worker %d: %w", id, lErr)
		}
		if w.IsBuiltin {
			return errcode.Conflict("builtin local worker cannot be deleted")
		}
		refs, rErr := q.CountWorkerReferences(ctx, &id)
		if rErr != nil {
			return fmt.Errorf("count references for worker %d: %w", id, rErr)
		}
		if refs.WorkflowCount > 0 || refs.AgentCount > 0 || refs.ActiveRunCount > 0 || refs.SessionCount > 0 {
			return errcode.Conflict(fmt.Sprintf(
				"worker %q is still referenced (workflows=%d, agents=%d, active_runs=%d, assistant_sessions=%d); unbind or finish them before deleting",
				w.Name, refs.WorkflowCount, refs.AgentCount, refs.ActiveRunCount, refs.SessionCount,
			))
		}
		if cErr := q.CancelWorkerTasksByWorkerID(ctx, id); cErr != nil {
			return cErr
		}
		n, dErr := q.DeleteWorker(ctx, id)
		if dErr != nil {
			return dErr
		}
		affected = n
		return nil
	})
	if err != nil {
		return err
	}
	if affected == 0 {
		return errcode.NotFound("worker not found")
	}
	return nil
}

func computeStatus(revoked bool, lastHeartbeat time.Time) string {
	if revoked {
		return "revoked"
	}
	timeout := 45 * time.Second
	if config.Get() != nil {
		timeout = config.Get().Worker.HeartbeatTimeout()
	}
	if time.Since(lastHeartbeat) <= timeout {
		return "online"
	}
	return "offline"
}

func toDomain(r gen.Worker) Worker {
	labels := make([]string, 0)
	if len(r.Labels) > 0 {
		_ = json.Unmarshal(r.Labels, &labels)
	}
	hostInfo := make(map[string]any)
	if len(r.HostInfo) > 0 {
		_ = json.Unmarshal(r.HostInfo, &hostInfo)
	}
	runtimes := make([]discovery.RuntimeInfo, 0)
	if len(r.Runtimes) > 0 {
		_ = json.Unmarshal(r.Runtimes, &runtimes)
	}
	return Worker{
		ID:              r.ID,
		Name:            r.Name,
		Status:          computeStatus(r.Revoked, r.LastHeartbeatAt),
		IsBuiltin:       r.IsBuiltin,
		Revoked:         r.Revoked,
		Labels:          labels,
		HostInfo:        hostInfo,
		WorkRoot:        r.WorkRoot,
		Runtimes:        runtimes,
		LastHeartbeatAt: r.LastHeartbeatAt,
		CreatedBy:       r.CreatedBy,
		CreatedAt:       r.CreatedAt,
		UpdatedAt:       r.UpdatedAt,
	}
}

func generateSecureToken(prefix string) (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func normalizeStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, item := range in {
		v := strings.TrimSpace(item)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func mergeStringSlices(a, b []string) []string {
	merged := make([]string, 0, len(a)+len(b))
	merged = append(merged, a...)
	merged = append(merged, b...)
	return normalizeStringSlice(merged)
}

func normalizeRuntimes(in []discovery.RuntimeInfo) []discovery.RuntimeInfo {
	out := make([]discovery.RuntimeInfo, 0, len(in))
	for _, rt := range in {
		ct := strings.TrimSpace(rt.CLIType)
		if ct == "" {
			continue
		}
		out = append(out, discovery.RuntimeInfo{
			CLIType:       ct,
			BinaryPath:    strings.TrimSpace(rt.BinaryPath),
			Version:       strings.TrimSpace(rt.Version),
			Available:     rt.Available,
			CustomCommand: strings.TrimSpace(rt.CustomCommand),
		})
	}
	return out
}
