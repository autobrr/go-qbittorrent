package main

import (
	"encoding/json"
	"fmt"
)

func capturePreferences(versions []string) error {
	lists, err := readVersions()
	if err != nil {
		return err
	}
	if versions, err = lists.check("preferences", versions); err != nil {
		return err
	}
	return recordPreferences(versions)
}

func recordPreferences(versions []string) error {
	for _, version := range versions {
		err := capturePreference(version)
		removeContainer()
		if err != nil {
			return err
		}
	}
	return nil
}

func capturePreference(version string) error {
	c, err := startContainer(image(version), 18080, "--network", "none",
		"-e", "QBT_WEBUI_PORT=18080", "-e", "QBT_LEGAL_NOTICE=confirm")
	if err != nil {
		return err
	}
	out, err := c.api("app/preferences")
	if err != nil {
		return err
	}
	var prefs map[string]json.RawMessage
	if err := json.Unmarshal(out, &prefs); err != nil {
		return err
	}
	if err := writeSorted("preferences", version+".json", out); err != nil {
		return err
	}
	fmt.Printf("%s: %d keys\n", version, len(prefs))
	return nil
}
