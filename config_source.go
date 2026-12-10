package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// notificationPreferencesConfig updates only notification settings in the
// existing TOML source, retaining every unrelated byte including comments and
// whitespace. A missing default config is initialized with just these settings.
func notificationPreferencesConfig(p preferences) ([]byte, error) {
	original, err := os.ReadFile(p.ConfigPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read config %s: %w", p.ConfigPath, err)
	}
	if errors.Is(err, os.ErrNotExist) && p.ConfigExplicit {
		return nil, fmt.Errorf("read config %s: %w", p.ConfigPath, err)
	}
	channels := uniqueNonEmpty(p.NotificationChannels)
	encodedChannels, err := toml.Marshal(struct {
		Channels []string `toml:"notification_channels"`
	}{Channels: channels})
	if err != nil {
		return nil, fmt.Errorf("encode notification preferences: %w", err)
	}
	encodedStartup, err := toml.Marshal(struct {
		Startup bool `toml:"notify_on_startup"`
	}{Startup: p.NotifyOnStartup})
	if err != nil {
		return nil, fmt.Errorf("encode notification preferences: %w", err)
	}
	channelValue := strings.TrimSpace(strings.TrimPrefix(string(encodedChannels), "notification_channels ="))
	startupValue := strings.TrimSpace(strings.TrimPrefix(string(encodedStartup), "notify_on_startup ="))
	return replaceNotificationSettings(original, channelValue, startupValue), nil
}

func replaceNotificationSettings(source []byte, channels, startup string) []byte {
	newline := "\n"
	if bytes.Contains(source, []byte("\r\n")) {
		newline = "\r\n"
	}
	text := string(source)
	spans := notificationSettingSpans(text)
	replacements := []struct {
		key, value string
	}{
		{"notification_channels", channels},
		{"notify_on_startup", startup},
	}
	for i := len(spans) - 1; i >= 0; i-- {
		span := spans[i]
		value := replacements[span.setting].value
		if span.setting == 0 {
			value = preserveArrayComments(text[span.start:span.end], value, newline)
		}
		text = text[:span.start] + value + text[span.end:]
	}
	for setting := range replacements {
		found := false
		for _, span := range spans {
			if span.setting == setting {
				found = true
				break
			}
		}
		if !found {
			if text != "" && !strings.HasSuffix(text, "\n") {
				text += newline
			}
			text += replacements[setting].key + " = " + replacements[setting].value + newline
		}
	}
	return []byte(text)
}

func preserveArrayComments(original, replacement, newline string) string {
	if !strings.HasPrefix(strings.TrimSpace(original), "[") || !strings.HasSuffix(strings.TrimSpace(original), "]") {
		return replacement
	}
	var comments []string
	for _, line := range strings.Split(original, "\n") {
		line = strings.TrimSuffix(line, "\r")
		quote := byte(0)
		escaped := false
		for i := 0; i < len(line); i++ {
			c := line[i]
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				continue
			}
			if c == '#' {
				indentEnd := 0
				for indentEnd < i && (line[indentEnd] == ' ' || line[indentEnd] == '\t') {
					indentEnd++
				}
				comments = append(comments, line[:indentEnd]+line[i:])
				break
			}
		}
	}
	if len(comments) == 0 {
		return replacement
	}
	trimmed := strings.TrimSpace(replacement)
	return strings.TrimSuffix(trimmed, "]") + newline + strings.Join(comments, newline) + newline + "]"
}

type notificationSettingSpan struct{ start, end, setting int }

// notificationSettingSpans finds top-level notification assignments and only
// returns the value ranges, leaving surrounding spacing and comments intact.
func notificationSettingSpans(source string) []notificationSettingSpan {
	var spans []notificationSettingSpan
	lines := strings.SplitAfter(source, "\n")
	offset, section := 0, false
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSuffix(strings.TrimSuffix(lines[i], "\n"), "\r")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			section = true
			offset += len(lines[i])
			continue
		}
		if section || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			offset += len(lines[i])
			continue
		}
		setting, keyLen := -1, 0
		for index, key := range []string{"notification_channels", "notify_on_startup"} {
			if strings.HasPrefix(trimmed, key) {
				rest := strings.TrimSpace(strings.TrimPrefix(trimmed, key))
				if strings.HasPrefix(rest, "=") {
					setting, keyLen = index, len(key)
					break
				}
			}
		}
		if setting < 0 {
			offset += len(lines[i])
			continue
		}
		lineStart := offset + strings.Index(lines[i], trimmed)
		valueStart := lineStart + keyLen
		for valueStart < len(source) && (source[valueStart] == ' ' || source[valueStart] == '\t') {
			valueStart++
		}
		if valueStart >= len(source) || source[valueStart] != '=' {
			offset += len(lines[i])
			continue
		}
		valueStart++
		for valueStart < len(source) && (source[valueStart] == ' ' || source[valueStart] == '\t') {
			valueStart++
		}
		valueEnd := scanTOMLValueEnd(source, valueStart)
		spans = append(spans, notificationSettingSpan{start: valueStart, end: valueEnd, setting: setting})
		lineEnd := offset + len(lines[i])
		for lineEnd < valueEnd && i+1 < len(lines) {
			offset = lineEnd
			i++
			lineEnd = offset + len(lines[i])
		}
		offset = lineEnd
	}
	return spans
}

func scanTOMLValueEnd(source string, start int) int {
	depth, quote, escaped, comment := 0, byte(0), false, false
	for i := start; i < len(source); i++ {
		c := source[i]
		if comment {
			if c == '\n' {
				return i
			}
			continue
		}
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '#':
			if depth == 0 {
				for i > start && (source[i-1] == ' ' || source[i-1] == '\t') {
					i--
				}
				return i
			}
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		case '\n':
			if depth == 0 {
				for i > start && (source[i-1] == ' ' || source[i-1] == '\t' || source[i-1] == '\r') {
					i--
				}
				return i
			}
		}
	}
	return len(source)
}
