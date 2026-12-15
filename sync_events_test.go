package qbittorrent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func syncFrame(id int, body string) string {
	return fmt.Sprintf("event: maindata\nid: %d\ndata: %s\n\n", id, body)
}

func collectEvents(ctx context.Context, client *Client) ([]SyncEvent, error) {
	var events []SyncEvent
	for event, err := range client.SyncEventsCtx(ctx) {
		if err != nil {
			return events, err
		}
		events = append(events, event)
	}
	return events, nil
}

func TestSyncEventsMatchPolling(t *testing.T) {
	bodies := []string{
		`{"rid":1,"full_update":true,"torrents":{"abc":{"name":"first","added_on":1,"progress":0.5}},"tags":["one"],"categories":{"cat":{"name":"cat","savePath":"/data"}},"trackers":{"https://tracker.test":["abc"]},"server_state":{"dl_info_speed":42,"queueing":true}}`,
		`{"rid":2,"torrents":{"def":{"added_on":2,"name":"second","size":123}},"tags":["two"],"trackers":{"https://tracker.test":["abc","def"]}}`,
		`{"rid":3,"torrents":{"abc":{"name":"new name","progress":0}},"categories":{"cat":{"savePath":""}},"server_state":{"queueing":false}}`,
		`{"rid":4,"torrents_removed":["abc"],"categories_removed":["cat"],"tags_removed":["one"]}`,
		`{"rid":5,"server_state":{"dl_info_speed":0}}`,
		`{"rid":6,"full_update":true,"torrents":{}}`,
	}
	var stream strings.Builder
	var script syncScript
	for i, body := range bodies {
		script.replies = append(script.replies, sendBody(body))
		stream.WriteString(syncFrame(i+1, body))
	}
	events, err := collectEvents(t.Context(), eventReaderClient(strings.NewReader(stream.String())))
	require.NoError(t, err)
	require.Len(t, events, len(bodies))

	var polled SyncUpdate
	sm := newSnapshotSyncManager(t, &script, SyncOptions{OnSyncUpdate: func(u SyncUpdate) { polled = u }})
	for i, event := range events {
		syncOnce(t, sm)
		require.Equal(t, int64(i+1), event.Rid)
		require.Equal(t, i == 0 || i == len(bodies)-1, event.FullUpdate)
		require.NotZero(t, event.Snapshot.Time())
		require.Equal(t, polled.Snapshot.Number(), event.Snapshot.Number())
		require.Equal(t, polled.Snapshot.Torrents(), event.Snapshot.Torrents())
		polled.Snapshot = event.Snapshot
		require.Equal(t, polled, event.SyncUpdate)
	}
	first, _ := events[0].Snapshot.Torrent("abc")
	unchanged, _ := events[1].Snapshot.Torrent("abc")
	renamed, _ := events[2].Snapshot.Torrent("abc")
	require.Same(t, first, unchanged)
	require.Equal(t, "first", first.Name)
	require.Equal(t, "new name", renamed.Name)
	require.Equal(t, int64(1), renamed.AddedOn)
	require.Zero(t, renamed.Progress)
	require.Equal(t, []string{"abc"}, events[3].Changes.TorrentsRemoved)
}

func TestSyncEventsFrameBoundaries(t *testing.T) {
	const stream = "\ufeffevent:maindata\nid:1\nretry: 1234\ndata: {\"rid\":1,\n: comment\ndata:\"full_update\":true}\n\n" +
		"event: future\ndata: not JSON\n\n:\n\n\n" +
		"data: {\"rid\":2,\"tags\":[\"tag\"]}\nid: 2\nevent: maindata\n\n"
	for _, ending := range []string{"\n", "\r\n", "\r"} {
		t.Run(fmt.Sprintf("%q", ending), func(t *testing.T) {
			wire := strings.ReplaceAll(stream, "\n", ending)
			client := eventReaderClient(iotest.OneByteReader(strings.NewReader(wire)))
			events, err := collectEvents(t.Context(), client)
			require.NoError(t, err)
			require.Len(t, events, 2)
			require.Equal(t, []string{"tag"}, events[1].Tags)
		})
	}
}

func TestSyncEventsLastEventFieldWins(t *testing.T) {
	const full = `{"rid":1,"full_update":true}`
	for _, tt := range []struct {
		name string
		wire string
	}{
		{"becomes maindata", "event: future\ndata: " + full + "\nevent: maindata\nid: 1\n\n"},
		{"becomes unrelated", "event: maindata\ndata: not JSON\nevent: future\n\n" + syncFrame(1, full)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			events, err := collectEvents(t.Context(), eventReaderClient(strings.NewReader(tt.wire)))
			require.NoError(t, err)
			require.Len(t, events, 1)
			require.True(t, events[0].FullUpdate)
			require.EqualValues(t, 1, events[0].Rid)
		})
	}
}

func TestSyncEventsLongLines(t *testing.T) {
	text := strings.Repeat("a", 128*1024)
	wire := ": " + text + "\n\n" + syncFrame(1, fmt.Sprintf(`{"rid":1,"full_update":true,"tags":[%q]}`, text))
	events, err := collectEvents(t.Context(), eventReaderClient(strings.NewReader(wire)))
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, []string{text}, events[0].Tags)
}

func TestSyncEventsStartsFreshOnEveryConnection(t *testing.T) {
	var streams int
	var polls []string
	client := newCompatibilityClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/sync/maindata":
			polls = append(polls, r.URL.Query().Get("rid"))
			_, _ = io.WriteString(w, fullUpdateOneTorrent)
		case "/api/v2/sync/events":
			assert.Empty(t, r.URL.RawQuery)
			assert.Empty(t, r.Header.Get("Last-Event-ID"))
			streams++
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, syncFrame(1, libraryFullUpdate(1, streams)))
		default:
			t.Errorf("unexpected request to %s", r.URL)
		}
	})
	sm := client.NewSyncManager()
	syncOnce(t, sm)
	events := client.SyncEventsCtx(t.Context())
	require.Zero(t, streams)
	for i := 1; i <= 2; i++ {
		for event, err := range events {
			require.NoError(t, err)
			require.EqualValues(t, 1, event.Snapshot.Number())
			require.Equal(t, i, event.Snapshot.Len())
			require.Equal(t, []string{"abc"}, snapshotHashes(sm.SnapshotUnchecked()))
		}
	}
	syncOnce(t, sm)
	require.Equal(t, []string{"0", "5"}, polls)
	require.Equal(t, 2, streams)
}

func TestSyncEventsIDWrap(t *testing.T) {
	stream := newEventStream(strings.NewReader(syncFrame(1, `{"rid":1,"tags":["after"]}`)))
	data, raw, err := stream.nextMainData(1_000_000)
	require.NoError(t, err)
	require.Equal(t, []string{"after"}, data.Tags)
	require.NotNil(t, raw)
}

func eventReaderClient(body io.Reader) *Client {
	return NewClient(Config{Host: "http://qbittorrent.test", APIKey: "test-key"}).WithHTTPClient(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			contentType := "text/event-stream"
			if r.URL.Path == "/api/v2/sync/maindata" {
				contentType = "application/json"
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {contentType}},
				Body:       io.NopCloser(body),
			}, nil
		}),
	})
}

func TestSyncEventsStreamsFullUpdate(t *testing.T) {
	const torrents = 2500
	body := newSyncLibrary(torrents, 0).full
	wire := syncFrame(1, string(body))
	poll := bytesPerCall(func() {
		client := eventReaderClient(bytes.NewReader(body))
		sm := client.NewSyncManager(SyncOptions{OnSyncUpdate: func(SyncUpdate) {}})
		require.NoError(t, sm.Sync(t.Context()))
	})
	allocated := bytesPerCall(func() {
		events, err := collectEvents(t.Context(), eventReaderClient(strings.NewReader(wire)))
		require.NoError(t, err)
		require.Len(t, events, 1)
		require.Equal(t, torrents, events[0].Snapshot.Len())
	})
	t.Logf("full update %d bytes, polling allocated %d, events allocated %d", len(body), poll, allocated)
	require.Less(t, allocated, poll+uint64(len(body)/2))
}

func TestSyncEventsReadError(t *testing.T) {
	body := io.MultiReader(strings.NewReader(syncFrame(1, fullUpdateTwoTorrents)), iotest.ErrReader(io.ErrClosedPipe))
	events, err := collectEvents(t.Context(), eventReaderClient(body))
	require.Len(t, events, 1)
	require.ErrorIs(t, err, io.ErrClosedPipe)
}

func TestSyncEventsReadErrorBeforeFrameEnds(t *testing.T) {
	for _, wire := range []string{
		"event: future\ndata: " + fullUpdateTwoTorrents + "\n",
		"event: maindata\ndata: not JSON\nevent: future\n",
	} {
		body := io.MultiReader(strings.NewReader(wire), iotest.ErrReader(io.ErrClosedPipe))
		events, err := collectEvents(t.Context(), eventReaderClient(body))
		require.Empty(t, events)
		require.ErrorIs(t, err, io.ErrClosedPipe)
	}
}

func TestSyncEventsStopBeforePublishingInvalidData(t *testing.T) {
	first := syncFrame(1, fullUpdateTwoTorrents)
	for _, tt := range []struct {
		name   string
		stream string
		valid  int
	}{
		{"empty", "", 0},
		{"truncated full update", strings.TrimSuffix(first, "\n"), 0},
		{"missing full update", syncFrame(1, `{"rid":1}`), 0},
		{"missing id", "event: maindata\ndata: " + fullUpdateTwoTorrents + "\n\n", 0},
		{"mismatched id", syncFrame(2, fullUpdateTwoTorrents), 0},
		{"invalid final maindata", "event: future\ndata: not JSON\nevent: maindata\nid: 1\n\n" + first, 0},
		{"bad json", first + syncFrame(2, `{"rid":2,"torrents":`), 1},
		{"gap", first + syncFrame(3, `{"rid":3,"tags":["missed"]}`), 1},
		{"duplicate", first + first, 1},
		{"unknown torrent diff", first + syncFrame(2, `{"rid":2,"torrents":{"other":{"progress":0.5}}}`), 1},
		{"incomplete frame", first + "event: maindata\nid: 2\ndata: {\"rid\":2}\n", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			events, err := collectEvents(t.Context(), eventReaderClient(strings.NewReader(tt.stream)))
			require.Error(t, err)
			require.Len(t, events, tt.valid)
		})
	}
}

func TestSyncEventsStopReleasesConnection(t *testing.T) {
	for _, stop := range []string{"break", "cancel"} {
		t.Run(stop, func(t *testing.T) {
			closed := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(closed)
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/prefix/api/v2/sync/events", r.URL.RequestURI())
				assert.Equal(t, "text/event-stream", r.Header.Get("Accept"))
				assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				_, _ = io.WriteString(w, syncFrame(1, fullUpdateTwoTorrents))
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client := newTestClient(server.URL+"/prefix", 1)
			var got int
			var terminal error
			for event, err := range client.SyncEventsCtx(ctx) {
				if err != nil {
					terminal = err
					break
				}
				got++
				require.Equal(t, int64(1), event.Rid)
				if stop == "break" {
					break
				}
				cancel()
			}
			require.Equal(t, 1, got)
			if stop == "cancel" {
				require.ErrorIs(t, terminal, context.Canceled)
			} else {
				require.NoError(t, terminal)
			}
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Fatal("server still has an open stream")
			}
		})
	}
}

func TestSyncEventsDeadlineDuringRead(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want int
	}{
		{"only heartbeats", ":\n\n", 0},
		{"idle after full update", syncFrame(1, fullUpdateTwoTorrents) + ":\n\n", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				client := newTestClient("http://qbittorrent.test", 1)
				client.http.Timeout = time.Second
				client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					context.AfterFunc(r.Context(), func() { writer.CloseWithError(r.Context().Err()) })
					go func() { _, _ = io.WriteString(writer, tt.body) }()
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       reader,
					}, nil
				})
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				start := time.Now()
				events, err := collectEvents(ctx, client)
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.Len(t, events, tt.want)
				if tt.want == 0 {
					require.Equal(t, time.Second, time.Since(start))
				} else {
					require.Equal(t, time.Minute, time.Since(start))
				}
			})
		})
	}
}

func TestSyncEventsHandshakeErrors(t *testing.T) {
	for _, tt := range []struct {
		status      int
		contentType string
		want        error
	}{
		{http.StatusOK, "text/html", ErrUnexpectedContentType},
		{http.StatusNoContent, "text/event-stream", ErrUnexpectedStatus},
		{http.StatusNotFound, "text/plain", ErrSyncEventsUnsupported},
		{http.StatusUnauthorized, "text/plain", ErrInvalidAPIKey},
	} {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			client := newCompatibilityClient(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				if tt.status == http.StatusUnauthorized {
					w.Header().Set("WWW-Authenticate", "Bearer")
				}
				w.WriteHeader(tt.status)
			})
			events, err := collectEvents(t.Context(), client)
			require.Empty(t, events)
			require.ErrorIs(t, err, tt.want)
		})
	}
}

func TestSyncEventsRenewSession(t *testing.T) {
	var logins atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2/auth/login", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "admin", r.FormValue("username"))
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: fmt.Sprint(logins.Add(1)), Path: "/"})
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v2/sync/events", func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		assert.Equal(t, "proxy", user)
		assert.Equal(t, "pass", pass)
		if r.Header.Get("Cookie") != "SID=2" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, syncFrame(1, fullUpdateTwoTorrents))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client := NewClient(Config{
		Host: server.URL, Username: "admin", Password: "password",
		BasicUser: "proxy", BasicPass: "pass", RetryAttempts: 2,
	})
	client.retryDelay = time.Millisecond
	events, err := collectEvents(t.Context(), client)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.EqualValues(t, 2, logins.Load())
}

func TestSyncEventsTimeoutOnlyDuringStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var request context.Context
		client := newCompatibilityClient(func(w http.ResponseWriter, r *http.Request) {
			request = r.Context()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, syncFrame(1, fullUpdateTwoTorrents)+syncFrame(2, `{"rid":2,"tags":["two"]}`))
		})
		client.http.Timeout = time.Second
		var count int
		for _, err := range client.SyncEventsCtx(t.Context()) {
			require.NoError(t, err)
			count++
			time.Sleep(2 * time.Second)
			require.NoError(t, request.Err())
			require.Equal(t, time.Second, client.GetHTTPClient().Timeout)
		}
		require.Equal(t, 2, count)
		require.ErrorIs(t, request.Err(), context.Canceled)
	})
	synctest.Test(t, func(t *testing.T) {
		client := newCompatibilityClient(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		})
		client.http.Timeout = time.Second
		start := time.Now()
		_, err := collectEvents(t.Context(), client)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, time.Second, time.Since(start))
	})
}
