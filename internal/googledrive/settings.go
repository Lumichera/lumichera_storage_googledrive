package googledrive

import (
	"strconv"
	"strings"
)

func flattenSettings(raw map[string]any) map[string]string {
	if len(raw) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(raw))
	for key, value := range raw {
		text, ok := stringify(value)
		if !ok {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(key))] = text
	}
	return out
}

func stringify(value any) (string, bool) {
	switch v := value.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	default:
		return "", false
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func intSetting(settings map[string]string, key string) (int, error) {
	value, err := int64Setting(settings, key)
	return int(value), err
}

func int64Setting(settings map[string]string, key string) (int64, error) {
	raw := strings.TrimSpace(settings[key])
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, &settingError{key: key, raw: raw, want: "non-negative integer"}
	}
	return value, nil
}

type settingError struct {
	key  string
	raw  string
	want string
}

func (e *settingError) Error() string {
	return "googledrive: setting " + e.key + " must be a " + e.want + ", got " + strconv.Quote(e.raw)
}
