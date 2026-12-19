package lowmem

import (
	"context"
	"sync"
)

type Gate struct {
	tokens chan struct{}
}

func NewGate(enabled bool) *Gate {
	if !enabled {
		return &Gate{}
	}
	return &Gate{tokens: make(chan struct{}, 1)}
}

func (g *Gate) Acquire(ctx context.Context) (func(), error) {
	if g == nil || g.tokens == nil {
		return func() {}, nil
	}
	select {
	case g.tokens <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() { <-g.tokens })
	}, nil
}
