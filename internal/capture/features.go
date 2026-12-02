package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/autobrr/go-torrent/metainfo"
)

// POST-only actions answer GET with 405. Releases before 4.5 run the action on a
// GET and answer 400 for the missing parameters, so nothing changes. An action
// that does not exist answers 404.
var probedActions = []string{"torrents/setTags", "torrents/setComment", "torrentcreator/status", "torrents/export",
	"torrents/editTracker", "torrents/filePrio", "torrents/rename", "torrents/renameFile",
	"torrents/renameFolder", "app/getDirectoryContent", "app/sendTestEmail", "rss/setFeedURL", "app/processInfo"}

func captureFeatures(scratch string, versions []string) error {
	lists, err := readVersions()
	if err != nil {
		return err
	}
	if versions, err = lists.check("features", versions); err != nil {
		return err
	}
	captures, err := probeReleases(scratch, versions)
	if err != nil {
		return err
	}
	for v, c := range captures {
		if err := writeSorted("features", v+".json", c.data); err != nil {
			return err
		}
	}
	return nil
}

type featureCapture struct {
	webAPI string
	data   []byte
}

func probeReleases(scratch string, versions []string) (map[string]featureCapture, error) {
	captures := map[string]featureCapture{}
	if len(versions) == 0 {
		return captures, nil
	}
	if err := mkbrr(filepath.Join(scratch, "probe.bin"), 65536, "--tracker", "http://127.0.0.1:1/announce"); err != nil {
		return nil, err
	}
	for _, v := range versions {
		got, capture, err := probeFeatures(image(v), filepath.Join(scratch, "probe.torrent"))
		removeContainer()
		if err != nil {
			return nil, err
		}
		if got != v {
			return nil, fmt.Errorf("%s: the image runs qBittorrent %s", v, got)
		}
		captures[v] = capture
	}
	return captures, nil
}

func probeFeatures(image, torrent string) (string, featureCapture, error) {
	c, err := startContainer(image, 8080, "--network", "none")
	if err != nil {
		return "", featureCapture{}, err
	}
	out, err := c.api("app/version")
	if err != nil {
		return "", featureCapture{}, err
	}
	version := strings.TrimPrefix(strings.TrimSpace(string(out)), "v")
	if _, err := c.api("app/setPreferences", "--data-urlencode", `json={"use_subcategories":true}`); err != nil {
		return "", featureCapture{}, err
	}

	code, err := c.status("torrents/doesNotExist")
	if err != nil {
		return "", featureCapture{}, err
	}
	if code != 404 {
		return "", featureCapture{}, fmt.Errorf("%s: an action that does not exist answered %d", version, code)
	}
	endpoints := map[string]int{}
	for _, a := range probedActions {
		if endpoints[a], err = c.status(a); err != nil {
			return "", featureCapture{}, err
		}
	}

	// A subcategory with no save path, and a colon that toValidPath and
	// toValidFileName name differently.
	if _, err := c.api("torrents/createCategory", "--data-urlencode", "category=p", "--data-urlencode", "savePath=/p"); err != nil {
		return "", featureCapture{}, err
	}
	if _, err := c.api("torrents/createCategory", "--data-urlencode", "category=p/x:y"); err != nil {
		return "", featureCapture{}, err
	}
	if _, err := docker("cp", torrent, containerName+":/tmp/probe.torrent"); err != nil {
		return "", featureCapture{}, err
	}
	if _, err := c.api("torrents/add", "-F", "torrents=@/tmp/probe.torrent", "-F", "category=p/x:y",
		"-F", "autoTMM=true", "-F", "paused=true", "-F", "stopped=true"); err != nil {
		return "", featureCapture{}, err
	}
	var info []struct {
		Hash     string `json:"hash"`
		SavePath string `json:"save_path"`
	}
	added, err := poll(30, func() (bool, error) {
		err := c.getJSON(&info, "torrents/info")
		return len(info) == 1, err
	})
	if err != nil {
		return "", featureCapture{}, err
	}
	if !added {
		return "", featureCapture{}, fmt.Errorf("%s: torrent not added", version)
	}
	hash := info[0].Hash

	// Export first: qui says that 4.6.x exports a torrent without its trackers.
	var exported any
	if endpoints["torrents/export"] != 404 {
		out, err := c.api("torrents/export", "--data-urlencode", "hash="+hash)
		if err != nil {
			return "", featureCapture{}, err
		}
		mi, err := metainfo.Load(bytes.NewReader(out))
		if err != nil {
			return "", featureCapture{}, err
		}
		exported = map[string]any{"announce": mi.Announce, "announce_list": mi.AnnounceList}
	}

	limits := []string{"--data-urlencode", "hashes=" + hash, "--data-urlencode", "ratioLimit=-2",
		"--data-urlencode", "seedingTimeLimit=-2", "--data-urlencode", "inactiveSeedingTimeLimit=-2"}
	withoutAction, err := c.status("torrents/setShareLimits", append(limits, "--data-urlencode", "shareLimitsMode=Default")...)
	if err != nil {
		return "", featureCapture{}, err
	}
	withoutMode, err := c.status("torrents/setShareLimits", append(limits, "--data-urlencode", "shareLimitAction=Default")...)
	if err != nil {
		return "", featureCapture{}, err
	}

	if _, err := c.api("torrents/createCategory", "--data-urlencode", "category=edit", "--data-urlencode", "savePath=/edit",
		"--data-urlencode", "downloadPathEnabled=true", "--data-urlencode", "downloadPath=/edit-incomplete"); err != nil {
		return "", featureCapture{}, err
	}
	var created, edited map[string]json.RawMessage
	if err := c.getJSON(&created, "torrents/categories"); err != nil {
		return "", featureCapture{}, err
	}
	if _, err := c.api("torrents/editCategory", "--data-urlencode", "category=edit", "--data-urlencode", "savePath=/edited"); err != nil {
		return "", featureCapture{}, err
	}
	if err := c.getJSON(&edited, "torrents/categories"); err != nil {
		return "", featureCapture{}, err
	}

	webapi, err := c.api("app/webapiVersion")
	if err != nil {
		return "", featureCapture{}, err
	}
	var build struct {
		Libtorrent string `json:"libtorrent"`
	}
	if err := c.getJSON(&build, "app/buildInfo"); err != nil {
		return "", featureCapture{}, err
	}
	digest, err := c.digest()
	if err != nil {
		return "", featureCapture{}, err
	}
	capture, err := json.Marshal(map[string]any{
		"version": "v" + version, "webapi_version": strings.TrimSpace(string(webapi)), "libtorrent": build.Libtorrent,
		"image": digest, "network": "none", "endpoints": endpoints,
		"set_share_limits":      map[string]int{"without_share_limit_action": withoutAction, "without_share_limits_mode": withoutMode},
		"subcategory_save_path": info[0].SavePath,
		"save_path_edit":        map[string]json.RawMessage{"before": created["edit"], "after": edited["edit"]},
		"export_trackers":       exported,
	})
	fmt.Printf("v%s (Web API %s): probed\n", version, bytes.TrimSpace(webapi))
	return version, featureCapture{webAPI: strings.TrimSpace(string(webapi)), data: capture}, err
}
