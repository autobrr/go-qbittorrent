package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const usage = `usage: go run . <subcommand>, from internal/capture

  features [version...]    Probe the features that qui gates by Web API version in each
                           version, or in the given versions, and write testdata/features/.
  filters [version...]     Record the torrents/info results of each filter, category, and
                           tag in each version, or in the given versions, and write
                           testdata/filters/.
  preferences [version...] Write the app/preferences response of each version, or of the
                           given versions, to testdata/preferences/.
  torrents [version...]    Write real torrent responses of each version, or of the given
                           versions, to testdata/torrents/.
  update                   Read image tags from stdin, add each new release to
                           versions.json, capture it, and delete the captures of each
                           release that it replaces.
  webapi                   Read the actions of each release from the qBittorrent source, and
                           write testdata/webapi/. Set QBT_SRC to the path of a local
                           qBittorrent clone, or the command clones the source itself.

versions.json lists the versions of features, filters, preferences, and torrents. Those
subcommands and update run each release in a local Docker container with no network, and
need Docker and mkbrr.`

func main() {
	if len(os.Args) < 2 || (os.Args[1] == "webapi" || os.Args[1] == "update") && len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	// The scratch folder holds a few hundred MiB of seed data, so keep it out of a tmpfs.
	cache, err := os.UserCacheDir()
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		log.Fatal(err)
	}
	scratch, err := os.MkdirTemp(cache, "qbt-capture-")
	if err != nil {
		log.Fatal(err)
	}
	cleanup := func() {
		runCleanups()
		removeContainer()
		os.RemoveAll(scratch)
	}
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-interrupt
		cleanup()
		os.Exit(130)
	}()

	switch os.Args[1] {
	case "features":
		err = captureFeatures(scratch, os.Args[2:])
	case "filters":
		err = captureFilters(scratch, os.Args[2:])
	case "preferences":
		err = capturePreferences(os.Args[2:])
	case "torrents":
		err = captureTorrents(scratch, os.Args[2:])
	case "update":
		var tags []byte
		if tags, err = io.ReadAll(os.Stdin); err == nil {
			err = update(scratch, strings.Fields(string(tags)))
		}
	case "webapi":
		err = captureWebAPI()
	default:
		cleanup()
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cleanup()
	if err != nil {
		log.Fatal(err)
	}
}
