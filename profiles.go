package main

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// profile chỉ giữ những gì được phép hiện ra. Khóa và token không bao giờ được đọc vào đây.
type profile struct {
	name    string
	account string
	region  string
	sso     bool
}

func awsFile(env, name string) string {
	path := os.Getenv(env)
	home, _ := os.UserHomeDir()
	if path == "" {
		return filepath.Join(home, ".aws", name)
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return path
}

// loadProfiles đọc tên profile từ file config và credentials của AWS CLI. File không có thì bỏ qua.
func loadProfiles() (map[string]*profile, error) {
	found := map[string]*profile{}
	if err := readINI(awsFile("AWS_CONFIG_FILE", "config"), true, found); err != nil {
		return nil, err
	}
	if err := readINI(awsFile("AWS_SHARED_CREDENTIALS_FILE", "credentials"), false, found); err != nil {
		return nil, err
	}
	return found, nil
}

func readINI(path string, isConfig bool, found map[string]*profile) error {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var current *profile
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		raw := lines.Text()
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			current = nil
			header, _, ok := strings.Cut(line[1:], "]")
			if !ok {
				continue
			}
			name := strings.TrimSpace(header)
			// File config ghi "[profile x]"; "[sso-session x]" và "[services x]" không phải profile.
			if isConfig && name != "default" {
				rest, ok := strings.CutPrefix(name, "profile ")
				if !ok {
					continue
				}
				name = strings.TrimSpace(rest)
			}
			if name == "" {
				continue
			}
			if found[name] == nil {
				found[name] = &profile{name: name}
			}
			current = found[name]
			continue
		}
		// Dòng thụt vào là thiết lập con, ví dụ của "s3 =".
		if current == nil || raw[0] == ' ' || raw[0] == '\t' {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "region":
			current.region = value
		case "sso_account_id":
			current.account, current.sso = value, true
		case "sso_session", "sso_start_url":
			current.sso = true
		case "role_arn":
			if parts := strings.Split(value, ":"); len(parts) > 4 {
				current.account = parts[4]
			}
		}
	}
	return lines.Err()
}

func profileOptions() (*View, error) {
	found, err := loadProfiles()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	slices.Sort(names)
	options := make([]Option, 0, len(names))
	for _, name := range names {
		label := name
		for _, extra := range []string{found[name].account, found[name].region} {
			if extra != "" {
				label += " · " + extra
			}
		}
		options = append(options, Option{Value: name, Label: label})
	}
	return &View{Kind: "options", Options: options}, nil
}
