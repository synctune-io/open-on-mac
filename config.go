package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Port is a local port that a stack may move and then saves in its .env file.
type Port struct {
	Key     string `json:"key"`
	Default int    `json:"default"`
}

// Stack is an app without a bundle: a script starts it and a web page shows it.
// Without a StopCommand, a phone cannot close it.
type Stack struct {
	Dir          string   `json:"dir"`
	Command      []string `json:"command"`
	StopCommand  []string `json:"stopCommand,omitempty"`
	EnvFile      string   `json:"envFile"`
	IdentityPort Port     `json:"identityPort"`
	IdentityApp  string   `json:"identityApp"`
	PagePort     Port     `json:"pagePort"`
}

// App is one thing a phone may open and close: either a bundle or a stack.
type App struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	BundleID string `json:"bundleId,omitempty"`
	Stack    *Stack `json:"stack,omitempty"`
}

// PassOn sends page loads to an app that had this address before the launcher,
// for its phone app that saved the address.
type PassOn struct {
	UserAgent string `json:"userAgent"`
	Port      int    `json:"port"`
}

type Config struct {
	Port          int      `json:"port"`
	HTTPSPort     int      `json:"httpsPort"`
	AllowedLogins []string `json:"allowedLogins"`
	Apps          []App    `json:"apps"`
	PassOn        *PassOn  `json:"passOn,omitempty"`
}

var (
	idPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	bundlePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,154}$`)
)

// defaultConfig lists apps whose phone clients have an Open on Mac button.
func defaultConfig(login string) Config {
	return Config{
		Port:          21030,
		HTTPSPort:     8445,
		AllowedLogins: []string{login},
		Apps: []App{
			{ID: "moguri", Name: "Moguri", BundleID: "dev.moguri.app"},
			{ID: "denote", Name: "Denote", BundleID: "dev.mbianchi.denote"},
			{ID: "fire-tools", Name: "Fire Tools", BundleID: "dev.mb-consulting.firetools"},
		},
	}
}

func loadConfig(path string) (Config, error) {
	var config Config
	data, err := os.ReadFile(path)
	if err != nil {
		return config, fmt.Errorf("read the settings: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return config, fmt.Errorf("%s is not valid: %w", path, err)
	}
	if err := config.validate(); err != nil {
		return config, fmt.Errorf("%s is not valid: %w", path, err)
	}
	return config, nil
}

func (c Config) validate() error {
	for name, port := range map[string]int{"port": c.Port, "httpsPort": c.HTTPSPort} {
		if !validPort(port) {
			return fmt.Errorf("%s must be between 1 and 65535", name)
		}
	}
	if len(c.AllowedLogins) == 0 {
		return errors.New("allowedLogins needs at least one Tailscale login")
	}
	for _, login := range c.AllowedLogins {
		if strings.TrimSpace(login) == "" {
			return errors.New("allowedLogins has an empty login")
		}
	}
	if c.PassOn != nil {
		if strings.TrimSpace(c.PassOn.UserAgent) == "" {
			return errors.New("passOn.userAgent is missing")
		}
		if !validPort(c.PassOn.Port) || c.PassOn.Port == c.Port {
			return errors.New("passOn.port must be another app's port between 1 and 65535")
		}
	}
	seen := map[string]bool{}
	for _, app := range c.Apps {
		if err := app.validate(); err != nil {
			return fmt.Errorf("app %q: %w", app.ID, err)
		}
		if seen[app.ID] {
			return fmt.Errorf("app %q is listed twice", app.ID)
		}
		seen[app.ID] = true
	}
	return nil
}

func (a App) canClose() bool { return a.Stack == nil || len(a.Stack.StopCommand) > 0 }

func (a App) validate() error {
	if !idPattern.MatchString(a.ID) {
		return errors.New("id must be lowercase letters, digits and dashes")
	}
	if a.Name == "" {
		return errors.New("name is missing")
	}
	if (a.BundleID == "") == (a.Stack == nil) {
		return errors.New("set either bundleId or stack")
	}
	if a.Stack == nil {
		if !bundlePattern.MatchString(a.BundleID) {
			return errors.New("bundleId is not valid")
		}
		return nil
	}
	if !filepath.IsAbs(a.Stack.Dir) {
		return errors.New("stack.dir must be an absolute path")
	}
	if len(a.Stack.Command) == 0 || a.Stack.Command[0] == "" {
		return errors.New("stack.command is missing")
	}
	if len(a.Stack.StopCommand) > 0 && a.Stack.StopCommand[0] == "" {
		return errors.New("stack.stopCommand has an empty program")
	}
	if a.Stack.IdentityApp == "" {
		return errors.New("stack.identityApp is missing")
	}
	if !validPort(a.Stack.IdentityPort.Default) || !validPort(a.Stack.PagePort.Default) {
		return errors.New("stack ports need a default between 1 and 65535")
	}
	return nil
}

func validPort(port int) bool { return port > 0 && port <= 65535 }

// resolve returns the port the stack saved in its .env file, or the default.
func (s Stack) resolve(port Port) int {
	if port.Key == "" || s.EnvFile == "" {
		return port.Default
	}
	file := s.EnvFile
	if !filepath.IsAbs(file) {
		file = filepath.Join(s.Dir, file)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return port.Default
	}
	value := port.Default
	for line := range strings.Lines(string(data)) {
		raw, found := strings.CutPrefix(strings.TrimSpace(line), port.Key+"=")
		if !found {
			continue
		}
		raw, _, _ = strings.Cut(raw, " #")
		if parsed, err := strconv.Atoi(strings.Trim(strings.TrimSpace(raw), `"'`)); err == nil && validPort(parsed) {
			value = parsed
		}
	}
	return value
}
