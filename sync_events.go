package qbittorrent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"mime"
	"net/http"
	"strconv"
	"time"
)

var ErrSyncEventsUnsupported = errors.New("server does not support streaming updates (HTTP 404)")

type SyncEvent struct {
	Rid        int64
	FullUpdate bool
	SyncUpdate
}

func (c *Client) SyncEventsCtx(ctx context.Context) iter.Seq2[SyncEvent, error] {
	return func(yield func(SyncEvent, error) bool) {
		if err := c.streamEvents(ctx, yield); err != nil {
			yield(SyncEvent{}, fmt.Errorf("sync/events: %w", err))
		}
	}
}

func (c *Client) streamEvents(ctx context.Context, yield func(SyncEvent, error) bool) error {
	state := syncState{data: &MainData{}}
	return c.readEvents(ctx, 0, func(source *MainData, raw map[string]any) (bool, error) {
		next := state.prepare(source, raw)
		if err := next.checkStreamUpdate(); err != nil {
			return false, err
		}
		state.publish(next, time.Now())
		event := SyncEvent{Rid: source.Rid, FullUpdate: source.FullUpdate, SyncUpdate: state.update()}
		return yield(event, nil), nil
	})
}

func (next pendingSync) checkStreamUpdate() error {
	if n := len(next.changes.TorrentsLeftOut); n != 0 {
		return fmt.Errorf("maindata %d omitted fields for %d new torrents", next.source.Rid, n)
	}
	return nil
}

type idleReader struct {
	io.Reader
	timeout time.Duration
	timer   *time.Timer
}

func (r *idleReader) Read(p []byte) (int, error) {
	r.timer.Reset(r.timeout)
	defer r.timer.Stop()
	return r.Reader.Read(p)
}

func (c *Client) readEvents(ctx context.Context, idleTimeout time.Duration, receive func(*MainData, map[string]any) (bool, error)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	startup := time.AfterFunc(c.attemptTimeout(), func() { cancel(context.DeadlineExceeded) })
	defer startup.Stop()

	body, err := c.openEvents(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	defer body.Close()

	var reader io.Reader = body
	if idleTimeout > 0 {
		timer := time.AfterFunc(idleTimeout, func() { cancel(context.DeadlineExceeded) })
		timer.Stop()
		reader = &idleReader{Reader: body, timeout: idleTimeout, timer: timer}
	}
	stream := newEventStream(reader)
	var rid int64
	for ctx.Err() == nil {
		source, raw, err := stream.nextMainData(rid)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err == io.EOF {
			if rid == 0 {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if err != nil {
			return err
		}
		if rid == 0 {
			startup.Stop()
		}
		rid = source.Rid
		if more, err := receive(source, raw); !more || err != nil {
			return err
		}
	}
	return context.Cause(ctx)
}

func (c *Client) openEvents(ctx context.Context) (io.ReadCloser, error) {
	req, err := c.newGetRequest(ctx, "sync/events", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	client := *c.http
	client.Timeout = 0
	resp, err := c.retryWithClient(ctx, &client, req, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, ErrSyncEventsUnsupported
		}
		return nil, fmt.Errorf("%w: %d", ErrUnexpectedStatus, resp.StatusCode)
	}
	contentType := resp.Header.Get("Content-Type")
	if mediaType, _, err := mime.ParseMediaType(contentType); err != nil || mediaType != "text/event-stream" {
		resp.Body.Close()
		return nil, fmt.Errorf("%w: %q", ErrUnexpectedContentType, contentType)
	}
	return resp.Body, nil
}

func (stream *eventStream) nextMainData(rid int64) (*MainData, map[string]any, error) {
	var source *MainData
	var raw map[string]any
	id, err := stream.read("maindata", func(r io.Reader) error {
		var err error
		source, raw, err = decodeMainData(r, rid, true)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	want := rid%1_000_000 + 1
	if id != strconv.FormatInt(source.Rid, 10) || source.Rid != want {
		return nil, nil, fmt.Errorf("expected maindata id %d, got id %q and rid %d", want, id, source.Rid)
	}
	return source, raw, nil
}
