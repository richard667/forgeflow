package dal

import (
	"context"
	"errors"
	"sync"

	"github.com/richard667/forgeflow/dal/gen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	once sync.Once
	q    gen.Querier
	pool *pgxpool.Pool
)

// Init 用 DSN 初始化 pgxpool 与 queries 单例。启动期初始化失败允许直接 panic。
func Init(ctx context.Context, dsn string, maxConns int32) {
	once.Do(func() {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			panic(err)
		}
		if maxConns > 0 {
			cfg.MaxConns = maxConns
		}
		pool, err = pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			panic(err)
		}
		q = gen.New(pool)
	})
}

// Get 获取 sqlc 查询接口单例；未 Init 时返回 nil。
func Get() gen.Querier { return q }

// Pool 获取底层连接池，供 squirrel 动态查询与探活等场景使用。
func Pool() *pgxpool.Pool { return pool }

// WithTx 在默认事务中执行回调，自动处理提交与回滚（含 panic 安全回滚），优先于裸用 BeginTx。
func WithTx(ctx context.Context, fn func(q gen.Querier) error) error {
	tx, qtx, err := BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback(ctx) // 已 Commit 时返回 pgx.ErrTxClosed，安全忽略
	}()
	if err := fn(qtx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// BeginTx 开启自定义选项事务并返回绑定该事务的 Querier，供需要特定隔离级别的场景使用。
func BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, gen.Querier, error) {
	if pool == nil {
		return nil, nil, errors.New("dal: pool not initialized")
	}
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return tx, gen.New(tx), nil
}

// SetForTest 仅用于单元测试替换查询接口，返回恢复函数（defer reset()）。
// 使用该函数的单测不要开启 t.Parallel()。
func SetForTest(mock gen.Querier) (reset func()) {
	prev := q
	q = mock
	return func() { q = prev }
}

// Close 释放连接池，在 Init 之后通过 defer dal.Close() 调用。
func Close() {
	if pool != nil {
		pool.Close()
	}
}
