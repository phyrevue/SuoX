package sshpool

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"tuu-sftp/internal/core/store"
)

// ParseSSHConfig parses a standard ~/.ssh/config file into importable Site definitions.
func ParseSSHConfig(configPath string) ([]store.Site, error) {
	if configPath == "" {
		home, _ := os.UserHomeDir()
		configPath = filepath.Join(home, ".ssh", "config")
	}
	f, err := os.Open(configPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	home, _ := os.UserHomeDir()
	var sites []store.Site
	var current *store.Site

	flush := func() {
		if current == nil {
			return
		}
		if current.Host == "" {
			current.Host = current.Name
		}
		if current.Port <= 0 {
			current.Port = 22
		}
		if current.Username == "" {
			current.Username = os.Getenv("USER")
		}
		if current.KeyPath != "" {
			current.AuthType = store.AuthKey
		} else {
			current.AuthType = store.AuthPassword
		}
		sites = append(sites, *current)
		current = nil
	}

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.ToLower(fields[0])
		val := strings.Trim(strings.Join(fields[1:], " "), "\"'")

		switch key {
		case "match":
			// Match blocks are conditional; their directives must not leak into
			// the preceding Host block.
			flush()
		case "host":
			flush()
			// Skip wildcard-only patterns like "Host *" or "Host *.example.com".
			if strings.ContainsAny(val, "*?!") || len(fields) > 2 {
				continue
			}
			current = &store.Site{
				Name:      val,
				GroupName: "SSH Config",
				Port:      22,
			}
		case "hostname":
			if current != nil {
				current.Host = val
			}
		case "user":
			if current != nil {
				current.Username = val
			}
		case "port":
			if current != nil {
				if p, err := strconv.Atoi(val); err == nil && p > 0 {
					current.Port = p
				}
			}
		case "identityfile":
			if current != nil && current.KeyPath == "" {
				if strings.HasPrefix(val, "~/") {
					val = filepath.Join(home, val[2:])
				}
				current.KeyPath = val
			}
		}
	}
	flush()
	return sites, sc.Err()
}
