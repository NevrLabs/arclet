package main

import (
	"context"
	"errors"
	"io"
	"os"
)

func teamsAlertsSwitch() (bool, error) {
	value, set := os.LookupEnv("ARCLET_TEAMS_ALERTS")
	if !set || value == "0" {
		return false, nil
	}
	if value == "1" {
		return true, nil
	}
	return false, errors.New("ARCLET_TEAMS_ALERTS must be 0 or 1")
}

func runAlerts(context.Context, []string, io.Writer) error {
	return errors.New("alerts not implemented")
}
