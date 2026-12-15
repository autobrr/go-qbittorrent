# go-qbittorrent

Go library for communicating with qBittorrent.

## Streaming sync updates

Each loop over `Client.SyncEventsCtx` opens a fresh `sync/events` stream and yields a read-only snapshot of the library, first on connection and then whenever something changes.

```go
for event, err := range client.SyncEventsCtx(ctx) {
	if err != nil {
		return err
	}
	fmt.Printf("torrents=%d changed=%d removed=%d\n",
		event.Snapshot.Len(), len(event.Changes.Torrents), len(event.Changes.TorrentsRemoved))
}
```

The client timeout covers the first update, after which the loop runs until you break, cancel `ctx`, or the connection closes.

| Server response | How to detect it |
|---|---|
| 404 on `sync/events` | `errors.Is(err, qbittorrent.ErrSyncEventsUnsupported)` |
| 200 with a response other than `text/event-stream` | `errors.Is(err, qbittorrent.ErrUnexpectedContentType)` |
| 401 with a Bearer challenge when using an API key | `errors.Is(err, qbittorrent.ErrInvalidAPIKey)` |

## Development

### Code Generation

This project uses Go's code generation to create type-safe field update methods for MainData partial updates. The generated code ensures that partial updates from qBittorrent's sync API don't overwrite existing data with zero values.

To regenerate code after modifying struct definitions in `domain.go`:

```bash
go generate
```

The code generator is located in `internal/codegen/` and outputs `maindata_updaters_generated.go`.
