// Package idgen 在 INSERT 前生成主键。
// 所有表主键统一走这里：BIGINT 有符号，负数区间预留给系统预置记录，
// 本包只发正数；DDL 不使用 AUTO_INCREMENT。
package idgen

import (
	"context"
	"fmt"
)

// Counter 是原子自增计数器，由缓存层实现。
type Counter interface {
	Incr(ctx context.Context, key string) (int64, error)
}

// Generator 按 id = offset + (raw-1)*step 发号。
// offset/step 为未来多 Redis 分段取号打底，默认 1/1 即 1,2,3…
type Generator struct {
	counter Counter
	offset  int64
	step    int64
}

// New 构造取号器。offset/step 小于 1 时按 1 处理。
func New(c Counter, offset, step int64) *Generator {
	if offset < 1 {
		offset = 1
	}
	if step < 1 {
		step = 1
	}
	return &Generator{counter: c, offset: offset, step: step}
}

// Next 为指定表取下一个主键。key 命名 wxcp:idseq:<真实表名>。
func (g *Generator) Next(ctx context.Context, table string) (int64, error) {
	raw, err := g.counter.Incr(ctx, "wxcp:idseq:"+table)
	if err != nil {
		return 0, fmt.Errorf("idgen.Next(%s): %w", table, err)
	}
	return g.offset + (raw-1)*g.step, nil
}

// Insert 先取号再执行插入闭包，闭包内负责把 id 写进实体并执行 INSERT。
func (g *Generator) Insert(ctx context.Context, table string, fn func(id int64) error) error {
	id, err := g.Next(ctx, table)
	if err != nil {
		return err
	}
	if err := fn(id); err != nil {
		return fmt.Errorf("idgen.Insert(%s): %w", table, err)
	}
	return nil
}
