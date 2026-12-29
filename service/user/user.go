package user

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/dal/gen"
	"golang.org/x/crypto/bcrypt"
)

const (
	minPasswordBytes = 8
	maxPasswordBytes = 72
	bcryptCost       = bcrypt.DefaultCost
	pgUniqueViolCode = "23505"
)

var (
	usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,31}$`)
	dummyHashOnce   sync.Once
	dummyBcryptHash []byte
)

func getDummyBcryptHash() []byte {
	dummyHashOnce.Do(func() {
		h, err := bcrypt.GenerateFromPassword([]byte("forgeflow-dummy-timing-guard-password"), bcryptCost)
		if err != nil {
			panic(fmt.Errorf("init dummy bcrypt hash: %w", err))
		}
		dummyBcryptHash = h
	})
	return dummyBcryptHash
}

// User 表示团队成员的领域模型（不含密码哈希）。
type User struct {
	ID           int64
	Username     string
	DisplayName  string
	Role         string
	Disabled     bool
	TokenVersion int64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// CreateInput 定义管理员创建团队成员的输入参数。
type CreateInput struct {
	Username    string
	DisplayName string
	Password    string
	Role        string
}

// UpdateInput 定义管理员更新团队成员的输入参数。
type UpdateInput struct {
	ID          int64
	DisplayName string
	Role        string
	Disabled    bool
	Password    string // 非空时重置密码并递增 token_version
}

// UserService 定义团队成员管理、认证与初始管理员种子领域服务接口（RFC 004 / Spec 001）。
type UserService interface {
	EnsureSeedAdmin(ctx context.Context) error
	Authenticate(ctx context.Context, username, password string) (User, error)
	GetByID(ctx context.Context, id int64) (User, error)
	ChangeOwnPassword(ctx context.Context, userID int64, oldPassword, newPassword string) (User, error)
	Create(ctx context.Context, in CreateInput) (User, error)
	List(ctx context.Context) ([]User, error)
	Update(ctx context.Context, in UpdateInput) (User, error)
	Delete(ctx context.Context, actorUserID, targetUserID int64) error
}

type userService struct {
	seedMu sync.Mutex
	seeded bool
}

// NewUserService 构造团队成员领域服务。
func NewUserService() UserService {
	// 预先生成哑哈希，避免首次登录未命中时产生额外延迟。
	_ = getDummyBcryptHash()
	return &userService{}
}

// EnsureSeedAdmin 在 users 表为空时幂等初始化默认 admin 账号（可在启动或 /readyz 懒重试）。
func (s *userService) EnsureSeedAdmin(ctx context.Context) error {
	s.seedMu.Lock()
	defer s.seedMu.Unlock()
	if s.seeded {
		return nil
	}
	if dal.Get() == nil {
		return errcode.ServiceUnavailable("database not initialized", nil)
	}
	cnt, err := dal.Get().CountUsers(ctx)
	if err != nil {
		return fmt.Errorf("count users for seed admin: %w", err)
	}
	if cnt > 0 {
		s.seeded = true
		return nil
	}

	authCfg := config.Get().Auth
	uname := strings.ToLower(strings.TrimSpace(authCfg.AdminUsername))
	if !usernamePattern.MatchString(uname) {
		uname = "admin"
	}
	pw := authCfg.AdminPassword
	if err := validatePasswordBytes(pw); err != nil {
		return fmt.Errorf("invalid seed admin password: %w", err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcryptCost)
	if err != nil {
		return fmt.Errorf("hash seed admin password: %w", err)
	}
	if err := dal.Get().CreateSeedAdminIfMissing(ctx, gen.CreateSeedAdminIfMissingParams{
		Username:     uname,
		DisplayName:  "Administrator",
		PasswordHash: string(hash),
	}); err != nil {
		return fmt.Errorf("seed admin user: %w", err)
	}
	s.seeded = true
	return nil
}

// Authenticate 校验用户名密码（大小写不敏感、防时序侧信道、统一模糊 401 错误）。
func (s *userService) Authenticate(ctx context.Context, username, password string) (User, error) {
	if err := s.EnsureSeedAdmin(ctx); err != nil {
		return User{}, errcode.ServiceUnavailable("database not ready", err)
	}
	uname := strings.ToLower(strings.TrimSpace(username))
	if uname == "" || password == "" {
		return User{}, errcode.InvalidParam("username and password are required")
	}

	row, err := dal.Get().GetUserByUsername(ctx, uname)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// 防时序侧信道：未命中用户仍执行一次固定成本的 bcrypt 比较。
			_ = bcrypt.CompareHashAndPassword(getDummyBcryptHash(), []byte(truncateForDummy(password)))
			return User{}, errcode.Unauthorized("invalid username or password")
		}
		return User{}, fmt.Errorf("lookup user %q: %w", uname, err)
	}

	// bcrypt 仅支持 <= 72 字节输入；超长密码绝不静默截断，直接走失败分支。
	if len(password) > maxPasswordBytes {
		_ = bcrypt.CompareHashAndPassword(getDummyBcryptHash(), []byte("oversized-password"))
		return User{}, errcode.Unauthorized("invalid username or password")
	}
	if cmpErr := bcrypt.CompareHashAndPassword([]byte(row.PasswordHash), []byte(password)); cmpErr != nil {
		return User{}, errcode.Unauthorized("invalid username or password")
	}
	if row.Disabled {
		return User{}, errcode.Unauthorized("invalid username or password")
	}
	return toDomain(row), nil
}

// GetByID 按 ID 查询用户。
func (s *userService) GetByID(ctx context.Context, id int64) (User, error) {
	if id <= 0 {
		return User{}, errcode.InvalidParam("invalid user id")
	}
	row, err := dal.Get().GetUserByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, errcode.NotFound("user not found")
		}
		return User{}, fmt.Errorf("get user %d: %w", id, err)
	}
	return toDomain(row), nil
}

// ChangeOwnPassword 校验旧密码后更新当前用户密码并递增 token_version（Spec 001 B8）。
func (s *userService) ChangeOwnPassword(ctx context.Context, userID int64, oldPassword, newPassword string) (User, error) {
	if userID <= 0 {
		return User{}, errcode.Unauthorized("unauthorized")
	}
	if oldPassword == "" {
		return User{}, errcode.InvalidParam("old_password is required")
	}
	if err := validatePasswordBytes(newPassword); err != nil {
		return User{}, errcode.InvalidParam(err.Error())
	}
	row, err := dal.Get().GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, errcode.Unauthorized("unauthorized")
		}
		return User{}, fmt.Errorf("load user %d for password change: %w", userID, err)
	}
	if len(oldPassword) > maxPasswordBytes || bcrypt.CompareHashAndPassword([]byte(row.PasswordHash), []byte(oldPassword)) != nil {
		return User{}, errcode.InvalidParam("old_password is incorrect")
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcryptCost)
	if err != nil {
		return User{}, fmt.Errorf("hash new password: %w", err)
	}
	updated, err := dal.Get().UpdateUserPassword(ctx, gen.UpdateUserPasswordParams{
		ID:           userID,
		PasswordHash: string(newHash),
	})
	if err != nil {
		return User{}, fmt.Errorf("update user %d password: %w", userID, err)
	}
	return toDomain(updated), nil
}

// Create 管理员创建新团队成员（Spec 001 B9）。
func (s *userService) Create(ctx context.Context, in CreateInput) (User, error) {
	uname := strings.ToLower(strings.TrimSpace(in.Username))
	if !usernamePattern.MatchString(uname) {
		return User{}, errcode.InvalidParam("username must be 2-32 lowercase alphanumeric chars, '.', '_' or '-' starting with alphanumeric")
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" || len([]rune(displayName)) > 128 {
		return User{}, errcode.InvalidParam("display_name is required and must be 1-128 characters after trimming")
	}
	if err := validatePasswordBytes(in.Password); err != nil {
		return User{}, errcode.InvalidParam(err.Error())
	}
	role, err := consts.ParseUserRole(strings.TrimSpace(in.Role))
	if err != nil {
		return User{}, errcode.InvalidParam(err.Error())
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcryptCost)
	if err != nil {
		return User{}, fmt.Errorf("hash password: %w", err)
	}
	row, err := dal.Get().CreateUser(ctx, gen.CreateUserParams{
		Username:     uname,
		DisplayName:  displayName,
		PasswordHash: string(hash),
		Role:         role,
		Disabled:     false,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return User{}, errcode.Conflict("username already exists")
		}
		return User{}, fmt.Errorf("create user %q: %w", uname, err)
	}
	return toDomain(row), nil
}

// List 返回全量团队成员列表（按创建时间倒序）。
func (s *userService) List(ctx context.Context) ([]User, error) {
	rows, err := dal.Get().ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	out := make([]User, 0, len(rows))
	for _, r := range rows {
		out = append(out, toDomain(r))
	}
	return out, nil
}

// Update 管理员更新团队成员，角色/禁用状态/密码变更自动递增 token_version，且禁止降级或禁用最后一名活跃管理员。
func (s *userService) Update(ctx context.Context, in UpdateInput) (User, error) {
	if in.ID <= 0 {
		return User{}, errcode.InvalidParam("invalid user id")
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" || len([]rune(displayName)) > 128 {
		return User{}, errcode.InvalidParam("display_name is required and must be 1-128 characters after trimming")
	}
	role, err := consts.ParseUserRole(strings.TrimSpace(in.Role))
	if err != nil {
		return User{}, errcode.InvalidParam(err.Error())
	}
	var newPasswordHash string
	if in.Password != "" {
		if err := validatePasswordBytes(in.Password); err != nil {
			return User{}, errcode.InvalidParam(err.Error())
		}
		h, hErr := bcrypt.GenerateFromPassword([]byte(in.Password), bcryptCost)
		if hErr != nil {
			return User{}, fmt.Errorf("hash reset password: %w", hErr)
		}
		newPasswordHash = string(h)
	}

	var updated gen.User
	err = dal.WithTx(ctx, func(q gen.Querier) error {
		cur, gErr := q.GetUserByIDForUpdate(ctx, in.ID)
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return errcode.NotFound("user not found")
			}
			return fmt.Errorf("lock user %d: %w", in.ID, gErr)
		}

		// 若目标当前为活跃 admin 且本次操作将其降级或禁用，必须在锁下校验是否还存在其他活跃 admin。
		isCurrentlyActiveAdmin := cur.Role == consts.UserRoleAdmin && !cur.Disabled
		willRemainActiveAdmin := role == consts.UserRoleAdmin && !in.Disabled
		if isCurrentlyActiveAdmin && !willRemainActiveAdmin {
			activeAdmins, lErr := q.ListActiveAdminsForUpdate(ctx)
			if lErr != nil {
				return fmt.Errorf("lock active admins: %w", lErr)
			}
			if len(activeAdmins) <= 1 {
				return errcode.Conflict("cannot demote or disable the last active admin")
			}
		}

		pwHash := cur.PasswordHash
		nextVer := cur.TokenVersion
		if newPasswordHash != "" {
			pwHash = newPasswordHash
			nextVer++
		} else if cur.Role != role || cur.Disabled != in.Disabled {
			nextVer++
		}

		uRow, uErr := q.UpdateUser(ctx, gen.UpdateUserParams{
			ID:           in.ID,
			DisplayName:  displayName,
			Role:         role,
			Disabled:     in.Disabled,
			PasswordHash: pwHash,
			TokenVersion: nextVer,
		})
		if uErr != nil {
			return fmt.Errorf("update user %d: %w", in.ID, uErr)
		}
		updated = uRow
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return toDomain(updated), nil
}

// Delete 管理员删除团队成员（禁止删除自身或最后一名活跃管理员）。
func (s *userService) Delete(ctx context.Context, actorUserID, targetUserID int64) error {
	if targetUserID <= 0 {
		return errcode.InvalidParam("invalid user id")
	}
	if actorUserID == targetUserID {
		return errcode.Conflict("cannot delete your own account")
	}
	return dal.WithTx(ctx, func(q gen.Querier) error {
		cur, gErr := q.GetUserByIDForUpdate(ctx, targetUserID)
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return errcode.NotFound("user not found")
			}
			return fmt.Errorf("lock user %d for delete: %w", targetUserID, gErr)
		}
		if cur.Role == consts.UserRoleAdmin && !cur.Disabled {
			activeAdmins, lErr := q.ListActiveAdminsForUpdate(ctx)
			if lErr != nil {
				return fmt.Errorf("lock active admins: %w", lErr)
			}
			if len(activeAdmins) <= 1 {
				return errcode.Conflict("cannot delete the last active admin")
			}
		}
		// Spec 006 I2 / RFC 002 G4: 删除用户前先取消该用户所有在途 assistant_turn 控制任务，再级联删除其会话。
		if cErr := q.CancelControlTasksByOwnerUserID(ctx, strconv.FormatInt(targetUserID, 10)); cErr != nil {
			return fmt.Errorf("cancel active assistant turns for user %d: %w", targetUserID, cErr)
		}
		affected, dErr := q.DeleteUser(ctx, targetUserID)
		if dErr != nil {
			return fmt.Errorf("delete user %d: %w", targetUserID, dErr)
		}
		if affected == 0 {
			return errcode.NotFound("user not found")
		}
		return nil
	})
}

func validatePasswordBytes(pw string) error {
	n := len(pw)
	if n < minPasswordBytes || n > maxPasswordBytes {
		return fmt.Errorf("password must be %d-%d UTF-8 bytes", minPasswordBytes, maxPasswordBytes)
	}
	return nil
}

func truncateForDummy(pw string) string {
	if len(pw) > maxPasswordBytes {
		return pw[:maxPasswordBytes]
	}
	return pw
}

func toDomain(r gen.User) User {
	return User{
		ID:           r.ID,
		Username:     r.Username,
		DisplayName:  r.DisplayName,
		Role:         r.Role,
		Disabled:     r.Disabled,
		TokenVersion: r.TokenVersion,
		CreatedAt:    r.CreatedAt,
		UpdatedAt:    r.UpdatedAt,
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolCode
}
