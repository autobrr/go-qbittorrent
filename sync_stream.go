package qbittorrent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var ErrSyncBusy = errors.New("a sync or stream is already running")

type managerStream struct {
	cancel context.CancelFunc
	ready  chan struct{}
	done   chan struct{}
}

func (stream *managerStream) started() bool {
	select {
	case <-stream.ready:
		return true
	default:
		return false
	}
}

func (sm *SyncManager) Streaming() bool {
	stream := sm.stream.Load()
	return stream != nil && stream.started()
}

func (sm *SyncManager) Stream(ctx context.Context, idleTimeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sm.mu.Lock()
	if sm.polling || sm.stream.Load() != nil {
		sm.mu.Unlock()
		return ErrSyncBusy
	}
	ctx, cancel := context.WithCancel(ctx)
	stream := &managerStream{cancel: cancel, ready: make(chan struct{}), done: make(chan struct{})}
	sm.stream.Store(stream)
	sm.mu.Unlock()
	defer func() {
		cancel()
		sm.mu.Lock()
		if stream.started() {
			sm.data.Rid = 0
		}
		sm.stream.Store(nil)
		close(stream.done)
		sm.mu.Unlock()
	}()

	err := sm.client.readEvents(ctx, idleTimeout, func(source *MainData, raw map[string]any) (bool, error) {
		if sm.seal != nil {
			sm.seal.verify()
		}
		updateCtx := ctx
		if source.FullUpdate && sm.options.BeforeFullUpdate != nil {
			var cancel context.CancelFunc
			updateCtx, cancel = context.WithTimeout(ctx, sm.client.syncTimeout())
			defer cancel()
		}
		return true, sm.processSync(updateCtx, source, raw, time.Now(), nil)
	})
	if err != nil {
		return fmt.Errorf("sync/events: %w", err)
	}
	return nil
}
