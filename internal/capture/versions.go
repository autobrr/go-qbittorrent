package main

import (
	"encoding/json"
	"fmt"
	"go/version"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const versionsFile = "versions.json"

var (
	releaseTag   = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	captureKinds = []string{"features", "filters", "preferences", "torrents"}
)

type versionLists map[string][]string

func readVersions() (versionLists, error) {
	data, err := os.ReadFile(versionsFile)
	if err != nil {
		return nil, err
	}
	var lists versionLists
	if err := json.Unmarshal(data, &lists); err != nil {
		return nil, fmt.Errorf("%s: %w", versionsFile, err)
	}
	if keys := slices.Sorted(maps.Keys(lists)); !slices.Equal(keys, captureKinds) {
		return nil, fmt.Errorf("%s: the lists are %v, want %v", versionsFile, keys, captureKinds)
	}
	for name, list := range lists {
		if len(list) == 0 || !slices.IsSortedFunc(list, compareVersions) {
			return nil, fmt.Errorf("%s: %s is %v, want a sorted list of releases", versionsFile, name, list)
		}
		for _, v := range list {
			if !releaseTag.MatchString(v) {
				return nil, fmt.Errorf("%s: %s has %q, want a release such as 5.3.1", versionsFile, name, v)
			}
		}
	}
	return lists, nil
}

func writeVersions(lists versionLists) error {
	var b strings.Builder
	b.WriteString("{\n")
	for i, name := range slices.Sorted(maps.Keys(lists)) {
		quoted := make([]string, len(lists[name]))
		for j, v := range lists[name] {
			quoted[j] = strconv.Quote(v)
		}
		sep := ","
		if i == len(lists)-1 {
			sep = ""
		}
		fmt.Fprintf(&b, "  %q: [%s]%s\n", name, strings.Join(quoted, ", "), sep)
	}
	b.WriteString("}\n")
	tmp := versionsFile + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, versionsFile)
}

func (l versionLists) check(name string, versions []string) ([]string, error) {
	if len(versions) == 0 {
		return l[name], nil
	}
	for _, v := range versions {
		if !slices.Contains(l[name], v) {
			return nil, fmt.Errorf("%s: not one of %v", v, l[name])
		}
	}
	return versions, nil
}

func compareVersions(a, b string) int { return version.Compare("go"+a, "go"+b) }

func sameMinor(a, b string) bool { return version.Lang("go"+a) == version.Lang("go"+b) }

func major(v string) int {
	m, _, _ := strings.Cut(v, ".")
	n, _ := strconv.Atoi(m)
	return n
}

func releases(tags, versions []string) []string {
	limit := major(slices.MaxFunc(versions, compareVersions)) + 1
	var out []string
	for _, tag := range tags {
		if releaseTag.MatchString(tag) && major(tag) <= limit && !slices.Contains(out, tag) {
			out = append(out, tag)
		}
	}
	slices.SortFunc(out, compareVersions)
	return out
}

func addRelease(versions []string, release string, same func(a, b string) bool) []string {
	last := versions[len(versions)-1]
	if compareVersions(release, last) <= 0 {
		return versions
	}
	if same(last, release) {
		return append(slices.Clone(versions[:len(versions)-1]), release)
	}
	return append(slices.Clone(versions), release)
}
