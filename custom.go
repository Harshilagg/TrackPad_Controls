package main

import (
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
)

// openTarget opens a website or an app chosen by the user. It takes only web
// addresses and app names, never file paths or commands, so that a settings
// file cannot be used to run arbitrary programs.
func openTarget(p Platform, target string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New("choose an app or website in settings")
	}
	if strings.Contains(target, "://") {
		u, err := url.Parse(target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("not a web address")
		}
		return openBrowser(u.String())
	}
	if strings.ContainsAny(target, `/\:`) || strings.HasPrefix(target, "-") {
		return errors.New("use an app name, not a path")
	}
	return p.OpenApp(target)
}

// command runs a program and turns its output into the error message.
func command(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}
