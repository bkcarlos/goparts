package config

import (
	"fmt"
	"strings"
)

// parseDotEnv parses KEY=VALUE lines. Supported: blank lines, "# comments",
// an optional "export " prefix, double-quoted values (escapes \n \r \t \" \\),
// single-quoted literals, and trailing " # comment" on unquoted values. There is
// no variable expansion or multi-line value. Errors carry line numbers only,
// never values, because env files hold secrets.
func parseDotEnv(data []byte) (map[string]string, error) {
	out := map[string]string{}
	text := strings.TrimPrefix(string(data), "\ufeff")
	for i, line := range strings.Split(text, "\n") {
		n := i + 1
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "export"); ok && (strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t")) {
			line = strings.TrimSpace(rest)
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("config: invalid .env syntax at line %d", n)
		}
		key := strings.TrimSpace(line[:eq])
		if !validEnvKey(key) {
			return nil, fmt.Errorf("config: invalid .env key at line %d", n)
		}
		value, err := parseDotEnvValue(strings.TrimSpace(line[eq+1:]))
		if err != nil {
			return nil, fmt.Errorf("config: invalid .env value at line %d", n)
		}
		out[key] = value
	}
	return out, nil
}

func validEnvKey(k string) bool {
	for i, c := range k {
		switch {
		case c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
		case i > 0 && (c >= '0' && c <= '9' || c == '.' || c == '-'):
		default:
			return false
		}
	}
	return k != ""
}

func parseDotEnvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	switch raw[0] {
	case '\'':
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", fmt.Errorf("unterminated")
		}
		return raw[1 : 1+end], trailingOK(raw[end+2:])
	case '"':
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			switch c {
			case '\\':
				i++
				if i >= len(raw) {
					return "", fmt.Errorf("unterminated")
				}
				switch raw[i] {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default: // \" \\ and unknown escapes keep the character
					b.WriteByte(raw[i])
				}
			case '"':
				return b.String(), trailingOK(raw[i+1:])
			default:
				b.WriteByte(c)
			}
		}
		return "", fmt.Errorf("unterminated")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] == '#' && i > 0 && (raw[i-1] == ' ' || raw[i-1] == '\t') {
			raw = raw[:i]
			break
		}
	}
	return strings.TrimSpace(raw), nil
}

func trailingOK(rest string) error {
	rest = strings.TrimSpace(rest)
	if rest == "" || strings.HasPrefix(rest, "#") {
		return nil
	}
	return fmt.Errorf("trailing characters")
}
