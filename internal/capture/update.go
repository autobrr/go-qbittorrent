package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

func update(scratch string, tags []string) error {
	lists, err := readVersions()
	if err != nil {
		return err
	}
	var known []string
	for _, list := range lists {
		known = append(known, list...)
	}
	found := releases(tags, known)
	if len(found) == 0 {
		return fmt.Errorf("none of the %d tags is a release such as 5.3.1", len(tags))
	}

	next := versionLists{}
	for name, list := range lists {
		if name == "features" {
			continue
		}
		for _, r := range found {
			list = addRelease(list, r, sameMinor)
		}
		next[name] = list
	}

	features := lists["features"]
	candidates := newer(found, features)
	probes, err := probeReleases(scratch, candidates)
	if err != nil {
		return err
	}
	webAPI := map[string]string{}
	for v, p := range probes {
		webAPI[v] = p.webAPI
	}
	last := features[len(features)-1]
	if webAPI[last], err = recordedWebAPI(last); err != nil {
		return err
	}
	for _, r := range candidates {
		features = addRelease(features, r, func(a, b string) bool { return webAPI[a] == webAPI[b] })
	}
	next["features"] = features

	for _, v := range without(features, lists["features"]) {
		if err := writeSorted("features", v+".json", probes[v].data); err != nil {
			return err
		}
	}
	if err := recordPreferences(without(next["preferences"], lists["preferences"])); err != nil {
		return err
	}
	if v := without(next["torrents"], lists["torrents"]); len(v) > 0 {
		if err := recordTorrents(scratch, v); err != nil {
			return err
		}
	}
	if v := without(next["filters"], lists["filters"]); len(v) > 0 {
		if err := recordFilters(scratch, v); err != nil {
			return err
		}
	}

	if err := writeVersions(next); err != nil {
		return err
	}
	for name, list := range next {
		for _, v := range without(lists[name], list) {
			if err := removeCapture(name, v); err != nil {
				return err
			}
		}
		if !slices.Equal(list, lists[name]) {
			fmt.Printf("%s: %v -> %v\n", name, lists[name], list)
		}
	}
	return nil
}

func newer(found, versions []string) []string {
	last := versions[len(versions)-1]
	return slices.DeleteFunc(slices.Clone(found), func(v string) bool { return compareVersions(v, last) <= 0 })
}

func without(list, drop []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(v string) bool { return slices.Contains(drop, v) })
}

func recordedWebAPI(version string) (string, error) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "features", version+".json"))
	if err != nil {
		return "", err
	}
	var probe struct {
		WebAPIVersion string `json:"webapi_version"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return "", fmt.Errorf("features/%s.json: %w", version, err)
	}
	return probe.WebAPIVersion, nil
}

func removeCapture(name, version string) error {
	files := []string{filepath.Join("..", "..", "testdata", name, version+".json")}
	if name == "torrents" {
		var err error
		if files, err = filepath.Glob(filepath.Join("..", "..", "testdata", name, version+"-*.json")); err != nil {
			return err
		}
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	return nil
}
