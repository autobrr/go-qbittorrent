package qbittorrent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManagerStreamSharesPollingState(t *testing.T) {
	var polls []string
	client := newCompatibilityClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/sync/maindata":
			polls = append(polls, r.URL.Query().Get("rid"))
			_, _ = io.WriteString(w, fullUpdateOneTorrent)
		case "/api/v2/sync/events":
			assert.Empty(t, r.URL.RawQuery)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, syncFrame(1, fullUpdateTwoTorrents)+
				syncFrame(2, `{"rid":2,"torrents":{"abc":{"progress":0}},"tags":["live"],"server_state":{"dl_info_speed":55}}`)+
				syncFrame(3, `{"rid":3,"torrents_removed":["abc"]}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	var sm *SyncManager
	var snapshots []*SyncSnapshot
	var full []int
	var copied []int
	var reported []string
	sm = client.NewSyncManager(SyncOptions{
		SealSnapshots: true,
		BeforeFullUpdate: func(ctx context.Context, data *MainData) error {
			assert.NoError(t, ctx.Err())
			deadline, bounded := ctx.Deadline()
			assert.True(t, bounded)
			assert.Greater(t, time.Until(deadline), client.attemptTimeout())
			full = append(full, len(data.Torrents))
			if len(data.Torrents) == 2 {
				return errors.New("probe failed")
			}
			return nil
		},
		OnError:  func(err error) { reported = append(reported, err.Error()) },
		OnUpdate: func(data *MainData) { copied = append(copied, len(data.Torrents)) },
		OnSyncUpdate: func(update SyncUpdate) {
			assert.Same(t, update.Snapshot, sm.SnapshotUnchecked())
			assert.Equal(t, update.Snapshot.Time(), sm.LastSuccessfulSyncTime())
			assert.Equal(t, len(snapshots) > 0 && len(snapshots) < 4, sm.Streaming())
			snapshots = append(snapshots, update.Snapshot)
		},
	})
	syncOnce(t, sm)
	require.NoError(t, sm.Stream(t.Context(), 0))
	require.False(t, sm.Streaming())
	require.Equal(t, []string{"live"}, sm.GetTagsUnchecked())
	require.EqualValues(t, 55, sm.GetServerStateUnchecked().DlInfoSpeed)
	syncOnce(t, sm)
	require.Equal(t, []string{"0", "0"}, polls)
	require.Equal(t, []int{1, 2, 1}, full)
	require.Equal(t, []string{"before full update: probe failed"}, reported)
	require.Equal(t, []int{1, 2, 2, 1, 1}, copied)
	require.Len(t, snapshots, 5)
	for i, snap := range snapshots {
		require.EqualValues(t, i+1, snap.Number())
	}
	first, _ := snapshots[1].Torrent("abc")
	changed, _ := snapshots[2].Torrent("abc")
	require.EqualValues(t, 1, first.Progress)
	require.Zero(t, changed.Progress)
	require.Equal(t, "first", changed.Name)
	_, exists := snapshots[3].Torrent("abc")
	require.False(t, exists)
}

func TestManagerStreamKeepsLastGoodSnapshot(t *testing.T) {
	for name, broken := range map[string]string{
		"missing event":       syncFrame(3, `{"rid":3,"tags":["bad"]}`),
		"partial new torrent": syncFrame(2, `{"rid":2,"torrents":{"new":{"progress":0.3}}}`),
		"truncated":           "event: maindata\nid: 2\ndata: {",
	} {
		t.Run(name, func(t *testing.T) {
			body := syncFrame(1, fullUpdateTwoTorrents) + broken
			sm := eventReaderClient(strings.NewReader(body)).NewSyncManager()
			require.Error(t, sm.Stream(t.Context(), 0))
			require.False(t, sm.Streaming())
			require.EqualValues(t, 1, sm.SnapshotUnchecked().Number())
			require.Equal(t, 2, sm.SnapshotUnchecked().Len())
			require.Empty(t, sm.GetTagsUnchecked())
		})
	}
}

func TestManagerStreamYieldsToExplicitSync(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v2/sync/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, syncFrame(1, fullUpdateTwoTorrents))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v2/sync/maindata", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "0", r.URL.Query().Get("rid"))
		_, _ = io.WriteString(w, fullUpdateOneTorrent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{}, 2)
	sm := NewClient(Config{Host: server.URL, APIKey: "test"}).NewSyncManager(SyncOptions{
		OnSyncUpdate: func(SyncUpdate) { ready <- struct{}{} },
		DynamicSync:  true, SyncInterval: time.Nanosecond,
	})
	done := make(chan error, 1)
	go func() { done <- sm.Stream(ctx, time.Minute) }()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.ErrorIs(t, sm.Stream(ctx, 0), ErrSyncBusy)
	require.Equal(t, 2, sm.Snapshot().Len())
	require.True(t, sm.Streaming())
	require.NoError(t, sm.Sync(ctx))
	require.ErrorIs(t, <-done, context.Canceled)
	require.Equal(t, 1, sm.SnapshotUnchecked().Len())
	require.False(t, sm.Streaming())
}

func TestManagerStreamHeartbeatAndIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := newTestClient("http://qbittorrent.test", 1)
		client.http.Timeout = 3 * time.Second
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			reader, writer := io.Pipe()
			context.AfterFunc(r.Context(), func() { writer.CloseWithError(r.Context().Err()) })
			go func() {
				_, _ = io.WriteString(writer, syncFrame(1, fullUpdateTwoTorrents))
				for range 4 {
					time.Sleep(15 * time.Second)
					_, _ = io.WriteString(writer, ": keepalive\n\n")
				}
			}()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       reader,
			}, nil
		})
		sm := client.NewSyncManager()
		defer sm.Trackers().cache.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		start := time.Now()
		err := sm.Stream(ctx, 45*time.Second)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 105*time.Second, time.Since(start))
		require.Equal(t, start, sm.LastSuccessfulSyncTime())
		require.EqualValues(t, 1, sm.SnapshotUnchecked().Number())
	})
}

func TestManagerStreamDoesNotDisturbPollingWhenUnsupported(t *testing.T) {
	var polls []string
	client := newCompatibilityClient(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/sync/events" {
			http.NotFound(w, r)
			return
		}
		polls = append(polls, r.URL.Query().Get("rid"))
		_, _ = io.WriteString(w, fullUpdateOneTorrent)
	})
	sm := client.NewSyncManager(SyncOptions{OnError: func(err error) { t.Error(err) }})
	syncOnce(t, sm)
	initial := sm.SnapshotUnchecked()
	require.ErrorIs(t, sm.Stream(t.Context(), 0), ErrSyncEventsUnsupported)
	require.Same(t, initial, sm.SnapshotUnchecked())
	require.NoError(t, sm.LastError())
	syncOnce(t, sm)
	require.Equal(t, []string{"0", "5"}, polls)
}

func TestManagerStreamCannotOvertakePoll(t *testing.T) {
	inside := make(chan struct{})
	release := make(chan struct{})
	client := newCompatibilityClient(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/sync/events" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, syncFrame(1, fullUpdateTwoTorrents))
			return
		}
		close(inside)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		_, _ = io.WriteString(w, fullUpdateOneTorrent)
	})
	sm := client.NewSyncManager()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sm.Sync(ctx) }()
	select {
	case <-inside:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	err := sm.Stream(ctx, 0)
	close(release)
	require.ErrorIs(t, err, ErrSyncBusy)
	require.NoError(t, <-done)
	require.NoError(t, sm.Stream(ctx, 0))
	require.EqualValues(t, 2, sm.SnapshotUnchecked().Number())
	require.Equal(t, 2, sm.SnapshotUnchecked().Len())
}

func TestManagerStreamColdReadWaitsWithoutPolling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := newCompatibilityClient(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v2/sync/events" {
				t.Errorf("unexpected request to %s", r.URL.Path)
				return
			}
			time.Sleep(3 * time.Second)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, syncFrame(1, fullUpdateTwoTorrents))
		})
		sm := client.NewSyncManager()
		defer sm.Trackers().cache.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- sm.Stream(ctx, 0) }()
		synctest.Wait()
		require.False(t, sm.Streaming())
		go sm.autoSync(ctx)
		got := sm.Snapshot()
		require.NoError(t, <-done)
		require.NotNil(t, got)
		require.Equal(t, 2, got.Len())
	})
}
