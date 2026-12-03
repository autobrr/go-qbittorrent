package qbittorrent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type webAPIAction struct {
	Method *string   `json:"method"`
	Params *[]string `json:"params"`
}

type webAPICapture struct {
	WebAPIVersion string                  `json:"webapi_version"`
	Actions       map[string]webAPIAction `json:"actions"`
}

func loadWebAPICaptures(t *testing.T) map[string]webAPICapture {
	t.Helper()
	paths, err := filepath.Glob("testdata/webapi/*.json")
	require.NoError(t, err)
	require.Len(t, paths, 11)
	captures := make(map[string]webAPICapture, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		var capture webAPICapture
		require.NoError(t, json.Unmarshal(data, &capture))
		captures[strings.TrimSuffix(filepath.Base(path), ".json")] = capture
	}
	return captures
}

func TestWebAPIActionsComplete(t *testing.T) {
	for version, capture := range loadWebAPICaptures(t) {
		t.Run(version, func(t *testing.T) {
			require.NotEmpty(t, capture.Actions)
			for name, action := range capture.Actions {
				require.NotNil(t, action.Method, name)
				require.Contains(t, []string{"POST", "any"}, *action.Method, name)
				require.NotNil(t, action.Params, name)
			}
		})
	}
}

func TestWebAPIActionsMatchFeatureProbes(t *testing.T) {
	type featureProbe struct {
		WebAPIVersion string         `json:"webapi_version"`
		Endpoints     map[string]int `json:"endpoints"`
	}
	files, err := filepath.Glob(filepath.Join("testdata", "features", "*.json"))
	require.NoError(t, err)
	probes := map[string]featureProbe{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		var probe featureProbe
		require.NoError(t, json.Unmarshal(data, &probe))
		require.NotContains(t, probes, probe.WebAPIVersion, "two feature probes of Web API %s", probe.WebAPIVersion)
		probes[probe.WebAPIVersion] = probe
	}
	captures := loadWebAPICaptures(t)
	sourced := map[string]bool{}
	for _, capture := range captures {
		sourced[capture.WebAPIVersion] = true
	}
	for webAPI := range probes {
		require.True(t, sourced[webAPI], "a feature probe has Web API %s, which no file in testdata/webapi/ has: "+
			"add its release to webAPITags in internal/capture/webapi.go and run go run . webapi", webAPI)
	}
	for version, capture := range captures {
		t.Run(version, func(t *testing.T) {
			probe, ok := probes[capture.WebAPIVersion]
			require.True(t, ok, "no feature probe of Web API %s", capture.WebAPIVersion)
			require.NotEmpty(t, probe.Endpoints)
			for name, code := range probe.Endpoints {
				_, listed := capture.Actions[name]
				require.Equal(t, code != 404, listed, "%s answered %d", name, code)
			}
		})
	}
}
