package main

import (
	"fmt"
	"slices"
	"testing"
)

func TestAddRelease(t *testing.T) {
	minors := []string{"4.6.7", "5.0.0", "5.1.4", "5.2.4", "5.3.0"}
	webAPI := map[string]string{"5.2.4": "2.15.1", "5.3.0": "2.16.2", "5.3.1": "2.16.2", "5.4.0": "2.17.0"}
	sameWebAPI := func(a, b string) bool { return webAPI[a] == webAPI[b] }
	for _, tc := range []struct {
		name     string
		versions []string
		release  string
		same     func(a, b string) bool
		want     []string
	}{
		{"a new patch of the newest minor replaces it", minors, "5.3.1", sameMinor,
			[]string{"4.6.7", "5.0.0", "5.1.4", "5.2.4", "5.3.1"}},
		{"a new minor is appended", minors, "5.4.0", sameMinor,
			[]string{"4.6.7", "5.0.0", "5.1.4", "5.2.4", "5.3.0", "5.4.0"}},
		{"a new major is appended", minors, "6.0.0", sameMinor,
			[]string{"4.6.7", "5.0.0", "5.1.4", "5.2.4", "5.3.0", "6.0.0"}},
		{"a features release with the same Web API replaces the last entry", []string{"5.2.4", "5.3.0"}, "5.3.1", sameWebAPI,
			[]string{"5.2.4", "5.3.1"}},
		{"a features release with a new Web API is appended", []string{"5.2.4", "5.3.0"}, "5.4.0", sameWebAPI,
			[]string{"5.2.4", "5.3.0", "5.4.0"}},
		{"an older pick stays", []string{"4.6.7", "5.0.0"}, "5.0.4", sameMinor,
			[]string{"4.6.7", "5.0.4"}},
		{"a patch of an older minor changes nothing", minors, "5.2.5", sameMinor, minors},
		{"a release that the list has changes nothing", minors, "5.3.0", sameMinor, minors},
		{"a patch above 9 sorts as a number", []string{"5.2.4", "5.3.9"}, "5.3.10", sameMinor,
			[]string{"5.2.4", "5.3.10"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.versions)
			got := addRelease(tc.versions, tc.release, tc.same)
			if !slices.Equal(got, tc.want) {
				t.Errorf("addRelease(%v, %s) = %v, want %v", tc.versions, tc.release, got, tc.want)
			}
			if !slices.Equal(tc.versions, before) {
				t.Errorf("addRelease changed its input to %v", tc.versions)
			}
		})
	}
}

func TestReleases(t *testing.T) {
	tags := []string{"latest", "5.3.1", "5.3.1-r0-ls420", "version-5.3.1-r0", "libtorrentv1", "5.1.4-libtorrentv1",
		"14.3.9", "20.04.1", "amd64-5.3.1", "5.3.0", "4.6.7", "5.4.0", "5.3.10", "6.0.0", "7.0.0", "5.4.0beta1"}
	got := releases(tags, []string{"4.6.7", "5.3.0"})
	want := []string{"4.6.7", "5.3.0", "5.3.1", "5.3.10", "5.4.0", "6.0.0"}
	if !slices.Equal(got, want) {
		t.Errorf("releases = %v, want %v", got, want)
	}
}

func FuzzAddReleaseTwice(f *testing.F) {
	f.Add(uint8(5), uint8(3), uint8(1))
	f.Add(uint8(5), uint8(4), uint8(0))
	f.Add(uint8(4), uint8(6), uint8(7))
	f.Fuzz(func(t *testing.T, major, minor, patch uint8) {
		release := fmt.Sprintf("%d.%d.%d", major%8, minor%8, patch%12)
		versions := []string{"4.3.9", "4.6.7", "5.0.0", "5.2.4", "5.3.0"}
		once := addRelease(versions, release, sameMinor)
		twice := addRelease(once, release, sameMinor)
		if !slices.Equal(once, twice) {
			t.Errorf("adding %s twice gives %v, once gives %v", release, twice, once)
		}
		if !slices.IsSortedFunc(once, compareVersions) {
			t.Errorf("adding %s gives an unsorted list %v", release, once)
		}
	})
}

func TestUpdateRefusesATagListWithoutARelease(t *testing.T) {
	for _, tags := range [][]string{nil, {"latest", "5.3.1-r0-ls420"}} {
		if err := update(t.TempDir(), tags); err == nil {
			t.Errorf("update(%v) = nil, want an error", tags)
		}
	}
}
