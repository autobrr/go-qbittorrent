package qbittorrent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func captureVersions(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("internal", "capture", "versions.json"))
	require.NoError(t, err)
	var lists map[string][]string
	require.NoError(t, json.Unmarshal(data, &lists))
	require.NotEmpty(t, lists[name], "versions.json has no %s versions", name)
	return lists[name]
}

func TestCapturesMatchVersionLists(t *testing.T) {
	for _, tc := range []struct{ name, suffix string }{
		{"features", ".json"}, {"filters", ".json"}, {"preferences", ".json"}, {"torrents", "-source.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, err := filepath.Glob(filepath.Join("testdata", tc.name, "*"+tc.suffix))
			require.NoError(t, err)
			var got []string
			for _, f := range files {
				got = append(got, strings.TrimSuffix(filepath.Base(f), tc.suffix))
			}
			require.ElementsMatch(t, captureVersions(t, tc.name), got)
		})
	}
}
