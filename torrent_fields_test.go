package qbittorrent

import (
	"encoding/json"
	"go/version"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTorrent52RecordedFields(t *testing.T) {
	const hash = "909a049b1e5761e6a47bf0638ca05ee88e27734a"
	fields := func(torrent Torrent) []int64 {
		return []int64{torrent.PiecesNum, torrent.PiecesHave, torrent.PieceSize, torrent.TotalWasted,
			torrent.CreationDate, torrent.ConnectionsCount, torrent.ConnectionsLimit}
	}
	for _, v := range captureVersions(t, "torrents") {
		t.Run(v, func(t *testing.T) {
			read := func(kind string) []byte {
				body, err := os.ReadFile(filepath.Join("testdata", "torrents", v+"-"+kind+".json"))
				require.NoError(t, err)
				return body
			}
			full, info, delta := read("full"), read("info"), read("delta")
			var initial MainData
			require.NoError(t, json.Unmarshal(full, &initial))
			var tc struct{ full, delta []int64 }
			if version.Compare("go"+v, "go5.2.0") < 0 {
				tc.full, tc.delta = make([]int64, 7), make([]int64, 7)
			} else {
				var raw struct {
					Torrents map[string]struct {
						CreationDate int64 `json:"creation_date"`
					} `json:"torrents"`
				}
				require.NoError(t, json.Unmarshal(full, &raw))
				created := raw.Torrents[hash].CreationDate
				require.Positive(t, created)
				tc.full = []int64{2, 0, 65536, 0, created, 0, 100}
				tc.delta = []int64{2, 2, 65536, 0, created, 0, 100}
			}
			client := newCompatibilityClient(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					_, _ = w.Write(info)
				case "/api/v2/sync/maindata":
					switch r.URL.Query().Get("rid") {
					case "0":
						_, _ = w.Write(full)
					case strconv.FormatInt(initial.Rid, 10):
						_, _ = w.Write(delta)
					default:
						t.Errorf("unexpected response ID: %s", r.URL.RawQuery)
					}
				default:
					t.Errorf("unexpected endpoint: %s", r.URL.Path)
				}
			})

			torrents, err := client.GetTorrentsCtx(t.Context(), TorrentFilterOptions{})
			require.NoError(t, err)
			require.Len(t, torrents, 1)
			require.Equal(t, tc.full, fields(torrents[0]))

			data := &MainData{}
			require.NoError(t, data.Update(t.Context(), client))
			require.True(t, data.FullUpdate)
			require.Contains(t, data.Torrents, hash)
			require.Equal(t, tc.full, fields(data.Torrents[hash]))

			require.NoError(t, data.Update(t.Context(), client))
			require.False(t, data.FullUpdate)
			require.Equal(t, tc.delta, fields(data.Torrents[hash]))
			require.Equal(t, "pieces.bin", data.Torrents[hash].Name)
		})
	}
}

func TestMainDataTorrent52PartialFields(t *testing.T) {
	data := &MainData{Torrents: map[string]Torrent{"hash": {Name: "keep"}}}
	for _, want := range []Torrent{
		{Name: "keep", PiecesNum: 4, PiecesHave: 3, PieceSize: 131072, TotalWasted: 123,
			CreationDate: 1700000000, ConnectionsCount: 2, ConnectionsLimit: -1},
		{Name: "keep"},
	} {
		data.UpdateWithRawData(map[string]any{
			"torrents": map[string]any{"hash": map[string]any{
				"pieces_num": float64(want.PiecesNum), "pieces_have": float64(want.PiecesHave),
				"piece_size": float64(want.PieceSize), "total_wasted": float64(want.TotalWasted),
				"creation_date": float64(want.CreationDate), "connections_count": float64(want.ConnectionsCount),
				"connections_limit": float64(want.ConnectionsLimit),
			}},
		}, &MainData{})
		require.Equal(t, want, data.Torrents["hash"])
	}
}
