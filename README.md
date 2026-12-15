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

### Streaming into a SyncManager

Use `manager.Stream(ctx, idleTimeout)` when readers already use a `SyncManager`. The method opens one connection. Full and incremental updates go through the same cache and callbacks as polling. The snapshot number keeps increasing across connections.

```go
err := manager.Stream(ctx, 45*time.Second)
if errors.Is(err, qbittorrent.ErrSyncEventsUnsupported) {
    return manager.Sync(ctx)
}
return err
```

- `Streaming()` becomes true after the first snapshot and stays true until the stream ends. Checked reads and automatic refreshes skip polling while the connection opens and while it runs.
- The client timeout limits startup. A positive idle timeout also limits the wait for bytes between reads. Keepalives count as activity. Set it to zero to rely on the context after startup.
- An explicit `Sync(ctx)` cancels the stream and waits for it to finish. The first poll after a streamed snapshot requests a full update because stream IDs belong to the connection. A probe that fails before the first snapshot leaves the polling ID intact.
- A concurrent stream attempt during a poll or another stream returns `ErrSyncBusy`. A clean end returns nil. Connection and frame errors go to the caller, which decides when to reconnect or poll. The last good snapshot stays available.

## Development

### Code Generation

This project uses Go's code generation to create type-safe field update methods for MainData partial updates. The generated code ensures that partial updates from qBittorrent's sync API don't overwrite existing data with zero values.

To regenerate code after modifying struct definitions in `domain.go`:

```bash
go generate
```

The code generator is located in `internal/codegen/` and outputs `maindata_updaters_generated.go`.
