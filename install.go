package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const label = "dev.mbianchi.tailnet-launcher"

type paths struct{ home, binary, config, log, plist string }

func userPaths() (paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return paths{}, err
	}
	support := filepath.Join(home, "Library", "Application Support", "tailnet-launcher")
	return paths{
		home:   home,
		binary: filepath.Join(support, "tailnet-launcher"),
		config: filepath.Join(support, "config.json"),
		log:    filepath.Join(home, "Library", "Logs", "tailnet-launcher.log"),
		plist:  filepath.Join(home, "Library", "LaunchAgents", label+".plist"),
	}, nil
}

func quick(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	output, err := runProgram(ctx, "", name, args...)
	if err != nil {
		return output, fmt.Errorf("%s %s: %s", filepath.Base(name), strings.Join(args, " "), lastLine(output, err))
	}
	return output, nil
}

type tailnet struct{ name, login string }

func readTailnet(status []byte) (tailnet, error) {
	var parsed struct {
		Self struct {
			DNSName string
			UserID  int64
		}
		User map[string]struct{ LoginName string }
	}
	if err := json.Unmarshal(status, &parsed); err != nil {
		return tailnet{}, fmt.Errorf("read the Tailscale status: %w", err)
	}
	login := parsed.User[fmt.Sprint(parsed.Self.UserID)].LoginName
	name := strings.TrimSuffix(parsed.Self.DNSName, ".")
	if name == "" || login == "" {
		return tailnet{}, errors.New("sign in to Tailscale on this Mac first")
	}
	return tailnet{name: name, login: login}, nil
}

// mountTarget returns what Tailscale Serve already does with this HTTPS port.
func mountTarget(status []byte, httpsPort int) (string, error) {
	var parsed struct {
		TCP map[string]json.RawMessage
		Web map[string]struct {
			Handlers map[string]struct{ Proxy string }
		}
	}
	if len(bytes.TrimSpace(status)) == 0 {
		return "", nil
	}
	if err := json.Unmarshal(status, &parsed); err != nil {
		return "", fmt.Errorf("read the Tailscale Serve status: %w", err)
	}
	if _, used := parsed.TCP[fmt.Sprint(httpsPort)]; !used {
		return "", nil
	}
	for address, web := range parsed.Web {
		if strings.HasSuffix(address, fmt.Sprintf(":%d", httpsPort)) && len(web.Handlers) == 1 && web.Handlers["/"].Proxy != "" {
			return web.Handlers["/"].Proxy, nil
		}
	}
	return "another service", nil
}

// checkPort refuses a local port that another program answers on. Two programs can
// listen on one port without an error, and the wrong one would then be published.
func checkPort(port int) error {
	address := fmt.Sprintf("127.0.0.1:%d", port)
	connection, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		return nil
	}
	_ = connection.Close()
	client := http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + address + "/api/v1/identity")
	if err == nil {
		defer response.Body.Close()
		var identity struct{ App string }
		if json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&identity) == nil && identity.App == appSlug {
			return nil
		}
	}
	return fmt.Errorf("another program uses port %d on this Mac; set another port in the settings", port)
}

func tailscale(args ...string) (string, error) {
	path, err := exec.LookPath("tailscale")
	if err != nil {
		path = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
		if _, err := os.Stat(path); err != nil {
			return "", errors.New("tailscale is not installed: https://tailscale.com/download")
		}
	}
	return quick(path, args...)
}

func plistFor(p paths) []byte {
	escape := func(text string) string {
		var out bytes.Buffer
		_ = xml.EscapeText(&out, []byte(text))
		return out.String()
	}
	return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>serve</string></array>
  <key>EnvironmentVariables</key>
  <dict><key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, label, escape(p.binary), escape(p.log))
}

func install(out io.Writer) error {
	p, err := userPaths()
	if err != nil {
		return err
	}
	status, err := tailscale("status", "--json")
	if err != nil {
		return err
	}
	self, err := readTailnet([]byte(status))
	if err != nil {
		return err
	}
	for _, file := range []string{p.binary, p.log, p.plist} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
	}
	if _, err := os.Stat(p.config); errors.Is(err, os.ErrNotExist) {
		data, err := json.MarshalIndent(defaultConfig(self.login), "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(p.config, append(data, '\n'), 0o600); err != nil {
			return err
		}
	}
	config, err := loadConfig(p.config)
	if err != nil {
		return err
	}
	if err := checkPort(config.Port); err != nil {
		return fmt.Errorf("%w: %s", err, p.config)
	}
	target := fmt.Sprintf("http://127.0.0.1:%d", config.Port)
	served, err := tailscale("serve", "status", "--json")
	if err != nil {
		return err
	}
	current, err := mountTarget([]byte(served), config.HTTPSPort)
	if err != nil {
		return err
	}
	if current != "" && current != target {
		return fmt.Errorf("port %d on your tailnet already leads to %s; set another httpsPort in %s", config.HTTPSPort, current, p.config)
	}
	if err := replaceBinary(p.binary); err != nil {
		return err
	}
	if err := os.WriteFile(p.plist, plistFor(p), 0o644); err != nil {
		return err
	}
	if err := reload(p); err != nil {
		return err
	}
	if current == "" {
		if _, err := tailscale("serve", "--bg", fmt.Sprintf("--https=%d", config.HTTPSPort), target); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "Open on your phone: https://%s:%d\nApps:  %s\nLog:   %s\n", self.name, config.HTTPSPort, p.config, p.log)
	return nil
}

func replaceBinary(target string) error {
	source, err := os.Executable()
	if err != nil {
		return err
	}
	if source == target {
		return nil
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	temporary := target + ".new"
	if err := os.WriteFile(temporary, data, 0o755); err != nil {
		return err
	}
	return os.Rename(temporary, target)
}

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func loaded() bool {
	_, err := quick("/bin/launchctl", "print", domain()+"/"+label)
	return err == nil
}

func unload() error {
	if !loaded() {
		return nil
	}
	if _, err := quick("/bin/launchctl", "bootout", domain()+"/"+label); err != nil {
		return err
	}
	for range 50 {
		if !loaded() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the running helper did not stop")
}

func reload(p paths) error {
	if err := unload(); err != nil {
		return err
	}
	_, err := quick("/bin/launchctl", "bootstrap", domain(), p.plist)
	return err
}

func uninstall(out io.Writer) error {
	p, err := userPaths()
	if err != nil {
		return err
	}
	if config, err := loadConfig(p.config); err != nil {
		fmt.Fprintf(out, "The Tailscale address was not removed: %v\n", err)
	} else if served, err := tailscale("serve", "status", "--json"); err != nil {
		return err
	} else if current, err := mountTarget([]byte(served), config.HTTPSPort); err != nil {
		return err
	} else if current == fmt.Sprintf("http://127.0.0.1:%d", config.Port) {
		if _, err := tailscale("serve", fmt.Sprintf("--https=%d", config.HTTPSPort), "off"); err != nil {
			return err
		}
	}
	if err := unload(); err != nil {
		return err
	}
	for _, file := range []string{p.plist, p.binary} {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	fmt.Fprintf(out, "Removed. Your settings stay in %s\n", p.config)
	return nil
}
